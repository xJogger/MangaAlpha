package extmeta

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/cjk"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type patchFixtureGalleryRow struct {
	gid      int64
	title    string
	titleJPN string
	thumb    string
	category string
	tags     []string
}

func createPatchGalleryUpstream(t *testing.T, path string, withTagTables bool, rows []patchFixtureGalleryRow) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	schemaSQL := `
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
  rating REAL DEFAULT 4.5,
  root_gid INTEGER DEFAULT 0
);`
	if withTagTables {
		schemaSQL += `
CREATE TABLE tag (id INTEGER PRIMARY KEY, name TEXT UNIQUE);
CREATE TABLE gid_tid (gid INTEGER, tid INTEGER);`
	}
	execManagerFixture(t, db, schemaSQL)

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	insGallery, err := tx.Prepare(`INSERT INTO gallery(gid, token, title, title_jpn, category, thumb, rating) VALUES(?,?,?,?,?,?,4.5)`)
	if err != nil {
		t.Fatal(err)
	}
	defer insGallery.Close()

	tagIDs := make(map[string]int64)
	var nextTagID int64 = 1
	var insTag, insGidTid *sql.Stmt
	if withTagTables {
		insTag, err = tx.Prepare(`INSERT INTO tag(id, name) VALUES(?, ?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer insTag.Close()
		insGidTid, err = tx.Prepare(`INSERT INTO gid_tid(gid, tid) VALUES(?, ?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer insGidTid.Close()
	}

	for _, r := range rows {
		cat := r.category
		if cat == "" {
			cat = "Non-H"
		}
		thumb := r.thumb
		if thumb == "" {
			thumb = fmt.Sprintf("https://covers.example.test/g-%d.jpg", r.gid)
		}
		if _, err := insGallery.Exec(r.gid, fmt.Sprintf("tok%06d", r.gid), r.title, r.titleJPN, cat, thumb); err != nil {
			t.Fatal(err)
		}
		if withTagTables {
			for _, tag := range r.tags {
				tid, ok := tagIDs[tag]
				if !ok {
					tid = nextTagID
					nextTagID++
					tagIDs[tag] = tid
					if _, err := insTag.Exec(tid, tag); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := insGidTid.Exec(r.gid, tid); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// degradeSidecarToLegacyV1 simulates a pre-v4.5.2 v1 sidecar database:
//   - removes cjk_index_version from ext_meta,
//   - rewrites ext_fts with dense auto-increment rowids (1..M) so empty-title
//     rows create ext_entries.rowid != ext_fts.rowid drift gaps,
//   - writes un-canonicalized legacy norm_title / norm_alt / ext_fts.text for
//     specified GIDs (and deletes ext_fts rows for absentFTSGIDs such as lone
//     Kangxi radicals that tokenized to empty in v1).
func degradeSidecarToLegacyV1(
	t *testing.T,
	indexPath string,
	legacyOverrides map[string]struct{ normTitle, normAlt, ftsText string },
	absentFTSGIDs map[string]bool,
) {
	t.Helper()
	db, err := sql.Open("sqlite", indexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	type entrySnapshot struct {
		entryID   string
		normTitle string
		normAlt   string
		ftsText   string
		hasFTS    bool
	}
	rows, err := db.Query(`
SELECT e.entry_id, e.norm_title, e.norm_alt, COALESCE(f.text, ''), (f.rowid IS NOT NULL)
FROM ext_entries e
LEFT JOIN ext_fts f ON f.entry_id = e.entry_id
ORDER BY e.rowid ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var snaps []entrySnapshot
	for rows.Next() {
		var s entrySnapshot
		var hasFTSInt int
		if err := rows.Scan(&s.entryID, &s.normTitle, &s.normAlt, &s.ftsText, &hasFTSInt); err != nil {
			t.Fatal(err)
		}
		s.hasFTS = hasFTSInt != 0
		snaps = append(snaps, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM ext_meta WHERE key = 'cjk_index_version'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM ext_fts`); err != nil {
		t.Fatal(err)
	}

	updEntry, err := tx.Prepare(`UPDATE ext_entries SET norm_title = ?, norm_alt = ? WHERE entry_id = ?`)
	if err != nil {
		t.Fatal(err)
	}
	defer updEntry.Close()
	insFTS, err := tx.Prepare(`INSERT INTO ext_fts(entry_id, text) VALUES(?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer insFTS.Close()

	for _, s := range snaps {
		nt, na, ftsText, keepFTS := s.normTitle, s.normAlt, s.ftsText, s.hasFTS
		if ov, ok := legacyOverrides[s.entryID]; ok {
			nt, na, ftsText = ov.normTitle, ov.normAlt, ov.ftsText
			keepFTS = ftsText != ""
		}
		if absentFTSGIDs[s.entryID] {
			keepFTS = false
		}
		if _, err := updEntry.Exec(nt, na, s.entryID); err != nil {
			t.Fatal(err)
		}
		if keepFTS && ftsText != "" {
			if _, err := insFTS.Exec(s.entryID, ftsText); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = DELETE`); err != nil {
		t.Fatal(err)
	}
}

func assertFTS5IntegrityCheck(t *testing.T, indexPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", indexPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO ext_fts(ext_fts, rank) VALUES('integrity-check', 0)`); err != nil {
		t.Fatalf("FTS5 integrity-check failed on %s: %v", indexPath, err)
	}
}

func waitManagerWG(t *testing.T, m *Manager) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for manager background tasks")
	}
}

func TestBidirectionalUnicodeEquivalenceScrapeSearchAndFTS(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})

	// 100% all-ages fictional titles and fictional GIDs covering both directions:
	// - Upstream NFC vs Local NFD (all 4 kana dakuten/handakuten variants)
	// - Upstream NFD / halfwidth katakana / Kangxi radicals / Latin NFD vs Local NFC
	upstreamRows := []patchFixtureGalleryRow{
		// Upstream NFC entries (queried with Local NFD 4 variants + standalone marks)
		{gid: 10001, title: "[星光社] ズターライト物語", titleJPN: "[星光社] ズターライト物語", category: "Non-H"},
		{gid: 10002, title: "[星光社] ポケット冒険記", titleJPN: "[星光社] ポケット冒険記", category: "Non-H"},
		{gid: 10003, title: "[星光社] あおぞら物語", titleJPN: "[星光社] あおぞら物語", category: "Non-H"},
		{gid: 10004, title: "[星光社] 森のぱん屋", titleJPN: "[星光社] 森のぱん屋", category: "Non-H"},
		// Upstream dirty Unicode entries (queried with Local NFC)
		{gid: 10005, title: "[青空堂] あおそ\u3099ら星図", titleJPN: "[青空堂] ホ\u309Aケット星図", category: "Non-H"},
		{gid: 10006, title: "[星川] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ", titleJPN: "[星川] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ", category: "Non-H"},
		{gid: 10007, title: "[白鸟] ⿁火のランタン ⿓の冒険", titleJPN: "[白鸟] ⿓と⿂の青空図鑑", category: "Non-H"},
		{gid: 10008, title: "[Atelier] Cafe\u0301 Lumie\u0300re", titleJPN: "[Atelier] Cafe\u0301 Lumie\u0300re", category: "Non-H"},
	}

	upstreamPath := filepath.Join(root, "gallery_unicode.sqlite")
	createPatchGalleryUpstream(t, upstreamPath, true, upstreamRows)
	src := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "All-Ages Unicode Fixture",
		LocalPath: upstreamPath,
	})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib-unicode", true)
	if _, err := m.SetLibrarySources(ctx, "lib-unicode", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	// Verify freshly built v2 sidecar has cjk_index_version == "2" and aligned rowids.
	m.mu.RLock()
	sidecar := m.sidecars[src.ID]
	m.mu.RUnlock()
	if sidecar.CJKIndexVersion() != sidecarCJKIndexVersion {
		t.Fatalf("CJKIndexVersion = %q, want %q", sidecar.CJKIndexVersion(), sidecarCJKIndexVersion)
	}
	if sidecar.EntryCount() != int64(len(upstreamRows)) {
		t.Fatalf("EntryCount = %d, want %d", sidecar.EntryCount(), len(upstreamRows))
	}

	cases := []struct {
		name      string
		wantID    string
		localA    string // canonical or NFC form
		localB    string // NFD / halfwidth / radical / Latin NFD variant
		ftsSubstr string // substring query that requires FTS5 recall (not exact norm_title)
	}{
		{
			name:      "upstream_nfc_vs_local_katakana_nfd_dakuten",
			wantID:    "10001",
			localA:    "[星光社] ズターライト物語",
			localB:    "[星光社] ス\u3099ターライト物語",
			ftsSubstr: "ス\u3099ターライト",
		},
		{
			name:      "upstream_nfc_vs_local_katakana_nfd_handakuten",
			wantID:    "10002",
			localA:    "[星光社] ポケット冒険記",
			localB:    "[星光社] ホ\u309Aケット冒険記",
			ftsSubstr: "ホ\u309Aケット",
		},
		{
			name:      "upstream_nfc_vs_local_hiragana_nfd_dakuten",
			wantID:    "10003",
			localA:    "[星光社] あおぞら物語",
			localB:    "[星光社] あおそ\u3099ら物語",
			ftsSubstr: "あおそ\u3099ら",
		},
		{
			name:      "upstream_nfc_vs_local_hiragana_nfd_handakuten",
			wantID:    "10004",
			localA:    "[星光社] 森のぱん屋",
			localB:    "[星光社] 森のは\u309Aん屋",
			ftsSubstr: "は\u309Aん屋",
		},
		{
			name:      "upstream_nfd_vs_local_nfc",
			wantID:    "10005",
			localA:    "[青空堂] あおぞら星図",
			localB:    "[青空堂] ポケット星図",
			ftsSubstr: "ポケット星図",
		},
		{
			name:      "upstream_halfwidth_katakana_vs_local_nfc",
			wantID:    "10006",
			localA:    "[星川] スターライト・ガクエン",
			localB:    "[星川] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ",
			ftsSubstr: "スターライト",
		},
		{
			name:      "upstream_kangxi_radicals_vs_local_nfc",
			wantID:    "10007",
			localA:    "[白鸟] 鬼火のランタン 龙の冒险",
			localB:    "[白鸟] 龙と鱼の青空图鉴",
			ftsSubstr: "鬼火",
		},
		{
			name:      "upstream_latin_nfd_vs_local_nfc",
			wantID:    "10008",
			localA:    "[Atelier] Café Lumière",
			localB:    "[Atelier] Cafe\u0301 Lumie\u0300re",
			ftsSubstr: "Lumière",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seriesA := fmt.Sprintf("series-a-%d", i)
			seriesB := fmt.Sprintf("series-b-%d", i)
			seedMetadataSeries(t, store, seriesA, "lib-unicode", tc.localA)
			seedMetadataSeries(t, store, seriesB, "lib-unicode", tc.localB)

			// 1. Auto-match score & EntryID must match identically for both forms.
			detA, err := m.matchSidecarWithRawDetailed(ctx, src.ID, []string{tc.localA}, nil, []string{tc.localA}, "", nil, nil)
			if err != nil || detA.entry == nil || detA.entry.EntryID != tc.wantID {
				t.Fatalf("auto-match localA(%q) = (%+v, %v), want EntryID %s", tc.localA, detA, err, tc.wantID)
			}
			detB, err := m.matchSidecarWithRawDetailed(ctx, src.ID, []string{tc.localB}, nil, []string{tc.localB}, "", nil, nil)
			if err != nil || detB.entry == nil || detB.entry.EntryID != tc.wantID {
				t.Fatalf("auto-match localB(%q) = (%+v, %v), want EntryID %s", tc.localB, detB, err, tc.wantID)
			}
			if detA.confidence != detB.confidence {
				t.Fatalf("score mismatch: localA=%v vs localB=%v", detA.confidence, detB.confidence)
			}

			// 2. Manual SearchCandidates must surface wantID as top hit for both forms.
			candA, err := m.SearchCandidates(ctx, seriesA, src.ID, tc.localA)
			if err != nil {
				t.Fatalf("SearchCandidates localA: %v", err)
			}
			entriesA := candA.Candidates.([]*Entry)
			if len(entriesA) == 0 || entriesA[0].EntryID != tc.wantID {
				t.Fatalf("SearchCandidates localA = %+v, want top %s", entriesA, tc.wantID)
			}
			candB, err := m.SearchCandidates(ctx, seriesB, src.ID, tc.localB)
			if err != nil {
				t.Fatalf("SearchCandidates localB: %v", err)
			}
			entriesB := candB.Candidates.([]*Entry)
			if len(entriesB) == 0 || entriesB[0].EntryID != tc.wantID {
				t.Fatalf("SearchCandidates localB = %+v, want top %s", entriesB, tc.wantID)
			}

			// 3. FTS substring recall must locate wantID.
			ftsHits, err := sidecar.SearchByTitle(ctx, tc.ftsSubstr, 10)
			if err != nil {
				t.Fatalf("SearchByTitle(%q): %v", tc.ftsSubstr, err)
			}
			foundFTS := false
			for _, h := range ftsHits {
				if h.EntryID == tc.wantID {
					foundFTS = true
					break
				}
			}
			if !foundFTS {
				t.Fatalf("FTS SearchByTitle(%q) missed EntryID %s; got %+v", tc.ftsSubstr, tc.wantID, ftsHits)
			}
		})
	}

	// 4. Full StartMultiScrape end-to-end verification binds all 16 series cleanly to the exact expected EntryIDs.
	run, err := m.StartMultiScrape(ctx, "lib-unicode", bangumi.ScrapeModeForce, false)
	if err != nil {
		t.Fatalf("StartMultiScrape: %v", err)
	}
	deadline := time.After(10 * time.Second)
	for {
		var current ScrapeRun
		for _, item := range m.ScrapeRuns() {
			if item.ID == run.ID {
				current = item
				break
			}
		}
		if current.CompletedAt != "" {
			if current.Status != "success" || current.Matched != len(cases)*2 {
				t.Fatalf("multi-scrape finished with status=%s matched=%d/%d failed=%d",
					current.Status, current.Matched, len(cases)*2, current.Failed)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for multi-scrape")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for i, tc := range cases {
		metaA := readMetadata(t, store, fmt.Sprintf("series-a-%d", i))
		metaB := readMetadata(t, store, fmt.Sprintf("series-b-%d", i))
		if metaA.ExtEntryID != tc.wantID || metaB.ExtEntryID != tc.wantID {
			t.Fatalf("%s bound ExtEntryID: localA=%q localB=%q, want %q", tc.name, metaA.ExtEntryID, metaB.ExtEntryID, tc.wantID)
		}
		if cjk.ExactTitleKey(tc.localA) == "" {
			t.Fatalf("empty ExactTitleKey for %q", tc.localA)
		}
	}
}

func TestGallerySurgicalUnicodePatchDriftConcurrencyFallbackAndIdempotency(t *testing.T) {
	oldThreshold := atomic.SwapInt64(&sidecarSurgicalPatchThreshold, 10)
	t.Cleanup(func() { atomic.StoreInt64(&sidecarSurgicalPatchThreshold, oldThreshold) })

	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})

	// Build 220 all-ages fictional gallery rows with:
	//   - Multiple empty / punctuation-only rows creating ext_entries.rowid != ext_fts.rowid drift holes
	//   - Dirty rows at head, middle (across >64 gap), and tail covering all 5 Unicode families
	//   - One entry whose title is ONLY a single Kangxi radical ("⿓") that had NO ext_fts row in v1
	var rows []patchFixtureGalleryRow
	emptyGIDs := map[int64]bool{10002: true, 10003: true, 10010: true, 10050: true, 10095: true, 10150: true}
	dirtySpecs := map[int64]struct {
		title    string
		titleJPN string
		oldNT    string
		oldNA    string
		oldFTS   string
		absentV1 bool
		queryNFC string
		ftsToken string
	}{
		10004: {
			title:    "[星光社] ス\u3099ターライト物語",
			titleJPN: "[星光社] ホ\u309Aケット星図",
			oldNT:    "星光社すたらぃと物語",
			oldNA:    "星光社ほけつと星図",
			oldFTS:   "星 光 社 す た ら い と 物 語",
			queryNFC: "[星光社] ズターライト物語",
			ftsToken: "ポケット星図",
		},
		10060: {
			title:    "[青空堂] ｽﾀｰﾗｲﾄ･ｶﾞｸｴﾝ",
			titleJPN: "[青空堂] あおそ\u3099ら日記",
			oldNT:    "青空堂legacyhalfwidth",
			oldNA:    "青空堂あおそら日記",
			oldFTS:   "青 空 堂 legacyhalfwidth",
			queryNFC: "[青空堂] スターライト・ガクエン",
			ftsToken: "あおぞら日記",
		},
		10120: {
			title:    "⿓", // lone Kangxi radical: empty FTS in v1, "龙" in v2 -> exercises pendingAppends!
			titleJPN: "",
			oldNT:    "",
			oldNA:    "",
			oldFTS:   "",
			absentV1: true,
			queryNFC: "龙",
			ftsToken: "龙",
		},
		10185: {
			title:    "[Atelier] Cafe\u0301 Lumie\u0300re",
			titleJPN: "[Atelier] 森のは\u309Aん屋",
			oldNT:    "ateliercafelumiere",
			oldNA:    "atelier森のはん屋",
			oldFTS:   "atelier cafe lumiere",
			queryNFC: "[Atelier] Café Lumière",
			ftsToken: "ぱん屋",
		},
		10218: {
			title:    "[白鸟] ⿁火のランタン",
			titleJPN: "[白鸟] ⿓と⿂の青空図鑑",
			oldNT:    "白鸟火のランタン",
			oldNA:    "白鸟との青空図鑑",
			oldFTS:   "白 鸟 火 の ら ん た ん",
			queryNFC: "[白鸟] 鬼火のランタン",
			ftsToken: "青空图鉴",
		},
	}

	for i := int64(1); i <= 220; i++ {
		gid := 10000 + i
		if emptyGIDs[gid] {
			rows = append(rows, patchFixtureGalleryRow{gid: gid, title: "---", titleJPN: "...", category: "Non-H"})
			continue
		}
		if spec, ok := dirtySpecs[gid]; ok {
			rows = append(rows, patchFixtureGalleryRow{gid: gid, title: spec.title, titleJPN: spec.titleJPN, category: "Non-H"})
			continue
		}
		rows = append(rows, patchFixtureGalleryRow{
			gid:      gid,
			title:    fmt.Sprintf("[青空社] 银河铁道旅行记 第%03d章", i),
			titleJPN: fmt.Sprintf("[青空社] 銀河鉄道旅行記 第%03d話", i),
			category: "Non-H",
		})
	}

	upstreamA := filepath.Join(root, "gallery_a.sqlite")
	createPatchGalleryUpstream(t, upstreamA, true, rows)
	srcA := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "Large Gallery A",
		LocalPath: upstreamA,
	})
	syncManagerFixture(t, m, srcA, false, "success")

	// Add a second unrelated source B to verify zero cross-source blocking during srcA Phase 2.
	upstreamB := filepath.Join(root, "gallery_b.sqlite")
	createPatchGalleryUpstream(t, upstreamB, false, []patchFixtureGalleryRow{
		{gid: 20001, title: "[星川] 晨曦书店物语", titleJPN: "[星川] 晨曦書店物語", category: "Non-H"},
		{gid: 20002, title: "[星川] 晴空铁道便笺", titleJPN: "[星川] 晴空鉄道便箋", category: "Non-H"},
	})
	srcB := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "Independent Source B",
		LocalPath: upstreamB,
	})
	syncManagerFixture(t, m, srcB, false, "success")

	seedMetadataLibrary(t, store, "lib-patch", true)
	seedMetadataSeries(t, store, "series-a", "lib-patch", "[星光社] ズターライト物語")
	seedMetadataSeries(t, store, "series-b", "lib-patch", "[星川] 晨曦书店物语")
	seedMetadataSeries(t, store, "series-fallback", "lib-patch", "银河铁道旅行记 第015章")
	execManagerFixture(t, store.DB(), `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,title,alternate_titles_json,authors_json,match_origin,updated_at)
VALUES('series-fallback',9001,1,'[青空社] 银河铁道旅行记 第015章','[]','[]','auto','')`)
	if _, err := m.SetLibrarySources(ctx, "lib-patch", []string{srcA.ID, srcB.ID}); err != nil {
		t.Fatal(err)
	}

	previousSrcA, err := store.GetMetadataSource(ctx, srcA.ID)
	if err != nil {
		t.Fatal(err)
	}
	indexPathA := m.indexPath(srcA.ID)
	m.Close()

	// Degrade srcA's sidecar to legacy v1 with drift holes + missing FTS for lone Kangxi radical.
	legacyOverrides := make(map[string]struct{ normTitle, normAlt, ftsText string })
	absentFTS := make(map[string]bool)
	for gid, spec := range dirtySpecs {
		eid := strconv.FormatInt(gid, 10)
		legacyOverrides[eid] = struct{ normTitle, normAlt, ftsText string }{spec.oldNT, spec.oldNA, spec.oldFTS}
		if spec.absentV1 {
			absentFTS[eid] = true
		}
	}
	degradeSidecarToLegacyV1(t, indexPathA, legacyOverrides, absentFTS)

	// Confirm the legacy v1 sidecar really has drift (ext_entries.rowid != ext_fts.rowid)
	// and truly lacks cjk_index_version + lacks entry 10120 in ext_fts before upgrade.
	{
		checkDB, err := sql.Open("sqlite", indexPathA)
		if err != nil {
			t.Fatal(err)
		}
		var entryRID, ftsRID int64
		if err := checkDB.QueryRow(`SELECT rowid FROM ext_entries WHERE entry_id='10218'`).Scan(&entryRID); err != nil {
			t.Fatal(err)
		}
		if err := checkDB.QueryRow(`SELECT rowid FROM ext_fts WHERE entry_id='10218'`).Scan(&ftsRID); err != nil {
			t.Fatal(err)
		}
		if entryRID == ftsRID {
			t.Fatalf("test setup error: expected drift between ext_entries.rowid (%d) and ext_fts.rowid (%d)", entryRID, ftsRID)
		}
		var cnt10120 int
		if err := checkDB.QueryRow(`SELECT COUNT(*) FROM ext_fts WHERE entry_id='10120'`).Scan(&cnt10120); err != nil || cnt10120 != 0 {
			t.Fatalf("test setup error: expected 10120 absent from v1 ext_fts, got count=%d err=%v", cnt10120, err)
		}
		_ = checkDB.Close()
	}

	// Prepare a fake cover service so concurrent FetchFallbackNSFWCover exercises manager_cover.go locking too.
	var jpegCover bytes.Buffer
	if err := jpeg.Encode(&jpegCover, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	covers, err := NewCoverService(CoverConfig{
		DataDir:        root,
		RequestsPerSec: 200,
		Burst:          50,
		Client: &http.Client{Transport: managerTransport(func(r *http.Request) (*http.Response, error) {
			return managerResponse(r, http.StatusOK, bytes.NewReader(jpegCover.Bytes())), nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reopen manager WITHOUT letting startup finish before we test Phase 2 concurrency:
	// First verify NewManager mounts legacy v1 immediately and upgrades srcA cleanly.
	var logBuf bytes.Buffer
	restarted, err := NewManager(store, nil, covers, root, slog.New(slog.NewTextHandler(&logBuf, nil)), ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)

	// Wait for initial startup surgical patch to complete.
	waitManagerWG(t, restarted)

	// Assert checkpoint 1: FTS5 integrity-check passes on patched index.db!
	assertFTS5IntegrityCheck(t, indexPathA)

	// Assert checkpoint 2: cjk_index_version == "2" in memory & on disk, sourceGeneration preserved, no fallback warning.
	if strings.Contains(logBuf.String(), "falling back to full rebuild") {
		t.Fatalf("surgical patch unexpectedly fell back to full rebuild:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), "gallery sidecar unicode surgical patch completed") {
		t.Fatalf("expected surgical patch completion log, got:\n%s", logBuf.String())
	}
	restarted.mu.RLock()
	curA := restarted.sidecars[srcA.ID]
	restarted.mu.RUnlock()
	if curA == nil || curA.CJKIndexVersion() != sidecarCJKIndexVersion {
		t.Fatalf("in-memory CJKIndexVersion = %v, want %q", curA, sidecarCJKIndexVersion)
	}
	onDiskA, err := OpenSidecarStore(srcA.ID, upstreamA, indexPathA, SchemaGalleryV1)
	if err != nil {
		t.Fatal(err)
	}
	defer onDiskA.Close()
	if onDiskA.CJKIndexVersion() != sidecarCJKIndexVersion {
		t.Fatalf("on-disk CJKIndexVersion = %q, want %q", onDiskA.CJKIndexVersion(), sidecarCJKIndexVersion)
	}
	savedA, err := store.GetMetadataSource(ctx, srcA.ID)
	if err != nil || sourceGeneration(savedA) != sourceGeneration(previousSrcA) {
		t.Fatalf("sourceGeneration changed after surgical patch: before=%q after=%q err=%v",
			sourceGeneration(previousSrcA), sourceGeneration(savedA), err)
	}

	// Assert checkpoint 3: all dirty rows (including lone Kangxi radical 10120 via pendingAppends)
	// are bidirectionally searchable AND all clean rows remain 0% damaged.
	for gid, spec := range dirtySpecs {
		eid := strconv.FormatInt(gid, 10)
		exactHits, err := onDiskA.SearchByTitle(ctx, spec.queryNFC, 10)
		if err != nil {
			t.Fatalf("SearchByTitle(NFC %q) for gid %d: %v", spec.queryNFC, gid, err)
		}
		if len(exactHits) == 0 || exactHits[0].EntryID != eid {
			t.Fatalf("patched exact lookup for gid %d (%q) = %+v, want top %s", gid, spec.queryNFC, exactHits, eid)
		}
		rawHits, err := onDiskA.SearchByTitle(ctx, spec.title, 10)
		if err != nil {
			t.Fatalf("SearchByTitle(raw %q) for gid %d: %v", spec.title, gid, err)
		}
		if len(rawHits) == 0 || rawHits[0].EntryID != eid {
			t.Fatalf("patched reverse lookup for gid %d (%q) = %+v, want top %s", gid, spec.title, rawHits, eid)
		}
		ftsHits, err := onDiskA.SearchByTitle(ctx, spec.ftsToken, 10)
		if err != nil {
			t.Fatalf("FTS SearchByTitle(%q) for gid %d: %v", spec.ftsToken, gid, err)
		}
		found := false
		for _, h := range ftsHits {
			if h.EntryID == eid {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("patched FTS lookup(%q) missed gid %d; hits=%+v", spec.ftsToken, gid, ftsHits)
		}
	}
	// Spot-check unaffected clean rows across head, middle, and tail.
	for _, cleanIdx := range []int64{1, 15, 77, 140, 220} {
		wantID := strconv.FormatInt(10000+cleanIdx, 10)
		q := fmt.Sprintf("[青空社] 银河铁道旅行记 第%03d章", cleanIdx)
		hits, err := onDiskA.SearchByTitle(ctx, q, 5)
		if err != nil || len(hits) == 0 || hits[0].EntryID != wantID {
			t.Fatalf("unaffected row %s damaged: hits=%+v err=%v", wantID, hits, err)
		}
	}

	// Assert checkpoint 4: concurrent continuous search stress during Phase 2.
	// Re-degrade srcA to v1, reopen manager with a deterministic Phase 2 gate hook,
	// verify srcB completes searches with zero blocking while srcA is inside Phase 2,
	// and verify concurrent readers on srcA see ZERO ErrUnavailable and succeed with v2.
	onDiskA.Close()
	restarted.Close()
	degradeSidecarToLegacyV1(t, indexPathA, legacyOverrides, absentFTS)

	mStress, err := NewManager(store, nil, covers, root, nil, ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mStress.Close)
	waitManagerWG(t, mStress) // let auto startup finish first so we control Phase 2 explicitly

	// Degrade once more on disk after closing mStress, open with manual hook before triggering patch.
	mStress.Close()
	degradeSidecarToLegacyV1(t, indexPathA, legacyOverrides, absentFTS)

	// Open with high threshold so startup does not auto-run surgical patch yet;
	// instead load v1 sidecar, attach Phase 2 hook, then invoke rebuildSourceIndex directly.
	atomic.StoreInt64(&sidecarSurgicalPatchThreshold, 10)
	mGate := &Manager{
		store:               store,
		covers:              covers,
		root:                filepath.Join(root, "extmeta"),
		importedCovers:      filepath.Join(root, "imported-covers"),
		ctx:                 ctx,
		cancel:              func() {},
		activeSync:          make(map[string]bool),
		sourceSyncWork:      make(map[string]sourceSyncWork),
		sidecars:            make(map[string]*SidecarStore),
		patching:            make(map[string]chan struct{}),
		dictionaries:        make(map[string]*TagDictionary),
		mappings:            make(map[string][]MappingRecord),
		galleryWake:         make(chan struct{}, 1),
		activeTitleRefresh:  make(map[string]bool),
		ingestWake:          make(chan struct{}, 1),
		ingestDebounce:      defaultIngestScrapeDebounce,
		pendingIngestSeries: make(map[string]struct{}),
	}
	if err := mGate.loadSource(savedA); err != nil {
		t.Fatal(err)
	}
	savedB, err := store.GetMetadataSource(ctx, srcB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := mGate.loadSource(savedB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		mGate.mu.Lock()
		for id, sc := range mGate.sidecars {
			_ = sc.Close()
			delete(mGate.sidecars, id)
		}
		mGate.mu.Unlock()
	})

	phase2Entered := make(chan struct{})
	phase2Release := make(chan struct{})
	mGate.patchPhase2HookForTest = func(_ context.Context, _ string) {
		close(phase2Entered)
		<-phase2Release
	}

	patchErrCh := make(chan error, 1)
	go func() {
		patchErrCh <- mGate.rebuildSourceIndex(ctx, srcA.ID)
	}()

	select {
	case <-phase2Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Phase 2 hook was not reached")
	}

	// While srcA is paused inside Phase 2 (after m.unloadSource(srcA.ID) & m.mu.Unlock()):
	// 1. Source B searches MUST succeed immediately without blocking on srcA!
	for i := 0; i < 20; i++ {
		resB, err := mGate.SearchCandidates(ctx, "series-b", srcB.ID, "晨曦书店物语")
		if err != nil {
			t.Fatalf("source B blocked or failed during srcA Phase 2: %v", err)
		}
		cands := resB.Candidates.([]*Entry)
		if len(cands) == 0 || cands[0].EntryID != "20001" {
			t.Fatalf("source B returned unexpected candidates during srcA Phase 2: %+v", cands)
		}
	}

	// 2. Launch concurrent readers against srcA (SearchCandidates, entry, matchSidecar, FetchFallbackNSFWCover)
	//    while Phase 2 is active, then release Phase 2 and verify ZERO ErrUnavailable!
	var wg sync.WaitGroup
	var errCount atomic.Int64
	var unavailCount atomic.Int64
	var firstErr atomic.Value
	recordErr := func(err error) {
		errCount.Add(1)
		if errors.Is(err, ErrUnavailable) {
			unavailCount.Add(1)
		}
		firstErr.CompareAndSwap(nil, err)
	}

	nsfwCtx := database.WithUserScope(ctx, database.UserScope{UserID: "reader-1", AllLibraries: true, AllowNSFW: true, ShowNSFW: true})
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := 0; iter < 15; iter++ {
				switch (worker + iter) % 4 {
				case 0:
					res, err := mGate.SearchCandidates(ctx, "series-a", srcA.ID, "[星光社] ズターライト物語")
					if err != nil {
						recordErr(err)
						return
					}
					cands := res.Candidates.([]*Entry)
					if len(cands) == 0 || cands[0].EntryID != "10004" {
						recordErr(fmt.Errorf("expected 10004 after patch wait, got %+v", cands))
						return
					}
				case 1:
					e, err := mGate.entry(ctx, srcA.ID, "10120")
					if err != nil || e == nil || e.EntryID != "10120" {
						recordErr(fmt.Errorf("entry(10120) = (%+v, %v)", e, err))
						return
					}
				case 2:
					det, err := mGate.matchSidecarWithRawDetailed(ctx, srcA.ID, []string{"[Atelier] Café Lumière"}, nil, []string{"[Atelier] Café Lumière"}, "", nil, nil)
					if err != nil || det.entry == nil || det.entry.EntryID != "10185" {
						recordErr(fmt.Errorf("matchSidecar(10185) = (%+v, %v)", det, err))
						return
					}
				case 3:
					mGate.InvalidateFallbackCoverCache()
					raw, mt, err := mGate.FetchFallbackNSFWCover(nsfwCtx, "series-fallback")
					if err != nil || len(raw) == 0 || mt != "image/jpeg" {
						recordErr(fmt.Errorf("FetchFallbackNSFWCover = (%d bytes, %q, %v)", len(raw), mt, err))
						return
					}
				}
			}
		}(w)
	}

	// Let concurrent srcA readers enter m.patching[srcA.ID] wait state, then release Phase 2.
	time.Sleep(40 * time.Millisecond)
	close(phase2Release)

	if err := <-patchErrCh; err != nil {
		t.Fatalf("rebuildSourceIndex during stress test: %v", err)
	}
	wg.Wait()
	if errCount.Load() > 0 {
		t.Fatalf("concurrent readers saw %d errors (ErrUnavailable=%d), first=%v",
			errCount.Load(), unavailCount.Load(), firstErr.Load())
	}
	assertFTS5IntegrityCheck(t, indexPathA)

	// Assert checkpoint 6: second restart skips in 0ms without rewriting index.db.
	mGate.mu.Lock()
	for id, sc := range mGate.sidecars {
		_ = sc.Close()
		delete(mGate.sidecars, id)
	}
	mGate.mu.Unlock()

	statBefore, err := os.Stat(indexPathA)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	var secondLog bytes.Buffer
	reopen2, err := NewManager(store, nil, nil, root, slog.New(slog.NewTextHandler(&secondLog, nil)), ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopen2.Close)
	waitManagerWG(t, reopen2)

	statAfter, err := os.Stat(indexPathA)
	if err != nil {
		t.Fatal(err)
	}
	if !statAfter.ModTime().Equal(statBefore.ModTime()) {
		t.Fatalf("second restart unexpectedly modified v2 index.db: before=%v after=%v", statBefore.ModTime(), statAfter.ModTime())
	}
	if strings.Contains(secondLog.String(), "surgical patch") || strings.Contains(secondLog.String(), "rebuild") {
		t.Fatalf("second restart unexpectedly triggered upgrade work:\n%s", secondLog.String())
	}
	reopen2.mu.RLock()
	if needsSidecarIndexUpgrade(reopen2.sidecars[srcA.ID]) {
		t.Fatal("needsSidecarIndexUpgrade returned true for already-upgraded v2 sidecar")
	}
	reopen2.mu.RUnlock()
}

func TestGallerySurgicalPatchFallbackOnDisorderAndRowCountMismatch(t *testing.T) {
	oldThreshold := atomic.SwapInt64(&sidecarSurgicalPatchThreshold, 10)
	t.Cleanup(func() { atomic.StoreInt64(&sidecarSurgicalPatchThreshold, oldThreshold) })

	for _, tc := range []struct {
		name            string
		corruptDisorder bool
		corruptCount    bool
	}{
		{name: "non_monotonic_ext_fts_falls_back_to_staging", corruptDisorder: true},
		{name: "row_count_mismatch_falls_back_to_staging", corruptCount: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store, m, root := newTestManager(t, ManagerOptions{})

			var rows []patchFixtureGalleryRow
			for i := int64(1); i <= 40; i++ {
				gid := 30000 + i
				title := fmt.Sprintf("[星川] 晴空铁道第%02d话", i)
				if i == 5 {
					title = "[星川] ホ\u309Aケット冒険記"
				} else if i == 25 {
					title = "[星川] ⿁火のランタン"
				} else if i == 10 || i == 20 {
					title = "---" // empty-FTS gap to also verify v2 staging rowid alignment!
				}
				rows = append(rows, patchFixtureGalleryRow{gid: gid, title: title, category: "Non-H"})
			}
			upstream := filepath.Join(root, "gallery_fallback.sqlite")
			createPatchGalleryUpstream(t, upstream, false, rows)
			src := addManagerSource(t, m, database.MetadataSource{
				Kind:      KindOfflineSQLite,
				Name:      "Fallback Gallery",
				LocalPath: upstream,
			})
			syncManagerFixture(t, m, src, false, "success")
			prevSrc, err := store.GetMetadataSource(ctx, src.ID)
			if err != nil {
				t.Fatal(err)
			}
			indexPath := m.indexPath(src.ID)
			m.Close()

			degradeSidecarToLegacyV1(t, indexPath, map[string]struct{ normTitle, normAlt, ftsText string }{
				"30005": {normTitle: "legacy", ftsText: "legacy"},
				"30025": {normTitle: "legacy", ftsText: "legacy"},
			}, nil)

			if tc.corruptDisorder {
				// Inject out-of-order ext_fts entry_ids by reversing rowids in ext_fts.
				db, err := sql.Open("sqlite", indexPath)
				if err != nil {
					t.Fatal(err)
				}
				execManagerFixture(t, db, `
CREATE TEMP TABLE tmp_fts AS SELECT entry_id, text FROM ext_fts ORDER BY CAST(entry_id AS INTEGER) DESC;
DELETE FROM ext_fts;
INSERT INTO ext_fts(entry_id, text) SELECT entry_id, text FROM tmp_fts;
DROP TABLE tmp_fts;
PRAGMA journal_mode = DELETE;`)
				_ = db.Close()
			}
			if tc.corruptCount {
				// Add one extra row to upstream gallery so upstream COUNT(*) != sidecar EntryCount().
				db, err := sql.Open("sqlite", upstream)
				if err != nil {
					t.Fatal(err)
				}
				execManagerFixture(t, db, `INSERT INTO gallery(gid, token, title, title_jpn, category, thumb, rating) VALUES(30099, 'tok99', '[星川] 新增番外篇', '', 'Non-H', 'https://covers.example.test/g-30099.jpg', 4.5)`)
				_ = db.Close()
			}

			var logBuf bytes.Buffer
			restarted, err := NewManager(store, nil, nil, root, slog.New(slog.NewTextHandler(&logBuf, nil)), ManagerOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restarted.Close)
			waitManagerWG(t, restarted)

			if !strings.Contains(logBuf.String(), "falling back to full rebuild") {
				t.Fatalf("expected fallback warning log, got:\n%s", logBuf.String())
			}
			assertFTS5IntegrityCheck(t, indexPath)

			restarted.mu.RLock()
			cur := restarted.sidecars[src.ID]
			restarted.mu.RUnlock()
			if cur == nil || cur.CJKIndexVersion() != sidecarCJKIndexVersion {
				t.Fatalf("CJKIndexVersion after fallback = %v, want %q", cur, sidecarCJKIndexVersion)
			}

			// Verify sourceGeneration fields were NOT modified by staging fallback rebuild.
			saved, err := store.GetMetadataSource(ctx, src.ID)
			if err != nil || sourceGeneration(saved) != sourceGeneration(prevSrc) {
				t.Fatalf("sourceGeneration changed after fallback: before=%q after=%q err=%v",
					sourceGeneration(prevSrc), sourceGeneration(saved), err)
			}

			// Verify rebuilt v2 sidecar has explicit ext_fts.rowid == ext_entries.rowid alignment
			// even across empty-title gaps (30010, 30020)!
			checkDB, err := sql.Open("sqlite", indexPath)
			if err != nil {
				t.Fatal(err)
			}
			defer checkDB.Close()
			var mismatched int
			if err := checkDB.QueryRow(`
SELECT COUNT(*)
FROM ext_fts f
JOIN ext_entries e ON e.entry_id = f.entry_id
WHERE f.rowid <> e.rowid`).Scan(&mismatched); err != nil {
				t.Fatal(err)
			}
			if mismatched != 0 {
				t.Fatalf("v2 rebuilt sidecar has %d rows where ext_fts.rowid != ext_entries.rowid", mismatched)
			}

			// Verify dirty rows are now searchable via NFC!
			hits, err := cur.SearchByTitle(ctx, "[星川] ポケット冒険記", 5)
			if err != nil || len(hits) == 0 || hits[0].EntryID != "30005" {
				t.Fatalf("search after fallback = (%+v, %v), want 30005", hits, err)
			}
			hits2, err := cur.SearchByTitle(ctx, "[星川] 鬼火のランタン", 5)
			if err != nil || len(hits2) == 0 || hits2[0].EntryID != "30025" {
				t.Fatalf("search after fallback = (%+v, %v), want 30025", hits2, err)
			}
		})
	}
}

func TestGallerySurgicalPatchZeroDirtyRowsFastPath(t *testing.T) {
	oldThreshold := atomic.SwapInt64(&sidecarSurgicalPatchThreshold, 10)
	t.Cleanup(func() { atomic.StoreInt64(&sidecarSurgicalPatchThreshold, oldThreshold) })

	store, m, root := newTestManager(t, ManagerOptions{})

	var rows []patchFixtureGalleryRow
	for i := int64(1); i <= 25; i++ {
		rows = append(rows, patchFixtureGalleryRow{
			gid:      40000 + i,
			title:    fmt.Sprintf("[星光社] 干净标题第%02d册", i),
			category: "Non-H",
		})
	}
	upstream := filepath.Join(root, "gallery_clean.sqlite")
	createPatchGalleryUpstream(t, upstream, false, rows)
	src := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "Clean Gallery",
		LocalPath: upstream,
	})
	syncManagerFixture(t, m, src, false, "success")
	indexPath := m.indexPath(src.ID)
	m.Close()

	// Remove only cjk_index_version to exercise the len(dirty) == 0 fast path.
	db, err := sql.Open("sqlite", indexPath)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, db, `DELETE FROM ext_meta WHERE key = 'cjk_index_version'; PRAGMA journal_mode = DELETE;`)
	_ = db.Close()

	var logBuf bytes.Buffer
	restarted, err := NewManager(store, nil, nil, root, slog.New(slog.NewTextHandler(&logBuf, nil)), ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	waitManagerWG(t, restarted)

	if strings.Contains(logBuf.String(), "falling back") {
		t.Fatalf("zero-dirty-row fast path unexpectedly fell back:\n%s", logBuf.String())
	}
	restarted.mu.RLock()
	cur := restarted.sidecars[src.ID]
	restarted.mu.RUnlock()
	if cur == nil || cur.CJKIndexVersion() != sidecarCJKIndexVersion {
		t.Fatalf("CJKIndexVersion = %v, want %q", cur, sidecarCJKIndexVersion)
	}
	assertFTS5IntegrityCheck(t, indexPath)
}

func TestSelectGalleryAndOpenMetaPreFiltering(t *testing.T) {
	t.Parallel()

	t.Run("selectGalleryMatch tier2 requireCover filters coverless hit before conflict guard", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "1", Score: 0.99, tier: matchTierCoreExact,
				gallery: &galleryMatch{
					gid: 1, tier: matchTierCoreExact, active: true, hasCover: false,
					cores: []string{"starlight"}, authors: []string{"authorone"},
				},
			},
			{
				EntryID: "2", Score: 0.96, tier: matchTierCoreExact,
				gallery: &galleryMatch{
					gid: 2, tier: matchTierCoreExact, active: true, hasCover: true,
					cores: []string{"starlight"}, authors: []string{"authortwo"},
				},
			},
		}
		// Without requireCover, conflicting authors in the same tier brake.
		if got, ok := selectGalleryMatch(hits, false); ok {
			t.Fatalf("selectGalleryMatch(requireCover=false) = %+v, want conflict brake", got)
		}
		// With requireCover=true, coverless entry 1 is filtered out before peer conflict checks.
		got, ok := selectGalleryMatch(hits, true)
		if !ok || got.EntryID != "2" {
			t.Fatalf("selectGalleryMatch(requireCover=true) = (%+v, %v), want covered entry 2", got, ok)
		}
	})

	t.Run("selectOpenMetaMatch skips leading issueConflict hit", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "10", Score: 0.99, issueConflict: true,
				openMeta: &openMetaMatch{issueConflict: true, hasCover: true, cores: []string{"starlight"}, authors: []string{"authorone"}},
			},
			{
				EntryID: "11", Score: 0.96,
				openMeta: &openMetaMatch{hasCover: true, cores: []string{"starlight"}, authors: []string{"authortwo"}},
			},
		}
		got, ok := selectOpenMetaMatch(hits, false)
		if !ok || got.EntryID != "11" {
			t.Fatalf("selectOpenMetaMatch = (%+v, %v), want valid entry 11", got, ok)
		}
	})

	t.Run("selectOpenMetaMatch requireCover skips leading coverless hit without false conflict", func(t *testing.T) {
		hits := []SearchMatch{
			{
				EntryID: "20", Score: 0.99,
				openMeta: &openMetaMatch{hasCover: false, cores: []string{"starlight"}, authors: []string{"authorone"}},
			},
			{
				EntryID: "21", Score: 0.96,
				openMeta: &openMetaMatch{hasCover: true, cores: []string{"starlight"}, authors: []string{"authortwo"}},
			},
		}
		got, ok := selectOpenMetaMatch(hits, true)
		if !ok || got.EntryID != "21" {
			t.Fatalf("selectOpenMetaMatch(requireCover=true) = (%+v, %v), want covered entry 21", got, ok)
		}
	})

	t.Run("selectOpenMetaMatch skips nil openMeta and low-score head", func(t *testing.T) {
		hits := []SearchMatch{
			{EntryID: "30", Score: 0.99, openMeta: nil},
			{EntryID: "31", Score: 0.90, openMeta: &openMetaMatch{hasCover: true, cores: []string{"other"}}},
			{EntryID: "32", Score: 0.97, openMeta: &openMetaMatch{hasCover: true, cores: []string{"starlight"}}},
		}
		got, ok := selectOpenMetaMatch(hits, true)
		if !ok || got.EntryID != "32" {
			t.Fatalf("selectOpenMetaMatch = (%+v, %v), want entry 32", got, ok)
		}
	})

	t.Run("selectOpenMetaMatch still brakes on two valid conflicting hits within 0.05", func(t *testing.T) {
		hits := []SearchMatch{
			{EntryID: "40", Score: 0.98, openMeta: &openMetaMatch{hasCover: true, cores: []string{"alpha"}, authors: []string{"authorone"}}},
			{EntryID: "41", Score: 0.96, openMeta: &openMetaMatch{hasCover: true, cores: []string{"alpha"}, authors: []string{"authortwo"}}},
		}
		if got, ok := selectOpenMetaMatch(hits, true); ok {
			t.Fatalf("selectOpenMetaMatch = %+v, want conflict brake", got)
		}
	})
}

func TestHasGalleryTagTablesCachedInSidecarStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()

	// 1. Upstream WITH gid_tid + tag tables.
	upWithTags := filepath.Join(dir, "with_tags.sqlite")
	idxWithTags := filepath.Join(dir, "with_tags.index.db")
	createPatchGalleryUpstream(t, upWithTags, true, []patchFixtureGalleryRow{
		{
			gid:      50001,
			title:    "[星光社] 晨曦物语",
			category: "Non-H",
			tags:     []string{"artist:aozora", "other:anthology"},
		},
	})
	if err := BuildSidecarIndex(ctx, upWithTags, idxWithTags, SchemaGalleryV1, nil); err != nil {
		t.Fatal(err)
	}
	scWith, err := OpenSidecarStore("src-with", upWithTags, idxWithTags, SchemaGalleryV1)
	if err != nil {
		t.Fatal(err)
	}
	defer scWith.Close()
	if !scWith.hasGalleryTagTables {
		t.Fatal("expected hasGalleryTagTables=true when gid_tid and tag tables exist")
	}
	hits, err := scWith.SearchByTitle(ctx, "晨曦物语", 5)
	if err != nil || len(hits) != 1 || hits[0].gallery == nil || !hits[0].gallery.isAnthology {
		t.Fatalf("expected anthology tag detected via cached hasGalleryTagTables, got hits=%+v err=%v", hits, err)
	}

	// 2. Upstream WITHOUT gid_tid + tag tables.
	upNoTags := filepath.Join(dir, "no_tags.sqlite")
	idxNoTags := filepath.Join(dir, "no_tags.index.db")
	createPatchGalleryUpstream(t, upNoTags, false, []patchFixtureGalleryRow{
		{gid: 50002, title: "[星光社] 晴空物语", category: "Non-H"},
	})
	if err := BuildSidecarIndex(ctx, upNoTags, idxNoTags, SchemaGalleryV1, nil); err != nil {
		t.Fatal(err)
	}
	scNo, err := OpenSidecarStore("src-no", upNoTags, idxNoTags, SchemaGalleryV1)
	if err != nil {
		t.Fatal(err)
	}
	defer scNo.Close()
	if scNo.hasGalleryTagTables {
		t.Fatal("expected hasGalleryTagTables=false when gid_tid/tag tables are absent")
	}
	hitsNo, err := scNo.SearchByTitle(ctx, "晴空物语", 5)
	if err != nil || len(hitsNo) != 1 || hitsNo[0].EntryID != "50002" {
		t.Fatalf("expected clean search without tag tables, got hits=%+v err=%v", hitsNo, err)
	}
}

func TestStripUnpairedEdgeBracketsSinglePassEquivalence(t *testing.T) {
	t.Parallel()

	// Reference multi-pass implementation to assert 100% behavioral equivalence.
	reference := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "" {
			return ""
		}
		openToClose := func(r rune) (rune, bool) {
			switch r {
			case '[':
				return ']', true
			case '【':
				return '】', true
			case '［':
				return '］', true
			case '(':
				return ')', true
			case '（':
				return '）', true
			default:
				return 0, false
			}
		}
		isClose := func(r rune) bool {
			switch r {
			case ']', '】', '］', ')', '）':
				return true
			default:
				return false
			}
		}
		for {
			runes := []rune(strings.TrimSpace(s))
			if len(runes) == 0 {
				return ""
			}
			matched := make([]bool, len(runes))
			type stackItem struct {
				idx   int
				close rune
			}
			var stack []stackItem
			for i, r := range runes {
				if closeR, ok := openToClose(r); ok {
					stack = append(stack, stackItem{idx: i, close: closeR})
				} else if isClose(r) {
					for j := len(stack) - 1; j >= 0; j-- {
						if stack[j].close == r {
							matched[stack[j].idx] = true
							matched[i] = true
							stack = stack[:j]
							break
						}
					}
				}
			}
			start, end := 0, len(runes)
			for start < end {
				r := runes[start]
				_, isOpen := openToClose(r)
				if !matched[start] && (isOpen || isClose(r)) {
					start++
					continue
				}
				break
			}
			for end > start {
				r := runes[end-1]
				_, isOpen := openToClose(r)
				if !matched[end-1] && (isOpen || isClose(r)) {
					end--
					continue
				}
				break
			}
			next := strings.TrimSpace(string(runes[start:end]))
			if next == s {
				return next
			}
			s = next
		}
	}

	inputs := []string{
		"",
		"   ",
		"星光物语",
		"日本語]",
		"[中国語",
		"苍穹物语 (前篇)",
		"苍穹物语 (前篇))",
		"(苍穹物语 (前篇)",
		"[前篇] 苍穹物语",
		"]星光物语[",
		"[ [ 星光物语 ] ] ]",
		" ( [ 星光物语 ) ] ",
		"【  [星光物语 (前篇)) 】",
		"   [ ( ] )   ",
		"(((",
		")))",
		"［ ( 青空铁道 ) ］ ]",
		"（星光旅途） ） ）",
		"【 【 青空书店",
		"  ]  [  (  星川物语 (第1卷)  )  ]  [  ",
	}
	for _, in := range inputs {
		got := stripUnpairedEdgeBrackets(in)
		want := reference(in)
		if got != want {
			t.Errorf("stripUnpairedEdgeBrackets(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGallerySurgicalPatchFTSQueryPlansAndSmallOpenMetaUpgrade(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})

	// 1. Verify ext_fts rowid & MATCH+rowid queries do not trigger full scans or temp B-trees.
	upGallery := filepath.Join(root, "plan_gallery.sqlite")
	idxGallery := filepath.Join(root, "plan_gallery.index.db")
	createPatchGalleryUpstream(t, upGallery, false, []patchFixtureGalleryRow{
		{gid: 60001, title: "[星光社] 晨曦星图", category: "Non-H"},
		{gid: 60002, title: "[星光社] 晴空铁道", category: "Non-H"},
	})
	if err := BuildSidecarIndex(ctx, upGallery, idxGallery, SchemaGalleryV1, nil); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", idxGallery)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tc := range []struct {
		name string
		sql  string
		args []any
	}{
		{"exact_rowid", `EXPLAIN QUERY PLAN SELECT CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid = ?`, []any{1}},
		{"range_asc", `EXPLAIN QUERY PLAN SELECT rowid, CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid >= ? AND rowid <= ? ORDER BY rowid ASC LIMIT 1`, []any{1, 2}},
		{"range_desc", `EXPLAIN QUERY PLAN SELECT rowid, CAST(entry_id AS INTEGER), entry_id FROM ext_fts WHERE rowid <= ? AND rowid >= ? ORDER BY rowid DESC LIMIT 1`, []any{2, 1}},
		{"spot_match", `EXPLAIN QUERY PLAN SELECT 1 FROM ext_fts WHERE ext_fts MATCH ? AND rowid = ? LIMIT 1`, []any{`"星" + "光"`, 1}},
	} {
		details := func() []string {
			rows, err := db.QueryContext(ctx, tc.sql, tc.args...)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			defer rows.Close()
			var details []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			return details
		}()
		joined := strings.Join(details, " | ")
		t.Logf("plan[%s]: %s", tc.name, joined)
		if strings.Contains(strings.ToUpper(joined), "USE TEMP B-TREE") {
			t.Errorf("%s unexpectedly uses TEMP B-TREE: %s", tc.name, joined)
		}
	}

	// 2. Verify small mangaalpha_meta_v1 legacy sidecar upgrades via .staging cleanly without changing sourceGeneration.
	upOpen := filepath.Join(root, "open_meta.sqlite")
	openDB, err := sql.Open("sqlite", upOpen)
	if err != nil {
		t.Fatal(err)
	}
	execManagerFixture(t, openDB, `
CREATE TABLE entries (
  id TEXT PRIMARY KEY,
  title TEXT,
  title_alt TEXT,
  authors TEXT,
  summary TEXT,
  tags TEXT,
  category TEXT,
  cover_url TEXT,
  rating REAL,
  is_nsfw INTEGER,
  updated_at INTEGER,
  extra_json TEXT
);
INSERT INTO entries(id, title, title_alt, authors, category, cover_url, rating, is_nsfw, updated_at, extra_json)
VALUES('open-1', 'ホ`+"\u309A"+`ケット冒険記', 'Cafe`+"\u0301"+` Starlight', '["青空"]', 'Manga', 'https://covers.example.test/open-1.jpg', 4.8, 0, 1700000000, '{}');`)
	_ = openDB.Close()

	srcOpen := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "Small OpenMeta",
		LocalPath: upOpen,
	})
	syncManagerFixture(t, m, srcOpen, false, "success")
	prevOpen, err := store.GetMetadataSource(ctx, srcOpen.ID)
	if err != nil {
		t.Fatal(err)
	}
	idxOpen := m.indexPath(srcOpen.ID)
	m.Close()

	degradeSidecarToLegacyV1(t, idxOpen, map[string]struct{ normTitle, normAlt, ftsText string }{
		"open-1": {normTitle: "legacyopen", normAlt: "legacyalt", ftsText: "legacyopen"},
	}, nil)

	restarted, err := NewManager(store, nil, nil, root, nil, ManagerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	waitManagerWG(t, restarted)

	assertFTS5IntegrityCheck(t, idxOpen)
	restarted.mu.RLock()
	scOpen := restarted.sidecars[srcOpen.ID]
	restarted.mu.RUnlock()
	if scOpen == nil || scOpen.CJKIndexVersion() != sidecarCJKIndexVersion {
		t.Fatalf("small openMeta CJKIndexVersion = %v, want %q", scOpen, sidecarCJKIndexVersion)
	}
	savedOpen, err := store.GetMetadataSource(ctx, srcOpen.ID)
	if err != nil || sourceGeneration(savedOpen) != sourceGeneration(prevOpen) {
		t.Fatalf("small openMeta sourceGeneration changed: before=%q after=%q err=%v",
			sourceGeneration(prevOpen), sourceGeneration(savedOpen), err)
	}
	hits, err := scOpen.SearchByTitle(ctx, "ポケット冒険記", 5)
	if err != nil || len(hits) == 0 || hits[0].EntryID != "open-1" {
		t.Fatalf("upgraded small openMeta search = (%+v, %v), want open-1", hits, err)
	}
}

func TestPatchGalleryV1SidecarUnicodeReentrantGuard(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})

	upstream := filepath.Join(root, "gallery_reentrant.sqlite")
	createPatchGalleryUpstream(t, upstream, false, []patchFixtureGalleryRow{
		{gid: 70001, title: "[星光社] 晨曦物语", category: "Non-H"},
		{gid: 70002, title: "[星光社] ホ\u309Aケット星図", category: "Non-H"},
		{gid: 70003, title: "[星光社] 晴空铁道", category: "Non-H"},
	})
	src := addManagerSource(t, m, database.MetadataSource{
		Kind:      KindOfflineSQLite,
		Name:      "Reentrant Patch Gallery",
		LocalPath: upstream,
	})
	syncManagerFixture(t, m, src, false, "success")
	savedSrc, err := store.GetMetadataSource(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Direct reentrant call while m.patching[src.ID] is already active must return ErrBusy
	//    without overwriting/closing/deleting the existing channel or unloading the sidecar.
	existingCh := make(chan struct{})
	m.mu.Lock()
	origSidecar := m.sidecars[src.ID]
	m.patching[src.ID] = existingCh
	m.mu.Unlock()
	t.Cleanup(func() {
		m.mu.Lock()
		if m.patching[src.ID] == existingCh {
			delete(m.patching, src.ID)
		}
		m.mu.Unlock()
		select {
		case <-existingCh:
		default:
			close(existingCh)
		}
	})

	if err := m.patchGalleryV1SidecarUnicode(ctx, savedSrc); !errors.Is(err, ErrBusy) {
		t.Fatalf("reentrant patchGalleryV1SidecarUnicode = %v, want ErrBusy", err)
	}

	m.mu.RLock()
	gotCh := m.patching[src.ID]
	gotSidecar := m.sidecars[src.ID]
	m.mu.RUnlock()
	if gotCh != existingCh {
		t.Fatalf("m.patching[%q] was overwritten or deleted: got=%v want=%v", src.ID, gotCh, existingCh)
	}
	select {
	case <-existingCh:
		t.Fatal("existing patching channel was unexpectedly closed by reentrant call")
	default:
	}
	if gotSidecar != origSidecar || gotSidecar == nil {
		t.Fatalf("sidecar handle was unexpectedly unloaded/changed by reentrant call")
	}

	// Release the simulated active patch slot.
	m.mu.Lock()
	delete(m.patching, src.ID)
	m.mu.Unlock()
	close(existingCh)

	// 2. Defer cleanup must only delete m.patching[src.ID] when it still points to its own patchDone
	//    channel (never deleting a different channel installed for the same source ID).
	sentinelCh := make(chan struct{})
	var ownPatchDone chan struct{}
	m.mu.Lock()
	m.patchPhase2HookForTest = func(_ context.Context, id string) {
		m.mu.Lock()
		ownPatchDone = m.patching[id]
		m.patching[id] = sentinelCh
		m.mu.Unlock()
	}
	m.mu.Unlock()
	t.Cleanup(func() {
		m.mu.Lock()
		m.patchPhase2HookForTest = nil
		if m.patching[src.ID] == sentinelCh {
			delete(m.patching, src.ID)
		}
		m.mu.Unlock()
		select {
		case <-sentinelCh:
		default:
			close(sentinelCh)
		}
	})

	if err := m.patchGalleryV1SidecarUnicode(ctx, savedSrc); err != nil {
		t.Fatalf("patchGalleryV1SidecarUnicode with replaced channel failed: %v", err)
	}
	if ownPatchDone == nil {
		t.Fatal("expected Phase 2 hook to observe active patchDone channel")
	}
	select {
	case <-ownPatchDone:
	default:
		t.Fatal("expected own patchDone channel to be closed on defer exit")
	}
	m.mu.RLock()
	afterCh := m.patching[src.ID]
	m.mu.RUnlock()
	if afterCh != sentinelCh {
		t.Fatalf("defer deleted non-matching m.patching[%q]: got=%v want=%v", src.ID, afterCh, sentinelCh)
	}
	select {
	case <-sentinelCh:
		t.Fatal("non-matching sentinel channel was unexpectedly closed")
	default:
	}
}

type syncedPatchLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncedPatchLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncedPatchLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func findJSONLogRecord(t *testing.T, raw, msg string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			return rec
		}
	}
	return nil
}

func TestSidecarMigrationLogsDurationMS(t *testing.T) {
	t.Run("surgical_patch", func(t *testing.T) {
		oldThreshold := atomic.SwapInt64(&sidecarSurgicalPatchThreshold, 1)
		t.Cleanup(func() { atomic.StoreInt64(&sidecarSurgicalPatchThreshold, oldThreshold) })

		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "gallery_duration.sqlite")
		createPatchGalleryUpstream(t, upstream, false, []patchFixtureGalleryRow{
			{gid: 80001, title: "[星光社] 晨曦物语", category: "Non-H"},
			{gid: 80002, title: "[星光社] ホ\u309Aケット星図", category: "Non-H"},
			{gid: 80003, title: "[星光社] 晴空铁道", category: "Non-H"},
		})
		src := addManagerSource(t, m, database.MetadataSource{
			Kind:      KindOfflineSQLite,
			Name:      "Surgical Patch Duration Gallery",
			LocalPath: upstream,
		})
		syncManagerFixture(t, m, src, false, "success")
		indexPath := m.indexPath(src.ID)
		m.Close()

		degradeSidecarToLegacyV1(t, indexPath, map[string]struct{ normTitle, normAlt, ftsText string }{
			"80002": {normTitle: "legacy", normAlt: "", ftsText: "legacy"},
		}, nil)

		var logs syncedPatchLogBuffer
		restarted, err := NewManager(store, nil, nil, root, slog.New(slog.NewJSONHandler(&logs, nil)), ManagerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restarted.Close)
		waitManagerWG(t, restarted)

		rec := findJSONLogRecord(t, logs.String(), "gallery sidecar unicode surgical patch completed")
		if rec == nil {
			t.Fatalf("missing surgical patch completion log:\n%s", logs.String())
		}
		if rec["sourceId"] != src.ID {
			t.Fatalf("sourceId = %v, want %q", rec["sourceId"], src.ID)
		}
		if _, ok := rec["scan_ms"].(float64); !ok {
			t.Fatalf("expected scan_ms field in %+v", rec)
		}
		if _, ok := rec["patch_ms"].(float64); !ok {
			t.Fatalf("expected patch_ms field in %+v", rec)
		}
		if dur, ok := rec["duration_ms"].(float64); !ok || dur < 1 {
			t.Fatalf("expected duration_ms >= 1, got %v in %+v", rec["duration_ms"], rec)
		}
	})

	t.Run("full_rebuild", func(t *testing.T) {
		oldThreshold := atomic.SwapInt64(&sidecarSurgicalPatchThreshold, 100_000)
		t.Cleanup(func() { atomic.StoreInt64(&sidecarSurgicalPatchThreshold, oldThreshold) })

		store, m, root := newTestManager(t, ManagerOptions{})
		upstream := filepath.Join(root, "gallery_rebuild_duration.sqlite")
		createPatchGalleryUpstream(t, upstream, false, []patchFixtureGalleryRow{
			{gid: 81001, title: "[青空社] 晨曦星图", category: "Non-H"},
			{gid: 81002, title: "[青空社] ホ\u309Aケット冒険記", category: "Non-H"},
		})
		src := addManagerSource(t, m, database.MetadataSource{
			Kind:      KindOfflineSQLite,
			Name:      "Full Rebuild Duration Gallery",
			LocalPath: upstream,
		})
		syncManagerFixture(t, m, src, false, "success")
		indexPath := m.indexPath(src.ID)
		m.Close()

		degradeSidecarToLegacyV1(t, indexPath, map[string]struct{ normTitle, normAlt, ftsText string }{
			"81002": {normTitle: "legacy", normAlt: "", ftsText: "legacy"},
		}, nil)

		var logs syncedPatchLogBuffer
		restarted, err := NewManager(store, nil, nil, root, slog.New(slog.NewJSONHandler(&logs, nil)), ManagerOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restarted.Close)
		waitManagerWG(t, restarted)

		rec := findJSONLogRecord(t, logs.String(), "metadata sidecar index rebuilt")
		if rec == nil {
			t.Fatalf("missing full rebuild completion log:\n%s", logs.String())
		}
		if rec["sourceId"] != src.ID {
			t.Fatalf("sourceId = %v, want %q", rec["sourceId"], src.ID)
		}
		if dur, ok := rec["duration_ms"].(float64); !ok || dur < 1 {
			t.Fatalf("expected duration_ms >= 1, got %v in %+v", rec["duration_ms"], rec)
		}
	})
}
