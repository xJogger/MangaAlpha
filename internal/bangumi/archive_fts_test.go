package bangumi

import (
	"archive/zip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func writeFTSFixtureZip(t *testing.T, zipPath string, extraSubjectID int64) {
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

	subjects := []map[string]any{
		{
			"id": 1001, "type": 1, "platform": 1001, "series": true,
			"name": "らんま1/2", "name_cn": "乱马1/2",
			"infobox": "{{Infobox\n|作者= 高桥留美子\n|别名={\n[港译|七笑拳 / 格斗喜剧]\n}\n|册数= 38完\n}}",
			"score":   8.2, "rank": 200,
		},
		{
			"id": 1002, "type": 1, "platform": 1001, "series": true,
			"name": "異世界冒険記", "name_cn": "异世界冒险记",
			"infobox": "{{Infobox\n|作者= 佐藤太郎\n|别名={\n[台译|奇幻异界大冒险]\n}\n}}",
			"score":   7.5, "rank": 1500,
		},
		{
			"id": 1003, "type": 1, "platform": 1001, "series": true,
			"name": "星屑の旅人", "name_cn": "星尘旅人",
			"infobox": "{{Infobox\n|作者= 铃木花子\n}}",
			"score":   7.8, "rank": 1200,
		},
		// Linked child tankobons for subject 1003 (3 normal + 1 extra formula book)
		{"id": 2001, "type": 1, "platform": 1001, "series": false, "name": "星屑の旅人 (1)", "name_cn": "星尘旅人 1"},
		{"id": 2002, "type": 1, "platform": 1001, "series": false, "name": "星屑の旅人 (2)", "name_cn": "星尘旅人 2"},
		{"id": 2003, "type": 1, "platform": 1001, "series": false, "name": "星屑の旅人 (3)", "name_cn": "星尘旅人 3"},
		{"id": 2004, "type": 1, "platform": 1001, "series": false, "name": "星屑の旅人 公式ガイドブック", "name_cn": "星尘旅人 公式书"},
	}
	if extraSubjectID > 0 {
		subjects = append(subjects, map[string]any{
			"id": extraSubjectID, "type": 1, "platform": 1001, "series": true,
			"name": "新追加作品", "name_cn": "新追加作品",
			"infobox": "{{Infobox\n|作者= 测试作者\n}}",
		})
	}
	writeLines("subject.jsonlines", subjects)
	writeLines("subject-relations.jsonlines", []map[string]any{
		{"subject_id": 1003, "relation_type": 1003, "related_subject_id": 2001, "order": 1},
		{"subject_id": 1003, "relation_type": 1003, "related_subject_id": 2002, "order": 2},
		{"subject_id": 1003, "relation_type": 1003, "related_subject_id": 2003, "order": 3},
		{"subject_id": 1003, "relation_type": 1003, "related_subject_id": 2004, "order": 4},
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveCompanionFTSColdStartZeroBlockAndConcurrentZeroBusy(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeFTSFixtureZip(t, zipPath, 0)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFileWithDigest(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z", "sha256:aaa111"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !idx.FTSReady() {
		t.Fatal("expected companion FTS index ready after import")
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate an existing archive DB WITHOUT companion fts.db (cold start upgrade)
	// AND inject a legacy glued alias directly into bgm_subjects.aliases_json (not in bgm_terms)
	if err := os.Remove(filepath.Join(dir, ftsCompanionFilename)); err != nil {
		t.Fatal(err)
	}
	rwDB, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(dir, "bangumi-archive.db"), "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rwDB.Exec(`UPDATE bgm_subjects SET aliases_json=? WHERE id=1002`,
		`[{"label":"别名","title":"遗留粘连港译甲 / 遗留粘连台译乙、别称丙"}]`)
	if closeErr := rwDB.Close(); err != nil || closeErr != nil {
		t.Fatalf("inject legacy glued alias: %v / %v", err, closeErr)
	}

	start := time.Now()
	reopened, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("NewArchiveIndex blocked cold start for %v", elapsed)
	}
	if !reopened.Ready() {
		t.Fatal("expected main archive index immediately ready on cold start")
	}

	// Hammer concurrent reads while companion FTS is building in the background -> 0 SQLITE_BUSY!
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := reopened.Search(t.Context(), ParseSeriesName("乱马1/2"), false, 5); err != nil {
					errCh <- err
					return
				}
				if _, _, err := reopened.SubjectByID(t.Context(), 1001); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent read error during companion FTS build: %v", e)
	}

	if err := reopened.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reopened.FTSReady() {
		t.Fatal("expected companion FTS ready after background build")
	}

	// Verify 1: Legacy glued alias resurrected in Tier 2A exact search!
	hits, err := reopened.SearchDetailed(t.Context(), ParseSeriesName("遗留粘连台译乙"), false, 5)
	if err != nil || len(hits) == 0 || hits[0].Candidate.ID != 1002 || hits[0].RecallTier != RecallTierExact {
		t.Fatalf("Tier 2A resurrected alias failed: hits=%+v err=%v", hits, err)
	}
	if hits[0].Candidate.Confidence < AutoMatchMinConfidence {
		t.Fatalf("resurrected alias confidence = %.3f, want >= %.2f", hits[0].Candidate.Confidence, AutoMatchMinConfidence)
	}

	// Verify 2: Tier 2C FTS5 character fuzzy recall (1-2 char variant mismatch)
	ftsHits, err := reopened.SearchDetailed(t.Context(), ParseSeriesName("异界大冒险记"), false, 5)
	if err != nil || len(ftsHits) == 0 {
		t.Fatalf("Tier 2C FTS5 recall failed: hits=%+v err=%v", ftsHits, err)
	}
	found1002 := false
	for _, h := range ftsHits {
		if h.Candidate.ID == 1002 && h.RecallTier == RecallTierFTS {
			found1002 = true
			break
		}
	}
	if !found1002 {
		t.Fatalf("expected subject 1002 via Tier 2C FTS, got %+v", ftsHits)
	}

	// Verify 3: Tier 2D Author-anchored recall (completely different HK/TW title, same author!)
	authHits, err := reopened.SearchDetailed(t.Context(), ParseSeriesName("[铃木花子] 银河游记"), false, 10)
	if err != nil || len(authHits) == 0 {
		t.Fatalf("Tier 2D author recall failed: hits=%+v err=%v", authHits, err)
	}
	found1003 := false
	for _, h := range authHits {
		if h.Candidate.ID == 1003 && h.RecallTier == RecallTierAuthor {
			found1003 = true
			if h.Candidate.Confidence >= AutoMatchMinConfidence {
				t.Fatalf("Tier 2D fallback should stay < %.2f for legacy callers, got %.3f", AutoMatchMinConfidence, h.Candidate.Confidence)
			}
			break
		}
	}
	if !found1003 {
		t.Fatalf("expected subject 1003 via Tier 2D author fallback, got %+v", authHits)
	}

	// Verify 4: CountLinkedTankobonsBatch excludes extra/guidebook (3 normal out of 4 linked)
	counts, err := reopened.CountLinkedTankobonsBatch(t.Context(), []int64{1001, 1003})
	if err != nil {
		t.Fatal(err)
	}
	if counts[1003] != 3 {
		t.Fatalf("CountLinkedTankobonsBatch[1003] = %d, want 3 (excluding 公式书)", counts[1003])
	}

	// Verify 5: Reopen reuses existing companion FTS immediately without rebuilding
	reopened2, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened2.Close()
	if !reopened2.FTSReady() {
		t.Fatal("expected immediate FTS mount on second open when dump_digest matches")
	}

	// Verify 6: Re-importing with new digest triggers companion refresh with new subject
	zipPath2 := filepath.Join(dir, "bgm2.zip")
	writeFTSFixtureZip(t, zipPath2, 1099)
	if err := reopened2.ImportFromZipFileWithDigest(t.Context(), zipPath2, "bgm2.zip", "2026-01-08T00:00:00Z", "sha256:bbb222"); err != nil {
		t.Fatal(err)
	}
	if err := reopened2.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	newAuthHits, err := reopened2.SearchDetailed(t.Context(), ParseSeriesName("[测试作者] 完全不同标题"), false, 5)
	if err != nil || len(newAuthHits) == 0 || newAuthHits[0].Candidate.ID != 1099 {
		t.Fatalf("companion FTS did not refresh after new dump digest: hits=%+v err=%v", newAuthHits, err)
	}
}

func TestArchiveCompanionFTSCloseDuringBuildClean(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeFTSFixtureZip(t, zipPath, 0)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFile(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	// Remove companion FTS so reopening triggers an async background build,
	// then close immediately to verify clean cancellation with zero goroutine leak.
	_ = os.Remove(filepath.Join(dir, ftsCompanionFilename))
	idx2, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- idx2.Close()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Close deadlocked waiting for background FTS build")
	}
}

func TestArchiveSearchFourTierRecallAndGluedAliasResurrection(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeFTSFixtureZip(t, zipPath, 0)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.ImportFromZipFile(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Tier 2A glued alias resurrection (split out of aliases_json into bgm_extra_terms)
	gluedHits, err := idx.SearchDetailed(t.Context(), ParseSeriesName("七笑拳"), false, 10)
	if err != nil || len(gluedHits) == 0 || gluedHits[0].Candidate.ID != 1001 || gluedHits[0].RecallTier != RecallTierExact {
		t.Fatalf("glued alias resurrection failed: hits=%+v err=%v", gluedHits, err)
	}
	// Tier 2C FTS5 fuzzy 1-char variant recall
	ftsHits, err := idx.SearchDetailed(t.Context(), ParseSeriesName("异界大冒险记"), false, 10)
	if err != nil || len(ftsHits) == 0 || ftsHits[0].Candidate.ID != 1002 || ftsHits[0].RecallTier != RecallTierFTS {
		t.Fatalf("Tier 2C FTS5 recall failed: hits=%+v err=%v", ftsHits, err)
	}
	// Tier 2D author-anchored fallback
	authHits, err := idx.SearchDetailed(t.Context(), ParseSeriesName("[完全不同的译名][铃木花子]"), false, 10)
	if err != nil || len(authHits) == 0 || authHits[0].Candidate.ID != 1003 || authHits[0].RecallTier != RecallTierAuthor {
		t.Fatalf("Tier 2D author-anchored recall failed: hits=%+v err=%v", authHits, err)
	}
}

func TestCountLinkedTankobonsBatchExcludesExtras(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeFTSFixtureZip(t, zipPath, 0)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.ImportFromZipFile(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	counts, err := idx.CountLinkedTankobonsBatch(t.Context(), []int64{1003, 1002, 999999})
	if err != nil {
		t.Fatalf("CountLinkedTankobonsBatch error: %v", err)
	}
	if counts[1003] != 3 {
		t.Fatalf("CountLinkedTankobonsBatch[1003] = %d, want 3 (extra/fanbook tankobon excluded)", counts[1003])
	}
	if counts[999999] != 0 {
		t.Fatalf("CountLinkedTankobonsBatch[999999] = %d, want 0", counts[999999])
	}
}

func TestArchiveCompanionFTSWeakSplitAliasGuard(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "bgm.zip")
	writeCustomBangumiZip(t, zipPath, []map[string]any{
		{
			"id": 9201, "type": 1, "platform": 1001, "series": true,
			"name": "Galaxy Racer: Horizon", "name_cn": "",
			"infobox": "{{Infobox\n|作者= Studio Beta\n}}",
			"score":   7.2, "rank": 0,
		},
	}, nil)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFileWithDigest(t.Context(), zipPath, "bgm.zip", "2026-01-01T00:00:00Z", "sha256:weak1"); err != nil {
		t.Fatal(err)
	}
	if err := idx.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}

	// Inject a legacy glued alias whose split produces an ultra-short (<=2 rune) generic
	// fragment ("疾风！") sharing zero rune overlap with primary title "Galaxy Racer: Horizon".
	_ = os.Remove(filepath.Join(dir, ftsCompanionFilename))
	rwDB, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(dir, "bangumi-archive.db"), "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = rwDB.Exec(`UPDATE bgm_subjects SET aliases_json=? WHERE id=9201`,
		`[{"label":"日版","title":"Galaxy Racer 目指せ、疾风！"}]`)
	if closeErr := rwDB.Close(); err != nil || closeErr != nil {
		t.Fatalf("inject glued weak alias: %v / %v", err, closeErr)
	}

	reopened, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.WaitFTSReady(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Verify bgm_extra_terms flagged the <=2-rune zero-overlap split fragment with is_weak=1.
	ftsRO, err := sql.Open("sqlite", database.SQLiteFileURI(filepath.Join(dir, ftsCompanionFilename), "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer ftsRO.Close()
	var isWeak int
	if err := ftsRO.QueryRow(`SELECT is_weak FROM bgm_extra_terms WHERE term_key='疾风' AND subject_id=9201`).Scan(&isWeak); err != nil {
		t.Fatalf("query bgm_extra_terms weak flag: %v", err)
	}
	if isWeak != 1 {
		t.Fatalf("bgm_extra_terms is_weak for '疾风' = %d, want 1", isWeak)
	}

	// Without author corroboration, SearchDetailed must cap confidence <= 0.58 (< 0.72).
	noAuthHits, err := reopened.SearchDetailed(t.Context(), ParseSeriesName("疾风!!"), false, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(noAuthHits) > 0 && noAuthHits[0].Candidate.Confidence >= AutoMatchMinConfidence {
		t.Fatalf("weak split alias without author must stay < %.2f, got %.3f", AutoMatchMinConfidence, noAuthHits[0].Candidate.Confidence)
	}
	outNoAuth := EvaluateOfflineMatch("疾风!!", ParseSeriesName("疾风!!"), noAuthHits, false, SeriesVolumeProbe{}, nil, nil)
	if outNoAuth.Decision != MatchDecisionUnmatched {
		t.Fatalf("weak split alias without author must not auto-match, got %+v", outNoAuth)
	}

	// With matching author corroboration ("Studio Beta"), it is allowed to bind.
	withAuthQuery := ParseSeriesName("[疾风!!][Studio Beta]")
	withAuthHits, err := reopened.SearchDetailed(t.Context(), withAuthQuery, false, 5)
	if err != nil {
		t.Fatal(err)
	}
	outWithAuth := EvaluateOfflineMatch("[疾风!!][Studio Beta]", withAuthQuery, withAuthHits, false, SeriesVolumeProbe{}, nil, nil)
	if outWithAuth.Decision != MatchDecisionMatched || outWithAuth.Metadata.SubjectID != 9201 {
		t.Fatalf("weak split alias WITH matching author should match 9201, got %+v", outWithAuth)
	}
}

func TestBuildFTSCompanionSyncConcurrentReadersAndHandleSwap(t *testing.T) {
	ctx := t.Context()

	t.Run("mounted_fts_concurrent_readers_no_race_and_old_handle_closed", func(t *testing.T) {
		dir := t.TempDir()
		zipPath := filepath.Join(dir, "bgm.zip")
		writeFTSFixtureZip(t, zipPath, 0)

		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()
		if err := idx.ImportFromZipFileWithDigest(ctx, zipPath, "bgm.zip", "2026-01-01T00:00:00Z", "sha256:syncfts1"); err != nil {
			t.Fatal(err)
		}
		if err := idx.WaitFTSReady(ctx); err != nil {
			t.Fatal(err)
		}
		if !idx.FTSReady() {
			t.Fatal("expected initial companion FTS ready")
		}

		var (
			stopReaders atomic.Bool
			wg          sync.WaitGroup
			errCh       = make(chan error, 16)
		)
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !stopReaders.Load() {
					if hits, err := idx.SearchDetailed(ctx, ParseSeriesName("乱马1/2"), false, 5); err != nil {
						errCh <- err
						return
					} else if len(hits) == 0 {
						errCh <- errors.New("concurrent SearchDetailed(乱马1/2) returned 0 hits")
						return
					}
					if _, err := idx.SearchDetailed(ctx, ParseSeriesName("异界大冒险记"), false, 5); err != nil {
						errCh <- err
						return
					}
					if _, err := idx.SearchDetailed(ctx, ParseSeriesName("[铃木花子] 银河游记"), false, 5); err != nil {
						errCh <- err
						return
					}
				}
			}()
		}

		for iter := 0; iter < 3; iter++ {
			idx.mu.RLock()
			prevFTS := idx.ftsDB
			idx.mu.RUnlock()
			if prevFTS == nil {
				t.Fatalf("iteration %d: expected mounted ftsDB before BuildFTSCompanionSync", iter)
			}
			if err := idx.BuildFTSCompanionSync(ctx); err != nil {
				t.Fatalf("iteration %d: BuildFTSCompanionSync failed: %v", iter, err)
			}
			if !idx.FTSReady() {
				t.Fatalf("iteration %d: expected FTSReady() == true after BuildFTSCompanionSync", iter)
			}
			idx.mu.RLock()
			nextFTS := idx.ftsDB
			idx.mu.RUnlock()
			if nextFTS == nil || nextFTS == prevFTS {
				t.Fatalf("iteration %d: expected fresh ftsDB handle after swap (prev=%p next=%p)", iter, prevFTS, nextFTS)
			}
			if pingErr := prevFTS.PingContext(ctx); pingErr == nil {
				t.Fatalf("iteration %d: previous ftsDB handle was not closed after BuildFTSCompanionSync", iter)
			}
		}

		stopReaders.Store(true)
		wg.Wait()
		close(errCh)
		for e := range errCh {
			if e != nil {
				t.Fatalf("concurrent SearchDetailed error during BuildFTSCompanionSync: %v", e)
			}
		}

		// Verify all companion FTS tiers remain fully operational after swap.
		gluedHits, err := idx.SearchDetailed(ctx, ParseSeriesName("七笑拳"), false, 5)
		if err != nil || len(gluedHits) == 0 || gluedHits[0].Candidate.ID != 1001 || gluedHits[0].RecallTier != RecallTierExact {
			t.Fatalf("post-sync Tier 2A glued alias failed: hits=%+v err=%v", gluedHits, err)
		}
		ftsHits, err := idx.SearchDetailed(ctx, ParseSeriesName("异界大冒险记"), false, 5)
		if err != nil || len(ftsHits) == 0 || ftsHits[0].Candidate.ID != 1002 || ftsHits[0].RecallTier != RecallTierFTS {
			t.Fatalf("post-sync Tier 2C FTS failed: hits=%+v err=%v", ftsHits, err)
		}
		authHits, err := idx.SearchDetailed(ctx, ParseSeriesName("[完全不同的译名][铃木花子]"), false, 5)
		if err != nil || len(authHits) == 0 || authHits[0].Candidate.ID != 1003 || authHits[0].RecallTier != RecallTierAuthor {
			t.Fatalf("post-sync Tier 2D author failed: hits=%+v err=%v", authHits, err)
		}
	})

	t.Run("waits_for_v5_async_upgrade_before_sync_rebuild", func(t *testing.T) {
		dir := t.TempDir()
		seedV5ArchiveWithRelationsFixture(t, filepath.Join(dir, "bangumi-archive.db"), 80)

		idx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer idx.Close()

		if err := idx.BuildFTSCompanionSync(ctx); err != nil {
			t.Fatalf("BuildFTSCompanionSync during v5 async upgrade: %v", err)
		}
		if !idx.FTSReady() {
			t.Fatal("expected FTSReady() == true after BuildFTSCompanionSync")
		}
		idx.mu.RLock()
		sig := idx.ftsSig
		idx.mu.RUnlock()
		if !strings.Contains(sig, "|t6|") {
			t.Fatalf("companion FTS signature = %q, want substring |t6|", sig)
		}
	})
}
