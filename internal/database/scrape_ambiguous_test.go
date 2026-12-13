package database

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScrapeCandidatesIdempotentMigrationAndShelfTriggerExclusion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// §1.2 invariant: scrape_candidates_json must NEVER enter shelfSeriesMetadataColumns
	// because scrape_status already drives shelf catalog invalidation.
	if strings.Contains(shelfSeriesMetadataColumns, "scrape_candidates_json") {
		t.Fatalf("shelfSeriesMetadataColumns must not contain scrape_candidates_json: %s", shelfSeriesMetadataColumns)
	}

	// Open a fresh real DB, drop scrape_candidates_json to simulate pre-v4.5 database,
	// then reopen to verify idempotent migration restores the column cleanly.
	dbPath := filepath.Join(t.TempDir(), "legacy_v44.db")
	s1, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.DB().ExecContext(ctx, `ALTER TABLE series_metadata DROP COLUMN scrape_candidates_json`); err != nil {
		_ = s1.Close()
		t.Fatalf("drop scrape_candidates_json: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen pre-v4.5 DB failed: %v", err)
	}
	defer s2.Close()

	var defVal string
	if err := s2.DB().QueryRowContext(ctx, `SELECT dflt_value FROM pragma_table_info('series_metadata') WHERE name='scrape_candidates_json'`).Scan(&defVal); err != nil {
		t.Fatalf("scrape_candidates_json not restored by migration: %v", err)
	}
	if defVal != "'[]'" {
		t.Fatalf("scrape_candidates_json default = %q, want \"'[]'\"", defVal)
	}
}

func TestScrapeAmbiguousPersistenceFilterAutoClearAndUnionInheritance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, lib := range []Library{
		{ID: "lib_p1", Name: "Phys 1", ProviderType: ProviderLocal, RootCID: "local:p1", RootPath: "/p1", Enabled: true},
		{ID: "lib_p2", Name: "Phys 2", ProviderType: ProviderLocal, RootCID: "local:p2", RootPath: "/p2", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []struct {
		id, lib, name string
	}{
		{"s_amb", "lib_p1", "同名漫画"},
		{"s_unm", "lib_p1", "未命中漫画"},
		{"s_clear_ext", "lib_p1", "扩展清空漫画"},
		{"s_union_amb", "lib_p2", "联合同名作"},
		{"s_union_none", "lib_p1", "联合同名作"},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan1')`, stmt.id, stmt.lib, stmt.id, stmt.name, stmt.lib+"/"+stmt.name, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'','01.cbz',100,1,?,?,'scan1')`, "b_"+stmt.id, stmt.id, stmt.lib, "/"+stmt.id+"/01.cbz", stmt.id, now, now); err != nil {
			t.Fatal(err)
		}
	}

	vols := 12
	sc := 8.1
	cands := []ScrapeCandidateSummary{
		{SubjectID: 101, Name: "A", NameCN: "同名漫画A", Authors: []string{"作者甲"}, PlatformLabel: "漫画", TotalVolumes: &vols, Rank: 3000, Score: &sc, Confidence: 0.99, CoverURL: "https://api.bgm.tv/v0/subjects/101/image?type=common", Reason: "同名候选"},
		{SubjectID: 102, Name: "B", NameCN: "同名漫画B", Authors: []string{"作者乙"}, PlatformLabel: "漫画", Rank: 4000, Confidence: 0.98, CoverURL: "https://api.bgm.tv/v0/subjects/102/image?type=common", Reason: "同名候选"},
		{SubjectID: 103, Name: "C", NameCN: "同名漫画C", Authors: []string{"作者丙"}, PlatformLabel: "漫画", Rank: 5000, Confidence: 0.97, CoverURL: "https://api.bgm.tv/v0/subjects/103/image?type=common", Reason: "同名候选"},
		{SubjectID: 104, Name: "D", NameCN: "超额候选", Authors: []string{"作者丁"}, PlatformLabel: "漫画", Rank: 6000, Confidence: 0.96, CoverURL: "https://api.bgm.tv/v0/subjects/104/image?type=common"},
	}

	sAmb, err := store.SeriesByID(ctx, "s_amb")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesAmbiguous(ctx, sAmb, 0.99, false, cands); err != nil {
		t.Fatal(err)
	}
	meta, err := store.SeriesMetadataByID(ctx, sAmb)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ScrapeStatus != ScrapeStatusAmbiguous || len(meta.ScrapeCandidates) != 3 {
		t.Fatalf("MarkSeriesAmbiguous stored status=%q len=%d, want ambiguous/3", meta.ScrapeStatus, len(meta.ScrapeCandidates))
	}

	sUnm, _ := store.SeriesByID(ctx, "s_unm")
	if err := store.MarkSeriesScrapeStatusWithNSFW(ctx, sUnm, ScrapeStatusUnmatched, 0.2, false); err != nil {
		t.Fatal(err)
	}

	// Filter bookshelf by scrape_status=ambiguous
	ambItems, ambTotal, err := store.SeriesPage(ctx, SeriesQuery{ScrapeStatus: ScrapeStatusAmbiguous, Page: 0, Size: 20})
	if err != nil {
		t.Fatal(err)
	}
	if ambTotal != 1 || len(ambItems) != 1 || ambItems[0].ID != "s_amb" {
		t.Fatalf("SeriesPage(scrape_status=ambiguous) = total=%d items=%+v, want only s_amb", ambTotal, ambItems)
	}

	// Union library inheritance: layer 1 (lib_p1) has scrape_status='none', layer 2 (lib_p2) has 'ambiguous' ->
	// union series MUST inherit ambiguous + scrape_candidates_json over plain 'none'!
	sUnionNone, _ := store.SeriesByID(ctx, "s_union_none")
	if err := store.MarkSeriesScrapeStatusWithNSFW(ctx, sUnionNone, ScrapeStatusNone, 0, false); err != nil {
		t.Fatal(err)
	}
	sUnionAmb, _ := store.SeriesByID(ctx, "s_union_amb")
	if err := store.MarkSeriesAmbiguous(ctx, sUnionAmb, 0.99, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Union Amb", true, []string{"lib_p1", "lib_p2"})
	if err != nil {
		t.Fatal(err)
	}
	unionItems, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, ScrapeStatus: ScrapeStatusAmbiguous, Page: 0, Size: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundUnion := false
	for _, it := range unionItems {
		if it.Name == "联合同名作" {
			foundUnion = true
			um, mErr := store.SeriesMetadataByID(ctx, it)
			if mErr != nil || um.ScrapeStatus != ScrapeStatusAmbiguous || len(um.ScrapeCandidates) != 2 {
				t.Fatalf("union inherited metadata = %+v err=%v, want ambiguous with 2 candidates", um, mErr)
			}
		}
	}
	if !foundUnion {
		t.Fatalf("union series 联合同名作 did not inherit ambiguous status: %+v", unionItems)
	}

	// Auto-clear checks:
	// 1) ApplyScrapedMetadata clears scrape_candidates_json
	if _, err := store.ApplyScrapedMetadata(ctx, sAmb, ScrapedMetadata{SubjectID: 101, Confidence: 1, Title: "同名漫画A", MatchOrigin: "manual"}); err != nil {
		t.Fatal(err)
	}
	m1, _ := store.SeriesMetadataByID(ctx, sAmb)
	if m1.ScrapeStatus != ScrapeStatusMatched || len(m1.ScrapeCandidates) != 0 {
		t.Fatalf("ApplyScrapedMetadata did not clear candidates: %+v", m1)
	}

	// 2) MarkSeriesAmbiguous -> ClearSeriesBangumiBinding clears candidates
	if err := store.MarkSeriesAmbiguous(ctx, sAmb, 0.95, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	m2, err := store.ClearSeriesBangumiBinding(ctx, sAmb)
	if err != nil || len(m2.ScrapeCandidates) != 0 || m2.ScrapeStatus != ScrapeStatusNone {
		t.Fatalf("ClearSeriesBangumiBinding did not clear candidates: %+v err=%v", m2, err)
	}

	// 3) MarkSeriesAmbiguous -> MarkSeriesScrapeStatusWithNSFW(unmatched) clears candidates
	if err := store.MarkSeriesAmbiguous(ctx, sAmb, 0.95, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesScrapeStatusWithNSFW(ctx, sAmb, ScrapeStatusUnmatched, 0.2, false); err != nil {
		t.Fatal(err)
	}
	m3, _ := store.SeriesMetadataByID(ctx, sAmb)
	if m3.ScrapeStatus != ScrapeStatusUnmatched || len(m3.ScrapeCandidates) != 0 {
		t.Fatalf("MarkSeriesScrapeStatusWithNSFW(unmatched) did not clear candidates: %+v", m3)
	}

	// 4) MarkSeriesAmbiguous -> ClearSeriesExternalBinding clears candidates
	sClearExt, err := store.SeriesByIDAny(ctx, "s_clear_ext", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesAmbiguous(ctx, sClearExt, 0.95, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	m4, err := store.ClearSeriesExternalBinding(ctx, sClearExt)
	if err != nil || len(m4.ScrapeCandidates) != 0 {
		t.Fatalf("ClearSeriesExternalBinding did not clear candidates: %+v err=%v", m4, err)
	}

	// 5) MarkSeriesAmbiguous must NEVER overwrite a manual/bound series, and ScrapeSummaryDetailed
	// reports ambiguous separately so pendingCount excludes ambiguous series.
	if _, err := store.ApplyScrapedMetadata(ctx, sAmb, ScrapedMetadata{
		SubjectID:   99001,
		MatchOrigin: "manual",
		Confidence:  1.0,
		Title:       "Manual Bound Series",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesAmbiguous(ctx, sAmb, 0.85, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	m5, err := store.SeriesMetadataByID(ctx, sAmb)
	if err != nil || m5.ScrapeStatus != ScrapeStatusMatched || m5.MatchOrigin != "manual" || m5.BgmSubjectID == nil || *m5.BgmSubjectID != 99001 || len(m5.ScrapeCandidates) != 0 {
		t.Fatalf("MarkSeriesAmbiguous overwrote manual binding: %+v err=%v", m5, err)
	}
	// Bind one visible union series manually and verify MarkSeriesAmbiguous does not overwrite it
	// and ScrapeSummaryDetailed counts matched, unmatched, and ambiguous distinctly.
	if len(unionItems) == 0 {
		t.Fatalf("expected non-empty unionItems")
	}
	if _, err := store.ApplyScrapedMetadata(ctx, unionItems[0], ScrapedMetadata{
		SubjectID:   99002,
		MatchOrigin: "manual",
		Confidence:  1.0,
		Title:       "Manual Union Bound Series",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesAmbiguous(ctx, unionItems[0], 0.85, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkSeriesAmbiguous(ctx, sClearExt, 0.88, false, cands[:2]); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	matchedCnt, unmatchedCnt, ambigCnt, totalCnt, err := store.ScrapeSummaryDetailed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if matchedCnt < 1 || unmatchedCnt < 1 || ambigCnt < 1 || totalCnt < matchedCnt+unmatchedCnt+ambigCnt {
		t.Fatalf("ScrapeSummaryDetailed = (matched=%d unmatched=%d ambiguous=%d total=%d), want all >= 1",
			matchedCnt, unmatchedCnt, ambigCnt, totalCnt)
	}
}
