package bangumi

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// TestCP3BulkScrapeTagsDrainsFTSBeforeCompletion verifies CP-3 #1b:
// Bulk Bangumi scraping of Traditional/Kana/NFD metadata tags drains
// search_fts_dirty to 0 BEFORE marking the scrape run completed, so immediate
// Simplified / NFC / NFD tag searches on SeriesPage and BooksPage hit 100%
// even with the background FTS worker paused for 1 hour.
func TestCP3BulkScrapeTagsDrainsFTSBeforeCompletion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tmpDir := t.TempDir()

	store, err := database.OpenWithOptions(filepath.Join(tmpDir, "cp3-scrape.db"), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, database.Library{
		ID:           "lib-cp3-scrape",
		Name:         "CP3Scrape",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:cp3-scrape",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	const seriesCount = 30
	var subjectLines strings.Builder
	for i := 1; i <= seriesCount; i++ {
		sid := fmt.Sprintf("s-cp3-%03d", i)
		bid := fmt.Sprintf("b-cp3-%03d", i)
		title := fmt.Sprintf("蒼穹戰記試驗 %03d", i)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'lib-cp3-scrape',?,?,?,1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`,
			sid, fmt.Sprintf("cid-%03d", i), title, "CP3Scrape/"+title); err != nil {
			t.Fatalf("seed series %d: %v", i, err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,'lib-cp3-scrape',?,?,'Vol 01.cbz',1024,'',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan')`,
			bid, sid, fmt.Sprintf("fid-%03d", i), fmt.Sprintf("cid-%03d", i)); err != nil {
			t.Fatalf("seed book %d: %v", i, err)
		}
		rec := map[string]any{
			"id":       80000 + i,
			"type":     1,
			"platform": 1001,
			"name":     title,
			"name_cn":  title,
			"summary":  "測試簡介",
			"date":     "2026-01-01",
			"series":   true,
			"tags": []map[string]any{
				{"name": "漫畫", "count": 50},
				{"name": "異世界冒険", "count": 40},
				{"name": "ハ\u3099ルフ\u3099機械", "count": 30},
			},
		}
		raw, _ := json.Marshal(rec)
		subjectLines.Write(raw)
		subjectLines.WriteByte('\n')
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatal(err)
	}

	zipBytes, _ := buildMockArchiveZip(t, subjectLines.String())
	dumpPath := filepath.Join(tmpDir, "cp3-dump.zip")
	if err := os.WriteFile(dumpPath, zipBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := NewService(store, filepath.Join(tmpDir, "bangumi"), logger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	defer svc.Close()

	if err := svc.archive.ImportFromZipFile(ctx, dumpPath, "cp3-dump.zip", "2026-06-01T00:00:00Z"); err != nil {
		t.Fatalf("ImportFromZipFile: %v", err)
	}

	run, err := svc.StartBatchWithMode(ctx, "lib-cp3-scrape", ScrapeModeIncremental)
	if err != nil {
		t.Fatalf("StartBatchWithMode: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		cur, err := svc.Run(ctx, run.ID)
		if err != nil {
			t.Fatalf("svc.Run: %v", err)
		}
		if cur.Status == "success" || cur.Status == "partial" || cur.Status == "failed" {
			run = cur
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if run.Status != "success" || run.MatchedCount != seriesCount {
		t.Fatalf("scrape run = %+v, want status=success matched=%d", run, seriesCount)
	}

	// Immediately upon run reaching status=="success", search_fts_dirty MUST be 0!
	var dirty int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&dirty); err != nil || dirty != 0 {
		t.Fatalf("search_fts_dirty immediately after Bangumi scrape completion = %d (err=%v), want 0", dirty, err)
	}

	// Simplified & NFC/NFD tag queries MUST immediately match all 30 scraped series and books.
	for _, q := range []string{"tag:异世界冒险", "tag:バルブ机械", "tag:ハ\u3099ルフ\u3099機械"} {
		_, sTotal, err := store.SeriesPage(ctx, database.SeriesQuery{Search: q, Size: 50})
		if err != nil || sTotal != seriesCount {
			t.Fatalf("SeriesPage(%q) immediately after scrape = %d (err=%v), want %d", q, sTotal, err, seriesCount)
		}
		_, bTotal, err := store.BooksPage(ctx, database.BookQuery{Search: q, Size: 50})
		if err != nil || bTotal != seriesCount {
			t.Fatalf("BooksPage(%q) immediately after scrape = %d (err=%v), want %d", q, bTotal, err, seriesCount)
		}
	}
}
