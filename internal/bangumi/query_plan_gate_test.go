package bangumi

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func bangumiPlanGateConfig(dir string) testsqlplan.Config {
	return testsqlplan.Config{
		LargeTables: []string{
			"bgm_subjects",
			"bgm_subject_relations",
			"bgm_terms",
			"bgm_author_works",
			"bgm_extra_terms",
		},
		FTSTables: []string{
			"bgm_fts",
			"bgm_phonetic_fts",
		},
		AllowFullScanPredicates: []testsqlplan.AllowFullScanPredicate{
			{
				Table:       "bgm_terms",
				SQLContains: "subject_id IN (SELECT id FROM _repair_ids)",
				Reason:      "v5->v6 incremental Unicode repair single-pass temp-table batch delete (§2.8)",
			},
		},
		DSNContains: dir,
	}
}

func assertNoSQLiteStat1(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var cnt int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE name='sqlite_stat1'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("expected no sqlite_stat1 (no ANALYZE), got %d", cnt)
	}
}

func assertBangumiArchiveUpgradedToV6(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var ver string
	if err := db.QueryRowContext(t.Context(), `SELECT value FROM meta WHERE key='terms_schema_version'`).Scan(&ver); err != nil || ver != "6" {
		t.Fatalf("terms_schema_version = %q (err=%v), want %q", ver, err, "6")
	}
	var revIdx int
	if err := db.QueryRowContext(t.Context(), `
SELECT count(*) FROM sqlite_master
WHERE type='index' AND name='idx_bgm_subject_relations_rel'`).Scan(&revIdx); err != nil || revIdx != 1 {
		t.Fatalf("idx_bgm_subject_relations_rel count = %d (err=%v), want 1", revIdx, err)
	}
}

// seedLegacyV2BangumiArchive creates a terms_schema_version="2" database missing
// isbn, is_nsfw, and the bgm_subject_relations table (without ANALYZE).
func seedLegacyV2BangumiArchive(t *testing.T, dbPath string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES
  ('terms_schema_version','2'),
  ('import_format_version','4'),
  ('dump_name','v2-legacy-plan-gate.zip'),
  ('dump_digest','sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'),
  ('imported_at','2025-06-01T00:00:00Z');
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
`); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 12; i++ {
		id := int64(2000 + i)
		name := fmt.Sprintf("星海航路物語 %d", i)
		nameCN := fmt.Sprintf("星海航路物语 %d", i)
		authors := fmt.Sprintf(`[{"name":"星野作者%d","role":"writer"}]`, i)
		aliases := fmt.Sprintf(`[{"label":"别名","title":"星海航路外传%d / 苍穹航路%d"}]`, i, i)
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, name, name_cn, summary, publisher, status,
  release_date, total_volumes, rank, genres_json, tags_json, authors_json, aliases_json
) VALUES(?, 1001, 1, ?, ?, '', '集英社', 'ONGOING', '2024-01-01', 10, ?, '["冒险"]', '["漫画"]', ?, ?)`,
			id, name, nameCN, i, authors, aliases); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			NormalizeMatchKey(nameCN), id); err != nil {
			t.Fatal(err)
		}
	}
}

// seedLegacyV4BangumiArchive creates a terms_schema_version="4" database that has
// bgm_subject_relations without idx_bgm_subject_relations_rel (without ANALYZE).
func seedLegacyV4BangumiArchive(t *testing.T, dbPath string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES
  ('terms_schema_version','4'),
  ('import_format_version','6'),
  ('dump_name','v4-legacy-plan-gate.zip'),
  ('dump_digest','sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'),
  ('imported_at','2025-10-01T00:00:00Z'),
  ('subject_count','20'),
  ('tankobon_relation_count','10');
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
`); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 10; i++ {
		parentID := int64(4000 + i)
		childID := int64(4500 + i)
		nameCN := fmt.Sprintf("晨曦幻想曲 %d", i)
		authors := fmt.Sprintf(`[{"name":"晨曦老师%d","role":"writer"}]`, i)
		aliases := fmt.Sprintf(`[{"label":"别名","title":"黎明诗篇%d / 曙光纪事%d"}]`, i, i)
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, total_volumes, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 1, 0, ?, ?, '', '讲谈社', 'ONGOING', '2024-02-01', 6, ?, '["奇幻"]', '["连载"]', ?, ?, '')`,
			parentID, fmt.Sprintf("晨曦幻想曲%d", i), nameCN, i, authors, aliases); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 0, 0, ?, ?, '', '讲谈社', 'ENDED', '2024-03-01', 0, '[]', '[]', ?, '[]', ?)`,
			childID, fmt.Sprintf("晨曦幻想曲%d (1)", i), fmt.Sprintf("晨曦幻想曲 %d (1)", i), authors, fmt.Sprintf("978400004%04d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id, relation_type, related_subject_id, sort_order)
VALUES(?, 1003, ?, 1)`, parentID, childID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			NormalizeMatchKey(nameCN), parentID); err != nil {
			t.Fatal(err)
		}
	}
}

// seedLegacyV5RichRelationsBangumiArchive creates a terms_schema_version="5" database
// containing 24+ bidirectional tankobon & NSFW relations, Unicode repair targets
// (NFD voiced kana, halfwidth katakana, Kangxi radical), and NO idx_bgm_subject_relations_rel.
func seedLegacyV5RichRelationsBangumiArchive(t *testing.T, dbPath string) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO meta(key,value) VALUES
  ('terms_schema_version','5'),
  ('import_format_version','6'),
  ('dump_name','v5-rich-relations-plan-gate.zip'),
  ('dump_digest','sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc'),
  ('imported_at','2026-01-15T00:00:00Z'),
  ('subject_count','39'),
  ('tankobon_relation_count','24');
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
`); err != nil {
		t.Fatal(err)
	}

	// 12 parent series x 2 child tankobons = 24 forward (1003) + 24 reverse (1002) = 48 relation rows,
	// with mixed SFW & NSFW subjects and multi-alias/author metadata for online search tests.
	for i := 1; i <= 12; i++ {
		parentID := int64(5000 + i)
		isNSFW := 0
		if i%3 == 0 {
			isNSFW = 1
		}
		name := fmt.Sprintf("蒼穹の旅人 %02d", i)
		nameCN := fmt.Sprintf("苍穹的旅人 %02d", i)
		authors := fmt.Sprintf(`[{"name":"旅人作者%02d","role":"writer"}]`, i)
		aliases := fmt.Sprintf(`[{"label":"别名","title":"天际巡游者%02d / 碧空旅记%02d"}]`, i, i)
		if i == 1 {
			name = "銀翼のクロニクル"
			nameCN = "银翼编年史"
			authors = `[{"name":"白羽千秋","role":"writer"}]`
			aliases = `[{"label":"别名","title":"白银之翼 / 银色天空战记"}]`
		}
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, total_volumes, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 1, ?, ?, ?, '', '角川', 'ONGOING', '2025-01-01', 12, ?, '["奇幻"]', '["漫画"]', ?, ?, '')`,
			parentID, isNSFW, name, nameCN, i, authors, aliases); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			NormalizeMatchKey(nameCN), parentID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			NormalizeMatchKey(name), parentID); err != nil {
			t.Fatal(err)
		}

		for vol := 1; vol <= 2; vol++ {
			childID := int64(6000 + i*10 + vol)
			cName := fmt.Sprintf("%s (%d)", name, vol)
			cNameCN := fmt.Sprintf("%s (%d)", nameCN, vol)
			if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 0, ?, ?, ?, '', '角川', 'ENDED', '2025-02-01', 0, '[]', '[]', ?, '[]', ?)`,
				childID, isNSFW, cName, cNameCN, authors, fmt.Sprintf("978400005%04d", i*10+vol)); err != nil {
				t.Fatal(err)
			}
			// Forward tankobon relation (1003: series -> tankobon) and reverse series relation (1002: tankobon -> series).
			if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id, relation_type, related_subject_id, sort_order)
VALUES(?, 1003, ?, ?), (?, 1002, ?, 1)`,
				parentID, childID, vol, childID, parentID); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Add 3 dirty Unicode subjects (NFD voiced kana, halfwidth katakana, Kangxi radical)
	// so v5 -> v6 incremental _repair_ids path actively executes DELETE + re-insert.
	dirtyRows := []struct {
		id      int64
		name    string
		nameCN  string
		aliases string
		stale   string
	}{
		{5901, "ホ\u3099シノカ\u3099クエン", "星野学园", "[]", "stale_nfd_v5"},
		{5902, "ｱｵｿﾞﾗ学園", "苍穹学园", "[]", "stale_hw_v5"},
		{5903, "星辰物语", "星辰物语", `[{"label":"别名","title":"⼀番星物语"}]`, "stale_kangxi_v5"},
	}
	for _, r := range dirtyRows {
		if _, err := db.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 1, 0, ?, ?, '', '白泉社', 'ONGOING', '2025-03-01', 0, '[]', '[]', '[{"name":"青空作者","role":"writer"}]', ?, '')`,
			r.id, r.name, r.nameCN, r.aliases); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			r.stale, r.id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBangumiLegacyUpgradeAndFTSBuildQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	cases := []struct {
		name string
		seed func(t *testing.T, dbPath string)
	}{
		{name: "v2_missing_isbn_nsfw_and_relations_table", seed: seedLegacyV2BangumiArchive},
		{name: "v4_relations_without_reverse_index", seed: seedLegacyV4BangumiArchive},
		{name: "v5_bidirectional_relations_and_nsfw_without_reverse_index", seed: seedLegacyV5RichRelationsBangumiArchive},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "bangumi-archive.db")
			tc.seed(t, dbPath)
			assertNoSQLiteStat1(t, dbPath)

			tr := testsqlplan.NewSession(t, bangumiPlanGateConfig(dir))

			idx, err := NewArchiveIndex(dir, nil)
			if err != nil {
				t.Fatalf("NewArchiveIndex: %v", err)
			}
			defer idx.Close()

			waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
				t.Fatalf("WaitForBackgroundTasks: %v", err)
			}
			if !idx.FTSReady() {
				t.Fatal("expected companion FTS index mounted after WaitForBackgroundTasks")
			}

			tr.AssertNoViolations(t)
			assertBangumiArchiveUpgradedToV6(t, dbPath)

			captured := tr.Count()
			t.Logf("[%s] upgrade + companion FTS captured %d explainable SQL statements, violations=0", tc.name, captured)
			if captured < 10 {
				t.Fatalf("[%s] captured only %d SQL statements, want >= 10 (background upgrade/FTS connections may not be intercepted)", tc.name, captured)
			}
		})
	}
}

func TestBangumiOnlineSearchAndCompanionFTSQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bangumi-archive.db")
	seedLegacyV5RichRelationsBangumiArchive(t, dbPath)
	assertNoSQLiteStat1(t, dbPath)

	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatalf("NewArchiveIndex: %v", err)
	}
	defer idx.Close()

	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := idx.WaitForBackgroundTasks(waitCtx); err != nil {
		t.Fatalf("WaitForBackgroundTasks: %v", err)
	}
	if !idx.FTSReady() {
		t.Fatal("expected companion FTS index ready")
	}

	// Start fresh session strictly for online query paths.
	tr := testsqlplan.NewSession(t, bangumiPlanGateConfig(dir))

	// 1. Exact title lookup via bgm_terms.
	exactHits, err := idx.SearchDetailed(ctx, ParseSeriesName("银翼编年史"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed exact: %v", err)
	}
	if len(exactHits) == 0 || exactHits[0].Candidate.ID != 5001 {
		t.Fatalf("exact SearchDetailed = %+v, want subject 5001", exactHits)
	}

	// 2. Resurrected split alias lookup via companion bgm_extra_terms.
	aliasHits, err := idx.SearchDetailed(ctx, ParseSeriesName("银色天空战记"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed alias: %v", err)
	}
	if len(aliasHits) == 0 || aliasHits[0].Candidate.ID != 5001 {
		t.Fatalf("alias SearchDetailed = %+v, want subject 5001", aliasHits)
	}

	// 3. Tier 2C FTS5 fuzzy recall (1-char variant hitting bgm_fts).
	ftsFuzzyHits, err := idx.SearchDetailed(ctx, ParseSeriesName("银翼编年记"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed FTS5 fuzzy: %v", err)
	}
	if len(ftsFuzzyHits) == 0 || ftsFuzzyHits[0].Candidate.ID != 5001 {
		t.Fatalf("FTS5 fuzzy SearchDetailed = %+v, want subject 5001", ftsFuzzyHits)
	}

	// 4. Tier 2D author-anchored fallback lookup via bgm_author_works.
	authorHits, err := idx.SearchDetailed(ctx, ParseSeriesName("[白羽千秋] 星辰彼岸"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed author fallback: %v", err)
	}
	if len(authorHits) == 0 || authorHits[0].Candidate.ID != 5001 {
		t.Fatalf("author fallback SearchDetailed = %+v, want subject 5001", authorHits)
	}

	// 5. Direct companion FTS5 BM25 recall (queryCompanionFTS).
	idx.ftsReadMu.RLock()
	ftsDB := idx.ftsDB
	ftsIDs := queryCompanionFTS(ctx, ftsDB, ParseSeriesName("银翼编年史"), 10)
	idx.ftsReadMu.RUnlock()
	if len(ftsIDs) == 0 {
		t.Fatal("queryCompanionFTS returned 0 hits, want >= 1")
	}

	// 6. Linked tankobons relation lookup.
	counts, err := idx.CountLinkedTankobonsBatch(ctx, []int64{5001, 5002, 5003})
	if err != nil {
		t.Fatalf("CountLinkedTankobonsBatch: %v", err)
	}
	if counts[5001] != 2 {
		t.Fatalf("CountLinkedTankobonsBatch[5001] = %d, want 2", counts[5001])
	}

	tr.AssertNoViolations(t)
	captured := tr.Count()
	t.Logf("online Bangumi search + companion FTS + relations captured %d explainable SQL statements, violations=0", captured)
	if captured == 0 {
		t.Fatal("expected > 0 captured online Bangumi SQL statements")
	}
}
