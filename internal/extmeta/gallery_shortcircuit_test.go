package extmeta

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestGalleryV1ExactMatchShortCircuitsFTS5(t *testing.T) {
	ctx := t.Context()
	store, m, root := newTestManager(t, ManagerOptions{})
	upstream := filepath.Join(root, "gallery-shortcircuit.sqlite")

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
INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid) VALUES
  (7001, 'tok1', 'COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]', 'COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]', 'Manga', 'https://img.example/7001.jpg', 4.4, 0,0,0,0),
  (7002, 'tok2', 'COMIC BAVEL 2020-07 [Chinese] [Digital]', 'COMIC BAVEL 2020年7月号 [中国翻訳] [DL版]', 'Manga', 'https://img.example/7002.jpg', 4.9, 0,0,0,0),
  (7003, 'tok3', '[Studio (Artist One)] Midnight Express [Chinese] [Digital]', '[Studio (Artist One)] 真夜中急行 [中国翻訳] [DL版]', 'Doujinshi', 'https://img.example/7003.jpg', 4.6, 0,0,0,0),
  (7004, 'tok4', 'Expunged Exact Work [Chinese]', '削除済み完全一致作品 [中国翻訳]', 'Doujinshi', 'https://img.example/7004.jpg', 4.9, 1,0,0,0),
  (7005, 'tok5', 'Expunged Exact Work [Digital]', '削除済み完全一致作品 [DL版]', 'Doujinshi', 'https://img.example/7005.jpg', 4.3, 0,0,0,0);
`)
	// Add 25 additional editions of COMIC BAVEL 2020-07 to exercise phrase FTS5 without redundant AND scan.
	for i := 0; i < 25; i++ {
		if _, err := db.ExecContext(ctx,
			`INSERT INTO gallery(gid,token,title,title_jpn,category,thumb,rating,expunged,removed,replaced,root_gid) VALUES(?,?,?,?,?,'',4.8,0,0,0,0)`,
			int64(7100+i), "tokv",
			fmt.Sprintf("COMIC BAVEL 2020-07 [Digital] [Var%d]", i),
			fmt.Sprintf("COMIC BAVEL 2020年7月号 [DL版] [Var%d]", i),
			"Manga",
		); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	src := addManagerSource(t, m, database.MetadataSource{
		Kind: KindOfflineSQLite, Name: "Shortcircuit Gallery", LocalPath: upstream, SchemaType: SchemaGalleryV1, TagDisplayMode: "raw",
	})
	syncManagerFixture(t, m, src, false, "success")

	seedMetadataLibrary(t, store, "lib", true)
	if _, err := m.SetLibrarySources(ctx, "lib", []string{src.ID}); err != nil {
		t.Fatal(err)
	}

	m.mu.RLock()
	sidecar := m.sidecars[src.ID]
	m.mu.RUnlock()
	if sidecar == nil {
		t.Fatal("expected gallery sidecar to be loaded")
	}

	// 1. Exact title_jpn & exact title auto-matches must execute ZERO FTS5 queries.
	seedMetadataSeries(t, store, "s-exact-jpn", "lib", "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip")
	seedMetadataSeries(t, store, "s-exact-en", "lib", "[Studio (Artist One)] Midnight Express [Chinese] [Digital].cbz")

	sidecar.ftsQueryCount.Store(0)
	run := runChainFixture(t, m, "lib", bangumi.ScrapeModeForce, nil)
	if run.Status != "success" || run.Matched != 2 {
		t.Fatalf("auto scrape exact hits = %+v, want 2 matched", run)
	}
	if got := readMetadata(t, store, "s-exact-jpn").ExtEntryID; got != "7001" {
		t.Fatalf("s-exact-jpn bound %q, want 7001", got)
	}
	if got := readMetadata(t, store, "s-exact-en").ExtEntryID; got != "7003" {
		t.Fatalf("s-exact-en bound %q, want 7003", got)
	}
	if ftsCnt := sidecar.ftsQueryCount.Load(); ftsCnt != 0 {
		t.Fatalf("expected 0 ext_fts queries on exact gallery_v1 auto-matches, got %d", ftsCnt)
	}

	// 2. Expunged exact match must NOT short-circuit; it must fall through to FTS5 and bind active #7005.
	seedMetadataSeries(t, store, "s-expunged", "lib", "Expunged Exact Work [Chinese].zip")
	sidecar.ftsQueryCount.Store(0)
	runExp := runChainFixture(t, m, "lib", bangumi.ScrapeModeIncremental, nil)
	if runExp.Status != "success" || runExp.Matched != 1 {
		t.Fatalf("expunged fallback scrape = %+v, want 1 matched", runExp)
	}
	if got := readMetadata(t, store, "s-expunged").ExtEntryID; got != "7005" {
		t.Fatalf("s-expunged bound %q, want active 7005", got)
	}
	if ftsCnt := sidecar.ftsQueryCount.Load(); ftsCnt == 0 {
		t.Fatalf("expected expunged Tier 1 to fall through to FTS5, got 0 FTS queries")
	}

	// 3. Manual SearchCandidates on exact title must still recall Top 20 variants (not short-circuit to 1).
	res, err := m.SearchCandidates(ctx, "s-exact-jpn", src.ID, "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip")
	if err != nil {
		t.Fatalf("SearchCandidates: %v", err)
	}
	cands := res.Candidates.([]*Entry)
	if len(cands) != 20 || cands[0].EntryID != "7001" {
		t.Fatalf("manual SearchCandidates got len=%d top=%v, want len=20 top=7001", len(cands), cands[0].EntryID)
	}

	// 4. Multi-edition phrase query on auto-match should NOT execute redundant multi-word AND FTS5
	//    once phrase FTS5 already recalls >= 8 non-conflicting hits.
	sidecar.ftsQueryCount.Store(0)
	hits, err := sidecar.searchWithPlanForAutoMatch(ctx, []string{"COMIC BAVEL 2020-07"}, nil, []string{"COMIC BAVEL 2020-07"}, 10, false)
	if err != nil || len(hits) < 20 {
		t.Fatalf("fuzzy auto-match hits len=%d err=%v, want >=20", len(hits), err)
	}
	// Plan has 2 distinct issue variants ("COMIC BAVEL 2020-07" and "COMIC BAVEL 2020年7月号"):
	// each runs only phrase FTS5 (no 2nd-round AND FTS5), so total FTS queries <= 2.
	if ftsCnt := sidecar.ftsQueryCount.Load(); ftsCnt > 2 {
		t.Fatalf("expected phrase-only FTS5 without redundant AND scans (<=2 queries), got %d", ftsCnt)
	}
}
