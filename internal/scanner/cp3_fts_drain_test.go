package scanner

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

// TestCP3BatchScan500CJKBooksDrainsFTSBeforeCompletionCallback verifies CP-3 #1a:
// Scanning 500 books with Traditional Chinese, Japanese Kana, and NFD dakuten
// titles drains search_fts_dirty to 0 BEFORE the scan completion callback fires,
// and immediate Simplified / Hiragana / NFC / NFD searches hit 100% on both
// SeriesPage and BooksPage (even when the background FTS worker is delayed).
func TestCP3BatchScan500CJKBooksDrainsFTSBeforeCompletionCallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tmpDir := t.TempDir()

	// Delay background FTS worker by 1 hour so ONLY synchronous DrainSearchFTSDirty
	// inside scanner.Manager.runJob can clear search_fts_dirty.
	store, err := database.OpenWithOptions(filepath.Join(tmpDir, "cp3-scan-500.db"), database.OpenOptions{
		FTSStartDelay: time.Hour,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	defer store.Close()

	// Build a local library directory containing 25 series x 20 books = 500 books
	// with Traditional Chinese, Katakana/Chouonpu, and NFD dakuten characters.
	rootDir := filepath.Join(tmpDir, "library")
	seriesSpecs := []struct {
		dirName   string
		bookStem  string
		wantQuery []string
	}{
		{
			dirName:   "蒼穹戰記 測試篇",
			bookStem:  "蒼穹戰記_試作卷",
			wantQuery: []string{"苍穹战记", "蒼穹戰記"},
		},
		{
			dirName:   "星屑のフリーレン試験",
			bookStem:  "フリーレン記録",
			wantQuery: []string{"ふりれん", "ふりーれん", "フリレン", "フリーレン"},
		},
		{
			// NFD decomposed dakuten: カ + U+3099 (ガ), ハ + U+3099 (バ), ホ + U+309A (ポ)
			dirName:   "カ\u3099ラスのハ\u3099ルフ\u3099工房",
			bookStem:  "ホ\u309aケット機械",
			wantQuery: []string{"ガラスのバルブ工房", "カ\u3099ラスのハ\u3099ルフ\u3099工房", "がらすのばるぶ工房"},
		},
	}

	const totalSeries = 25
	const booksPerSeries = 20 // 25 * 20 = 500 books
	for sIdx := 0; sIdx < totalSeries; sIdx++ {
		var dirName, bookStem string
		if sIdx < len(seriesSpecs) {
			dirName = seriesSpecs[sIdx].dirName
			bookStem = seriesSpecs[sIdx].bookStem
		} else {
			dirName = fmt.Sprintf("銀河鐵道 測試系列 %02d カ\u3099イト\u3099", sIdx)
			bookStem = fmt.Sprintf("銀河鐵道 試作卷 %02d", sIdx)
		}
		seriesDir := filepath.Join(rootDir, dirName)
		if err := os.MkdirAll(seriesDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", seriesDir, err)
		}
		for bIdx := 1; bIdx <= booksPerSeries; bIdx++ {
			bookPath := filepath.Join(seriesDir, fmt.Sprintf("%s_%02d.cbz", bookStem, bIdx))
			// Zero-unpack invariant: scan reads filenames/stat only, never archive bytes.
			if err := os.WriteFile(bookPath, []byte("stub"), 0o644); err != nil {
				t.Fatalf("write %s: %v", bookPath, err)
			}
		}
	}

	lib := database.Library{
		ID:           "lib-cp3-500",
		Name:         "CP3Local500",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:cp3-500",
		RootPath:     rootDir,
		Enabled:      true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := New(store, oneonefive.New(store, logger), logger)
	defer mgr.Close()

	type callbackCheck struct {
		status     string
		dirtyCount int
		dirtyErr   error
		seriesHits map[string]int64
		bookHits   map[string]int64
		searchErr  error
	}
	doneCh := make(chan callbackCheck, 1)
	var once sync.Once
	mgr.AddCompletionListener(func(libraryID, runID, trigger, status string) {
		if libraryID != lib.ID {
			return
		}
		once.Do(func() {
			res := callbackCheck{
				status:     status,
				seriesHits: make(map[string]int64),
				bookHits:   make(map[string]int64),
			}
			// Check search_fts_dirty == 0 AT THE EXACT INSTANT the completion callback fires!
			res.dirtyErr = store.DB().QueryRowContext(ctx, `SELECT count(*) FROM search_fts_dirty`).Scan(&res.dirtyCount)
			for _, q := range []string{
				"苍穹战记", "ふりれん", "ガラスのバルブ工房", "カ\u3099ラスのハ\u3099ルフ\u3099工房", "银河铁道",
			} {
				_, sTotal, err := store.SeriesPage(ctx, database.SeriesQuery{Search: q, Size: 50})
				if err != nil && res.searchErr == nil {
					res.searchErr = fmt.Errorf("SeriesPage(%q): %w", q, err)
				}
				res.seriesHits[q] = sTotal

				_, bTotal, err := store.BooksPage(ctx, database.BookQuery{Search: q, Size: 50})
				if err != nil && res.searchErr == nil {
					res.searchErr = fmt.Errorf("BooksPage(%q): %w", q, err)
				}
				res.bookHits[q] = bTotal
			}
			// Also test NFC query matching NFD dakuten book filename directly ("ポケット機械").
			for _, bq := range []string{"ポケット機械", "ホ\u309aケット機械"} {
				_, bTotal, err := store.BooksPage(ctx, database.BookQuery{Search: bq, Size: 50})
				if err != nil && res.searchErr == nil {
					res.searchErr = fmt.Errorf("BooksPage(%q): %w", bq, err)
				}
				res.bookHits[bq] = bTotal
			}
			doneCh <- res
		})
	})

	if _, err := mgr.StartLibrary(ctx, lib.ID, "manual"); err != nil {
		t.Fatalf("StartLibrary: %v", err)
	}

	var got callbackCheck
	select {
	case got = <-doneCh:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for 500-book scan completion callback")
	}

	if got.status != "success" {
		t.Fatalf("scan status = %q, want success", got.status)
	}
	if got.dirtyErr != nil || got.dirtyCount != 0 {
		t.Fatalf("search_fts_dirty at scan completion callback = %d (err=%v), want 0", got.dirtyCount, got.dirtyErr)
	}
	if got.searchErr != nil {
		t.Fatalf("immediate FTS search in completion callback failed: %v", got.searchErr)
	}

	wantSeries := map[string]int64{
		"苍穹战记":      1,
		"ふりれん":      1,
		"ガラスのバルブ工房": 1,
		"カ\u3099ラスのハ\u3099ルフ\u3099工房": 1,
		"银河铁道": 22,
	}
	for q, want := range wantSeries {
		if got.seriesHits[q] != want {
			t.Fatalf("SeriesPage(%q) at completion = %d, want %d", q, got.seriesHits[q], want)
		}
	}
	wantBooks := map[string]int64{
		"苍穹战记":      20,
		"ふりれん":      20,
		"ガラスのバルブ工房": 20,
		"カ\u3099ラスのハ\u3099ルフ\u3099工房": 20,
		"ポケット機械":                      20,
		"ホ\u309aケット機械":                20,
		"银河铁道":                        22 * 20,
	}
	for q, want := range wantBooks {
		if got.bookHits[q] != want {
			t.Fatalf("BooksPage(%q) at completion = %d, want %d", q, got.bookHits[q], want)
		}
	}
}
