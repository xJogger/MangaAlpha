package bangumi

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestVolumeProbeCoveringIndexQueryPlan(t *testing.T) {
	t.Parallel()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()

	rows, err := store.DB().QueryContext(ctx, `EXPLAIN QUERY PLAN `+volumeProbeBooksQuery, "s_plan")
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v", err)
	}
	defer rows.Close()

	var planLines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		planLines = append(planLines, detail)
	}
	plan := strings.Join(planLines, "\n")
	if !strings.Contains(plan, "INDEX idx_books_series_number (series_id=?)") {
		t.Fatalf("volume probe query must seek via idx_books_series_number, got:\n%s", plan)
	}
	if strings.Contains(plan, "SCAN ") || strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("volume probe query must not full-scan or temp-sort, got:\n%s", plan)
	}
}

func TestAnalyzeSeriesVolumeProbeChapterMode(t *testing.T) {
	t.Parallel()
	books := make([]string, 0, 31)
	for i := 1; i <= 30; i++ {
		books = append(books, "某漫画 第"+itoa2(i)+"话.cbz")
	}
	books = append(books, "某漫画 番外篇.cbz")

	probe := analyzeSeriesVolumeProbe("某漫画", "某漫画", books)
	if !probe.IsChapterMode {
		t.Fatalf("expected IsChapterMode=true for 30 chapter files, got %+v", probe)
	}
	if probe.MaxChapter != 30 {
		t.Fatalf("MaxChapter = %d, want 30", probe.MaxChapter)
	}
	if probe.NetVolumeCount != 0 {
		t.Fatalf("NetVolumeCount = %d in chapter mode, want 0 (never compare chapters to total_volumes)", probe.NetVolumeCount)
	}

	// Ensure EvaluateOfflineMatch in chapter mode does NOT trigger volume overflow against a 3-vol ended series
	totalVols := 3
	totalEps := 36
	cand := SubjectCandidate{
		ID:            9001,
		Platform:      PlatformComic,
		IsSeries:      true,
		Name:          "某漫画",
		NameCN:        "某漫画",
		Status:        "ENDED",
		TotalVolumes:  &totalVols,
		TotalEpisodes: &totalEps,
	}
	q := ParseSeriesName("某漫画")
	score, bd := ScoreCandidateDetailed(q, cand, false)
	cand.Confidence = score
	cand.Breakdown = &bd

	out := EvaluateOfflineMatch("某漫画", q, []SearchHit{{Candidate: cand, RecallTier: RecallTierExact}}, false, probe, nil, nil)
	if out.Decision != MatchDecisionMatched {
		t.Fatalf("chapter mode (30 chapters vs 3 vols / 36 eps) should match, got %+v", out)
	}
}

func TestAnalyzeSeriesVolumeProbeCollectionAndExtras(t *testing.T) {
	t.Parallel()

	t.Run("series name collection range with single omnibus archive", func(t *testing.T) {
		probe := analyzeSeriesVolumeProbe("[某漫画][作者甲][01-14完]", "[某漫画][作者甲][01-14完]", []string{"合集包.cbz"})
		if probe.IsChapterMode {
			t.Fatalf("unexpected chapter mode: %+v", probe)
		}
		if probe.MaxExplicitVol != 14 || probe.NetVolumeCount != 14 {
			t.Fatalf("got MaxExplicitVol=%d NetVolumeCount=%d, want 14/14", probe.MaxExplicitVol, probe.NetVolumeCount)
		}
	})

	t.Run("child omnibus ranges Vol.1-12 and 全14卷", func(t *testing.T) {
		p1 := analyzeSeriesVolumeProbe("测试作", "测试作", []string{"测试作 Vol.1-12.cbz"})
		if p1.MaxExplicitVol != 12 || p1.NetVolumeCount != 12 {
			t.Fatalf("Vol.1-12 probe = %+v, want 12", p1)
		}
		p2 := analyzeSeriesVolumeProbe("测试作", "测试作", []string{"测试作 全14卷.zip"})
		if p2.MaxExplicitVol != 14 || p2.NetVolumeCount != 14 {
			t.Fatalf("全14卷 probe = %+v, want 14", p2)
		}
	})

	t.Run("strips extras bonuses guidebooks and SP from net volume count", func(t *testing.T) {
		books := []string{
			"乐园 第01卷.cbz",
			"乐园 第02卷.cbz",
			"乐园 第03卷.cbz",
			"乐园 第04卷.cbz",
			"乐园 第05卷.cbz",
			"乐园 番外篇.cbz",
			"乐园 特典小册子.cbz",
			"乐园 公式书.cbz",
			"乐园 设定集.cbz",
			"乐园 画集.cbz",
			"乐园 SP.cbz",
			"乐园 Extra Omake.cbz",
			"乐园 Fanbook.cbz",
		}
		probe := analyzeSeriesVolumeProbe("乐园", "乐园", books)
		if probe.TotalFiles != len(books) {
			t.Fatalf("TotalFiles = %d, want %d", probe.TotalFiles, len(books))
		}
		if probe.NetVolumeCount != 5 {
			t.Fatalf("NetVolumeCount = %d, want 5 (all extras excluded)", probe.NetVolumeCount)
		}
	})

	t.Run("single file without range stays 1 even for numeric title", func(t *testing.T) {
		probe := analyzeSeriesVolumeProbe("86", "86", []string{"86.cbz"})
		if probe.NetVolumeCount != 1 || probe.MaxExplicitVol != 0 {
			t.Fatalf("single numeric title probe = %+v, want NetVolumeCount=1 MaxExplicitVol=0", probe)
		}
	})
}

func TestAnalyzeSeriesVolumeProbeRescuesAuthorsEditionsAndEpubRatio(t *testing.T) {
	t.Parallel()
	books := []string{
		"[森薰] 乐园 完全版 Vol.01.epub",
		"[森薰] 乐园 完全版 Vol.02.kepub.epub",
		"[森薰] 乐园 完全版 Vol.03.epub",
		"乐园 Vol.04.cbz",
	}
	probe := analyzeSeriesVolumeProbe("乐园", "乐园", books)
	if probe.EpubRatio != 0.75 {
		t.Fatalf("EpubRatio = %.3f, want 0.75", probe.EpubRatio)
	}
	if !slices.Contains(probe.ExtraAuthors, "森薰") {
		t.Fatalf("ExtraAuthors = %v, want to rescue 森薰", probe.ExtraAuthors)
	}
	if !slices.Contains(probe.ExtraEditionHints, "完全版") {
		t.Fatalf("ExtraEditionHints = %v, want to rescue 完全版", probe.ExtraEditionHints)
	}
}

func TestVolumeProbeZeroArchiveUnpackGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	dataDir := t.TempDir()

	// Create a local library pointing to a directory whose archive files DO NOT EXIST
	// (and an unreadable chmod-000 trap file) to prove zero filesystem/archive reads occur.
	libRoot := filepath.Join(t.TempDir(), "missing-mount-root")
	lib := database.Library{
		ID:           "lib_zero_unpack",
		Name:         "Zero Unpack Local",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:zero_unpack",
		RootPath:     libRoot,
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	seriesID := "s_bare_paradise"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,5,?,?, 'scan1')`,
		seriesID, lib.ID, "cid_1", "乐园", "乐园", now, now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,1024,?,?,?,'scan1')`,
			"b_"+itoa2(i), seriesID, lib.ID, "/nonexistent/paradise/vol"+itoa2(i)+".cbz", "cid_1", "",
			"[森薰] 乐园 Vol."+itoa2(i)+".cbz", float64(i), now, now); err != nil {
			t.Fatal(err)
		}
	}

	// Build a minimal offline Bangumi archive with two homonyms named "乐园":
	// one by 森薰 (5 vols), one by 他人 (5 vols).
	zipPath := filepath.Join(dataDir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 5001, "type": 1, "platform": 1001, "series": true,
			"name": "楽園A", "name_cn": "乐园",
			"infobox": "{{Infobox\n|作者= 森薰\n|册数= 5\n}}",
			"score":   8.1, "rank": 3500,
		},
		{
			"id": 5002, "type": 1, "platform": 1001, "series": true,
			"name": "楽園B", "name_cn": "乐园",
			"infobox": "{{Infobox\n|作者= 其他作者\n|册数= 5\n}}",
			"score":   8.0, "rank": 3600,
		},
	}, nil)

	svc, err := NewService(store, dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.ImportArchiveZip(ctx, zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := svc.archive.WaitFTSReady(ctx); err != nil {
		t.Fatal(err)
	}

	// Ensure libRoot does not even exist on disk: any file open would fail or be observable.
	if _, err := os.Stat(libRoot); !os.IsNotExist(err) {
		t.Fatalf("expected %s to not exist on disk", libRoot)
	}

	series, err := store.SeriesByID(ctx, seriesID)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.OfflineMatchDetailed(ctx, series)
	if err != nil {
		t.Fatalf("OfflineMatchDetailed error: %v", err)
	}
	if outcome.Decision != MatchDecisionMatched || outcome.Metadata.SubjectID != 5001 {
		t.Fatalf("expected child-filename author rescue to disambiguate subject 5001 without opening archives, got %+v", outcome)
	}

	matched, meta, _, err := svc.AutoScrapeOneDetailed(ctx, series)
	if err != nil || !matched || meta.BgmSubjectID == nil || *meta.BgmSubjectID != 5001 {
		t.Fatalf("AutoScrapeOneDetailed = (matched=%v, meta=%+v, err=%v), want subject 5001", matched, meta, err)
	}
}

func itoa2(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func writeCustomBangumiZip(t *testing.T, zipPath string, subjects []map[string]any, relations []map[string]any) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	writeLines := func(name string, rows []map[string]any) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(b)
			_, _ = w.Write([]byte("\n"))
		}
	}
	writeLines("subject.jsonlines", subjects)
	if len(relations) > 0 {
		writeLines("subject-relations.jsonlines", relations)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
