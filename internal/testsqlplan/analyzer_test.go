package testsqlplan

import (
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func seedMinimalBangumiFixture(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	// Intentionally NO reverse index on bgm_subject_relations.related_subject_id
	// and NO ANALYZE (zero sqlite_stat1 rows).
	if _, err := db.ExecContext(ctx, `
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  is_series INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
INSERT INTO bgm_subjects(id, is_series, name) VALUES (1, 1, 'Parent Series'), (2, 0, 'Vol 1');
INSERT INTO bgm_subject_relations(subject_id, relation_type, related_subject_id) VALUES (1, 1003, 2);
INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES ('parentseries', 1, 1), ('vol1', 2, 1);
`); err != nil {
		t.Fatalf("seed minimal fixture: %v", err)
	}
	// Verify sqlite_stat1 does not exist (no ANALYZE).
	var statCnt int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='sqlite_stat1'`).Scan(&statCnt); err != nil || statCnt != 0 {
		t.Fatalf("expected zero sqlite_stat1 tables, got %d (err=%v)", statCnt, err)
	}
}

func TestAnalyzerR1CorrelatedExistsNegativeAndPositive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := Config{
		LargeTables: []string{"bgm_subjects", "bgm_subject_relations", "bgm_terms"},
	}

	t.Run("negative_v452_correlated_exists_caught_under_50ms", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		started := time.Now()
		rows, err := db.QueryContext(ctx, `
SELECT s.id
FROM bgm_subjects s
WHERE EXISTS (
  SELECT 1 FROM bgm_subject_relations r
  WHERE r.related_subject_id = s.id
)`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		elapsed := time.Since(started)
		t.Logf("negative R1 correlated EXISTS elapsed=%s captured=%d ids=%v", elapsed, tr.Count(), ids)

		if elapsed >= 50*time.Millisecond {
			t.Fatalf("negative R1 check took %s, want < 50ms", elapsed)
		}
		if tr.Count() != 1 {
			t.Fatalf("captured = %d, want 1", tr.Count())
		}
		violations := tr.Violations()
		if len(violations) == 0 {
			t.Fatalf("expected R1 violation on correlated EXISTS without reverse index, got 0; plan:\n%s", tr.Records()[0].PlanTree)
		}
		// SQLite <= 3.51 executes unindexed EXISTS as a CORRELATED SCALAR SUBQUERY (R1);
		// SQLite >= 3.53 flattens EXISTS into an inner semi-join with a transient
		// USING AUTOMATIC PARTIAL COVERING INDEX (R2). Both must be caught in < 50ms.
		found := false
		for _, v := range violations {
			t.Logf("caught violation: %s", v.String())
			if (v.Rule == "R1" || v.Rule == "R2") && v.Table == "bgm_subject_relations" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected R1/R2 violation on bgm_subject_relations, got: %+v", violations)
		}
	})

	t.Run("negative_correlated_scalar_subquery_strict_r1", func(t *testing.T) {
		// Non-flattenable correlated scalar aggregate subquery must strictly trigger R1
		// even on SQLite >= 3.53 where simple EXISTS is flattened into a semi-join.
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		rows, err := db.QueryContext(ctx, `
SELECT s.id
FROM bgm_subjects s
WHERE (
  SELECT count(*) FROM bgm_subject_relations r
  WHERE r.related_subject_id = s.id
) > 0`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		violations := tr.Violations()
		foundR1 := false
		for _, v := range violations {
			if v.Rule == "R1" && v.Table == "bgm_subject_relations" {
				foundR1 = true
			}
		}
		if !foundR1 {
			t.Fatalf("expected strict R1 violation on correlated scalar subquery, got %+v (plan:\n%s)", violations, tr.Records()[0].PlanTree)
		}
	})

	t.Run("negative_v452_four_col_covering_index_full_scan_correlated_exists", func(t *testing.T) {
		// Mirror the production 4-column bgm_subject_relations schema (with sort_order)
		// where SQLite chooses SCAN r USING COVERING INDEX sqlite_autoindex_bgm_subject_relations_1
		// (still an O(N*M) full index scan inside CORRELATED SCALAR SUBQUERY).
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		if _, err := db.ExecContext(ctx, `
CREATE TABLE bgm_subjects (id INTEGER PRIMARY KEY, is_series INTEGER NOT NULL DEFAULT 0);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
INSERT INTO bgm_subjects VALUES (1, 1), (2, 0);
INSERT INTO bgm_subject_relations VALUES (1, 1003, 2, 1);`); err != nil {
			t.Fatal(err)
		}
		tr.Reset()

		rows, err := db.QueryContext(ctx, `
SELECT s.id
FROM bgm_subjects s
WHERE EXISTS (
  SELECT 1 FROM bgm_subject_relations r
  WHERE r.relation_type = 1003 AND r.related_subject_id = s.id
)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		violations := tr.Violations()
		found := false
		for _, v := range violations {
			if (v.Rule == "R1" || v.Rule == "R2") && v.Table == "bgm_subject_relations" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected R1/R2 violation on 4-col covering-index correlated EXISTS, got %+v (plan:\n%s)", violations, tr.Records()[0].PlanTree)
		}
	})

	t.Run("negative_correlated_list_subquery", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		rows, err := db.QueryContext(ctx, `
SELECT s.id
FROM bgm_subjects s
WHERE s.id IN (
  SELECT r.related_subject_id FROM bgm_subject_relations r
  WHERE r.subject_id <> s.id AND r.related_subject_id = s.id
)`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		violations := tr.Violations()
		foundR1 := false
		for _, v := range violations {
			if v.Rule == "R1" && v.Table == "bgm_subject_relations" {
				foundR1 = true
			}
		}
		if !foundR1 {
			t.Fatalf("expected R1 violation on correlated IN subquery, got %+v (plan:\n%s)", violations, tr.Records()[0].PlanTree)
		}
	})

	t.Run("positive_preload_linear_join_and_post_index_correlated", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// Linear O(R) preload join (no reverse index needed): join #1 is r, join #2 is PK seek on p.
		rows, err := db.QueryContext(ctx, `
SELECT r.related_subject_id
FROM bgm_subject_relations r
JOIN bgm_subjects p ON p.id = r.subject_id
WHERE r.relation_type = 1003 AND coalesce(p.is_series, 0) = 1`)
		if err != nil {
			t.Fatalf("preload join failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		tr.AssertNoViolations(t)

		// Adding reverse covering index makes even correlated lookup indexed (zero bare SCAN).
		if _, err := db.ExecContext(ctx, `
CREATE INDEX idx_bgm_subject_relations_rel
  ON bgm_subject_relations(relation_type, related_subject_id, subject_id)`); err != nil {
			t.Fatal(err)
		}
		rows2, err := db.QueryContext(ctx, `
SELECT s.id
FROM bgm_subjects s
WHERE EXISTS (
  SELECT 1 FROM bgm_subject_relations r
  WHERE r.relation_type = 1003 AND r.related_subject_id = s.id
)`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows2.Close()
		for rows2.Next() {
		}
		if err := rows2.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows2.Close()
		tr.AssertNoViolations(t)
		if tr.Count() != 2 {
			t.Fatalf("captured = %d, want 2", tr.Count())
		}
	})
}

func TestAnalyzerR2InnerJoinLoopScanNegativeAndPositive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := Config{
		LargeTables: []string{"bgm_subjects", "bgm_subject_relations", "bgm_terms"},
	}

	t.Run("negative_cross_join_unindexed_inner_loop", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// CROSS JOIN fixes outer=s and inner=r; non-equality range prevents automatic index.
		rows, err := db.QueryContext(ctx, `
SELECT s.id, r.related_subject_id
FROM bgm_subjects s
CROSS JOIN bgm_subject_relations r ON r.related_subject_id >= s.id`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		violations := tr.Violations()
		foundR2 := false
		for _, v := range violations {
			t.Logf("caught R2 violation: %s", v.String())
			if v.Rule == "R2" && v.Table == "bgm_subject_relations" {
				foundR2 = true
			}
		}
		if !foundR2 {
			t.Fatalf("expected R2 violation on inner join bare SCAN, got %+v (plan:\n%s)", violations, tr.Records()[0].PlanTree)
		}
	})

	t.Run("positive_materialized_cte_alias_no_false_positive", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// CTE _page aliased as r does NOT collide with bgm_subject_relations alias r inside CTE.
		rows, err := db.QueryContext(ctx, `
WITH _total AS (SELECT count(*) AS total FROM bgm_subjects),
_page AS MATERIALIZED (
  SELECT r.subject_id AS id FROM bgm_subject_relations r WHERE r.subject_id = 1
)
SELECT _total.total, s.name
FROM _total
LEFT JOIN _page r ON 1=1
JOIN bgm_subjects s ON s.id = r.id`)
		if err != nil {
			t.Fatalf("CTE query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		tr.AssertNoViolations(t)
		if tr.Count() != 1 {
			t.Fatalf("captured = %d, want 1", tr.Count())
		}
	})

	t.Run("negative_left_join_automatic_covering_index_caught_by_r2", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// LEFT JOIN fixes outer=s and inner=r on unindexed related_subject_id, causing
		// SQLite to emit SEARCH r USING AUTOMATIC COVERING INDEX (full-table temp B-tree).
		rows, err := db.QueryContext(ctx, `
SELECT s.id, r.related_subject_id
FROM bgm_subjects s
LEFT JOIN bgm_subject_relations r ON r.related_subject_id = s.id`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		if tr.Count() != 1 {
			t.Fatalf("captured = %d, want 1", tr.Count())
		}
		plan := tr.Records()[0].PlanTree
		if !strings.Contains(strings.ToUpper(plan), "USING AUTOMATIC") {
			t.Fatalf("expected SQLite plan to contain USING AUTOMATIC, got:\n%s", plan)
		}
		violations := tr.Violations()
		foundR2 := false
		for _, v := range violations {
			t.Logf("caught R2 automatic index violation: %s", v.String())
			if v.Rule == "R2" && v.Table == "bgm_subject_relations" {
				foundR2 = true
			}
		}
		if !foundR2 {
			t.Fatalf("expected R2 violation on bgm_subject_relations for USING AUTOMATIC COVERING INDEX, got %+v (plan:\n%s)", violations, plan)
		}
	})

	t.Run("negative_inlined_cte_not_shadowed_by_outer_small_table_alias", func(t *testing.T) {
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		if _, err := db.ExecContext(ctx, `
CREATE TABLE small_items (id INTEGER PRIMARY KEY);
INSERT INTO small_items(id) VALUES (1), (2);`); err != nil {
			t.Fatal(err)
		}
		tr.Reset()

		// Outer small_items uses alias "r", and the non-materialized (inlined) CTE
		// also aliases large table bgm_subject_relations as "r". The outer alias must
		// NOT shadow the inlined CTE's large table binding.
		rows, err := db.QueryContext(ctx, `
WITH rel_view AS (
  SELECT r.related_subject_id FROM bgm_subject_relations r
)
SELECT r.id, rel_view.related_subject_id
FROM small_items r
LEFT JOIN rel_view ON rel_view.related_subject_id = r.id`)
		if err != nil {
			t.Fatalf("query failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()

		plan := tr.Records()[0].PlanTree
		if strings.Contains(strings.ToUpper(plan), "MATERIALIZE REL_VIEW") ||
			strings.Contains(strings.ToUpper(plan), "CO-ROUTINE REL_VIEW") {
			t.Fatalf("expected rel_view to be inlined (not materialized), got plan:\n%s", plan)
		}
		violations := tr.Violations()
		foundR2 := false
		for _, v := range violations {
			t.Logf("caught inlined CTE R2 violation: %s", v.String())
			if v.Rule == "R2" && v.Table == "bgm_subject_relations" {
				foundR2 = true
			}
		}
		if !foundR2 {
			t.Fatalf("expected R2 violation on bgm_subject_relations inside inlined CTE, got %+v (plan:\n%s)", violations, plan)
		}
	})
}

func TestAnalyzerR3FilteredWriteScanNegativeAllowlistAndPositive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("negative_exec_and_prepared_stmt_and_legacy_driver", func(t *testing.T) {
		cfg := Config{
			LargeTables: []string{"bgm_subjects", "bgm_terms"},
		}
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// 1. ExecContext DELETE with WHERE on unindexed bgm_terms.subject_id -> R3.
		if _, err := db.ExecContext(ctx, `DELETE FROM bgm_terms WHERE subject_id = ?`, 2); err != nil {
			t.Fatal(err)
		}
		// 2. PrepareContext + StmtExecContext UPDATE with WHERE on unindexed bgm_subjects.name -> R3.
		stmt, err := db.PrepareContext(ctx, `UPDATE bgm_subjects SET is_series = ? WHERE name = ?`)
		if err != nil {
			t.Fatal(err)
		}
		defer stmt.Close()
		if _, err := stmt.ExecContext(ctx, 1, "Vol 1"); err != nil {
			t.Fatal(err)
		}
		_ = stmt.Close()

		// 3. PrepareContext + StmtQueryContext (non-flattenable correlated scalar subquery -> R1)
		qStmt, err := db.PrepareContext(ctx, `
SELECT s.id FROM bgm_subjects s
WHERE (SELECT count(*) FROM bgm_terms t WHERE t.subject_id = s.id) > 0`)
		if err != nil {
			t.Fatal(err)
		}
		defer qStmt.Close()
		qRows, err := qStmt.QueryContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer qRows.Close()
		for qRows.Next() {
		}
		if err := qRows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = qRows.Close()
		_ = qStmt.Close()

		// 4. Direct driver legacy Prepare + Stmt.Exec & Stmt.Query -> R3 & R1.
		conn, err := WrapConnector(nil, ":memory:", tr).Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.(driver.ExecerContext).ExecContext(ctx,
			`CREATE TABLE bgm_subjects(id INTEGER PRIMARY KEY);
			 CREATE TABLE bgm_terms(term_key TEXT, subject_id INTEGER, PRIMARY KEY(term_key, subject_id));
			 INSERT INTO bgm_subjects VALUES(1);`, nil); err != nil {
			t.Fatal(err)
		}
		legacyStmt, err := conn.Prepare(`DELETE FROM bgm_terms WHERE subject_id = ?`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacyStmt.Exec([]driver.Value{int64(99)}); err != nil { //nolint:staticcheck // SA1019: explicitly tests legacy driver.Stmt.Exec interception
			t.Fatal(err)
		}
		_ = legacyStmt.Close()

		legacyQStmt, err := conn.Prepare(`SELECT s.id FROM bgm_subjects s WHERE (SELECT count(*) FROM bgm_terms t WHERE t.subject_id = s.id) > 0`)
		if err != nil {
			t.Fatal(err)
		}
		lRows, err := legacyQStmt.Query(nil) //nolint:staticcheck // SA1019: explicitly tests legacy driver.Stmt.Query interception
		if err != nil {
			t.Fatal(err)
		}
		_ = lRows.Close()
		_ = legacyQStmt.Close()

		violations := tr.Violations()
		var gotOps []string
		for _, rec := range tr.Records() {
			gotOps = append(gotOps, rec.Op)
		}
		t.Logf("captured ops=%v violations=%d", gotOps, len(violations))
		if len(violations) < 5 {
			t.Fatalf("expected >= 5 violations across ExecContext/StmtExecContext/StmtQueryContext/StmtExec/StmtQuery, got %d: %+v", len(violations), violations)
		}
		r1Count, r3Count := 0, 0
		for _, v := range violations {
			switch v.Rule {
			case "R1":
				r1Count++
			case "R3":
				r3Count++
			default:
				t.Errorf("unexpected violation rule: %s", v.String())
			}
		}
		if r1Count != 2 || r3Count != 3 {
			t.Fatalf("expected 2 R1 and 3 R3 violations, got R1=%d R3=%d", r1Count, r3Count)
		}
	})

	t.Run("positive_allowlist_and_indexed_writes_and_unfiltered_delete", func(t *testing.T) {
		cfg := Config{
			LargeTables: []string{"bgm_subjects", "bgm_terms"},
			AllowFullScanPredicates: []AllowFullScanPredicate{
				{
					Table:       "bgm_terms",
					SQLContains: "subject_id IN (SELECT id FROM _repair_ids)",
					Reason:      "single-pass temp-table batch repair delete",
				},
			},
		}
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		tr.Reset()

		// Indexed DELETE (by term_key PK/index) -> allowed.
		if _, err := db.ExecContext(ctx, `DELETE FROM bgm_terms WHERE term_key = ?`, "vol1"); err != nil {
			t.Fatal(err)
		}
		// Indexed UPDATE (by id INTEGER PRIMARY KEY) -> allowed.
		if _, err := db.ExecContext(ctx, `UPDATE bgm_subjects SET name = ? WHERE id = ?`, "Updated", 2); err != nil {
			t.Fatal(err)
		}
		// Explicitly allowlisted single-pass temp-table DELETE -> allowed.
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE _repair_ids(id INTEGER PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO _repair_ids(id) VALUES(1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bgm_terms WHERE subject_id IN (SELECT id FROM _repair_ids)`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		// Unfiltered DELETE without WHERE (also in a multi-statement batch) -> allowed.
		if _, err := db.ExecContext(ctx, `DROP INDEX IF EXISTS idx_bgm_terms_key; DELETE FROM bgm_terms;`); err != nil {
			t.Fatal(err)
		}

		tr.AssertNoViolations(t)
		if tr.Count() != 4 {
			t.Fatalf("captured = %d, want 4 (indexed DELETE, indexed UPDATE, allowlisted batch DELETE, unfiltered DELETE)", tr.Count())
		}
	})

	t.Run("negative_multistatement_drop_index_then_filtered_delete_caught_by_r3", func(t *testing.T) {
		cfg := Config{
			LargeTables: []string{"bgm_terms"},
		}
		db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
		db.SetMaxOpenConns(1)
		seedMinimalBangumiFixture(t, db)
		if _, err := db.ExecContext(ctx, `CREATE INDEX idx_tmp_bgm_terms_sub ON bgm_terms(subject_id)`); err != nil {
			t.Fatal(err)
		}
		tr.Reset()

		// Multi-statement ExecContext drops the index BEFORE running filtered DELETE.
		// Because DROP sets seenDDL=true, the DELETE is explained post-DROP and caught by R3.
		if _, err := db.ExecContext(ctx, `
DROP INDEX idx_tmp_bgm_terms_sub;
DELETE FROM bgm_terms WHERE subject_id = 2;`); err != nil {
			t.Fatalf("multi-statement DROP+DELETE failed: %v", err)
		}

		violations := tr.Violations()
		foundR3 := false
		for _, v := range violations {
			t.Logf("caught post-DROP R3 violation: %s", v.String())
			if v.Rule == "R3" && v.Table == "bgm_terms" {
				foundR3 = true
			}
		}
		if !foundR3 {
			t.Fatalf("expected R3 violation after DROP INDEX in multi-statement batch, got %+v (records=%+v)", violations, tr.Records())
		}

		// Multi-statement ATTACH + SELECT should explain cleanly after ATTACH without ExplainErr.
		tr.Reset()
		if _, err := db.ExecContext(ctx, `
ATTACH DATABASE ':memory:' AS extra_aux;
CREATE TABLE extra_aux.aux_items(id INTEGER PRIMARY KEY);
SELECT id FROM extra_aux.aux_items WHERE id = 1;`); err != nil {
			t.Fatalf("multi-statement ATTACH+SELECT failed: %v", err)
		}
		tr.AssertNoViolations(t)
		if tr.Count() != 1 {
			t.Fatalf("captured after ATTACH = %d, want 1", tr.Count())
		}
	})
}

func TestAnalyzerFTS5UnindexedScanNegativeAndPositive(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := Config{
		LargeTables: []string{"ext_entries"},
		FTSTables:   []string{"ext_fts"},
	}
	db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `
CREATE TABLE ext_entries (entry_id TEXT PRIMARY KEY, raw_title TEXT NOT NULL);
CREATE VIRTUAL TABLE ext_fts USING fts5(entry_id UNINDEXED, text, tokenize='unicode61');
INSERT INTO ext_entries(entry_id, raw_title) VALUES ('100', 'Starlight Journey');
INSERT INTO ext_fts(rowid, entry_id, text) VALUES (1, '100', 'starlight journey');
`); err != nil {
		t.Fatal(err)
	}
	tr.Reset()

	// Positive queries: MATCH, rowid point lookup, rowid range, unfiltered MIN/MAX(rowid).
	for _, tc := range []struct {
		sql  string
		args []any
	}{
		{`SELECT entry_id FROM ext_fts WHERE ext_fts MATCH ?`, []any{`"starlight"`}},
		{`SELECT entry_id FROM ext_fts WHERE rowid = ?`, []any{1}},
		{`SELECT rowid, entry_id FROM ext_fts WHERE rowid >= ? AND rowid <= ? ORDER BY rowid ASC LIMIT 1`, []any{1, 10}},
		{`SELECT COALESCE(MIN(rowid), 0), COALESCE(MAX(rowid), 0) FROM ext_fts`, nil},
	} {
		func() {
			rows, err := db.QueryContext(ctx, tc.sql, tc.args...)
			if err != nil {
				t.Fatalf("positive query %q: %v", tc.sql, err)
			}
			defer rows.Close()
			for rows.Next() {
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
		}()
	}
	tr.AssertNoViolations(t)
	if tr.Count() != 4 {
		t.Fatalf("positive FTS captured = %d, want 4", tr.Count())
	}

	// Negative query: filtering on UNINDEXED column entry_id triggers VIRTUAL TABLE INDEX 0: full scan.
	tr.Reset()
	rows, err := db.QueryContext(ctx, `SELECT text FROM ext_fts WHERE entry_id = ?`, "100")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	violations := tr.Violations()
	if len(violations) == 0 || violations[0].Rule != "FTS_UNINDEXED" {
		t.Fatalf("expected FTS_UNINDEXED violation for ext_fts.entry_id = ?, got %+v (plan:\n%s)", violations, tr.Records()[0].PlanTree)
	}
	t.Logf("caught FTS_UNINDEXED violation: %s", violations[0].String())

	// Negative nested queries: WHERE inside a CTE or depth>0 subquery must also trigger FTS_UNINDEXED.
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{
			name: "cte_where_unindexed",
			sql:  `WITH hit AS (SELECT text FROM ext_fts WHERE entry_id = ?) SELECT text FROM hit`,
		},
		{
			name: "subquery_where_unindexed",
			sql:  `SELECT text FROM (SELECT text FROM ext_fts WHERE entry_id = ?)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr.Reset()
			r, err := db.QueryContext(ctx, tc.sql, "100")
			if err != nil {
				t.Fatalf("%s query failed: %v", tc.name, err)
			}
			defer r.Close()
			for r.Next() {
			}
			if err := r.Err(); err != nil {
				t.Fatal(err)
			}
			_ = r.Close()
			vs := tr.Violations()
			found := false
			for _, v := range vs {
				t.Logf("[%s] caught violation: %s", tc.name, v.String())
				if v.Rule == "FTS_UNINDEXED" && v.Table == "ext_fts" {
					found = true
				}
			}
			if !found {
				t.Fatalf("[%s] expected FTS_UNINDEXED violation on ext_fts, got %+v (plan:\n%s)", tc.name, vs, tr.Records()[0].PlanTree)
			}
		})
	}
}

func TestGlobalDriverSessionAndConcurrentRaceSafety(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "concurrent.db")

	tr := NewSession(t, Config{
		LargeTables: []string{"items"},
		DSNContains: dir,
	})

	db, err := sql.Open(Register(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Skipped statements: PRAGMA, CREATE, plain INSERT ... VALUES.
	if _, err := db.ExecContext(ctx, `
PRAGMA journal_mode = WAL;
CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT NOT NULL);
INSERT INTO items(id, name) VALUES (1, 'a'), (2, 'b');
`); err != nil {
		t.Fatal(err)
	}
	if tr.Count() != 0 {
		t.Fatalf("expected 0 captured statements for DDL/PRAGMA/INSERT-VALUES, got %d", tr.Count())
	}

	// Concurrent queries and prepared statements under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				var name string
				if err := db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = ?`, (id%2)+1).Scan(&name); err != nil {
					t.Errorf("concurrent query: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	tr.AssertNoViolations(t)
	if tr.Count() != 80 {
		t.Fatalf("captured = %d, want 80", tr.Count())
	}
}

func TestShouldExplainSQLAndSplitSQLStatements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{"SELECT 1", true},
		{"  -- leading comment\n  /* block */ SELECT * FROM t", true},
		{"WITH c AS (SELECT 1) SELECT * FROM c", true},
		{"UPDATE t SET a=1 WHERE id=1", true},
		{"DELETE FROM t WHERE id=1", true},
		{"INSERT INTO t(a) SELECT a FROM s", true},
		{"REPLACE INTO t(a) SELECT a FROM s", true},
		{"INSERT INTO t(a) VALUES (1)", false},
		{"INSERT OR REPLACE INTO t(a) VALUES ('SELECT inside string')", false},
		{"PRAGMA table_info(t)", false},
		{"BEGIN IMMEDIATE", false},
		{"COMMIT", false},
		{"ROLLBACK", false},
		{"SAVEPOINT sp1", false},
		{"RELEASE sp1", false},
		{"CREATE TABLE t(id INT)", false},
		{"DROP TABLE IF EXISTS t", false},
		{"ALTER TABLE t ADD COLUMN c TEXT", false},
		{"ANALYZE", false},
		{"VACUUM", false},
		{"ATTACH DATABASE ':memory:' AS m", false},
		{"DETACH DATABASE m", false},
		{"EXPLAIN QUERY PLAN SELECT 1", false},
	} {
		if got := ShouldExplainSQL(tc.sql); got != tc.want {
			t.Errorf("ShouldExplainSQL(%q) = %v, want %v", tc.sql, got, tc.want)
		}
	}

	stmts := SplitSQLStatements(`
-- comment with ; semicolon
CREATE TABLE t(id INT, label TEXT DEFAULT 'a;b');
CREATE TRIGGER trg AFTER INSERT ON t BEGIN
  INSERT INTO log SELECT CASE WHEN NEW.id > 0 THEN NEW.id ELSE 0 END;
  DELETE FROM log WHERE id = OLD.id;
END;
DELETE FROM t;
`)
	if len(stmts) != 3 {
		t.Fatalf("SplitSQLStatements returned %d statements, want 3: %#v", len(stmts), stmts)
	}
	if !strings.HasPrefix(stmts[2], "DELETE FROM t") {
		t.Fatalf("3rd split statement = %q, want DELETE FROM t", stmts[2])
	}
}

func TestMultiStmtDDLBatchExplainsPreIndexWriteAndTempTableDrop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := Config{LargeTables: []string{"big_items"}}
	db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
	db.SetMaxOpenConns(1)

	if _, err := db.ExecContext(ctx, `CREATE TABLE big_items(id INTEGER PRIMARY KEY, tag TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	tr.Reset()

	// Pre-index DELETE followed by CREATE INDEX and DROP TEMP TABLE in the same Exec batch:
	// 1. Pre-index DELETE MUST still be explained before CREATE INDEX (catching R3).
	// 2. Subsequent DROP TABLE tmp_ids MUST NOT cause false EXPLAIN errors on DML touching tmp_ids.
	if _, err := db.ExecContext(ctx, `
CREATE TEMP TABLE tmp_ids(id INTEGER PRIMARY KEY);
INSERT INTO tmp_ids(id) VALUES (1);
DELETE FROM big_items WHERE tag = 'stale';
CREATE INDEX idx_big_items_tag ON big_items(tag);
DROP TABLE tmp_ids;
`); err != nil {
		t.Fatalf("multi-stmt DDL+DML batch failed: %v", err)
	}
	if got := tr.ExplainErrors(); len(got) != 0 {
		t.Fatalf("temp table drop caused false explain errors: %+v", got)
	}
	viols := tr.Violations()
	foundR3 := false
	for _, v := range viols {
		if v.Rule == "R3" && v.Table == "big_items" {
			foundR3 = true
		}
	}
	if !foundR3 {
		t.Fatalf("expected R3 violation for pre-index DELETE in multi-stmt DDL batch, got %+v", viols)
	}
}

func TestFTSUnindexedCaughtOnOuterJoinWithoutWhere(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := Config{
		LargeTables: []string{"items"},
		FTSTables:   []string{"items_fts"},
	}
	db, tr := OpenTrackedSQLite(t, ":memory:", cfg)
	db.SetMaxOpenConns(1)

	if _, err := db.ExecContext(ctx, `
CREATE TABLE items(id INTEGER PRIMARY KEY, label TEXT);
CREATE VIRTUAL TABLE items_fts USING fts5(item_id UNINDEXED, body);
`); err != nil {
		t.Fatal(err)
	}
	tr.Reset()

	// JOIN ... ON without WHERE places items_fts in outer loop (joinIdx=1) with empty VIRTUAL TABLE INDEX.
	rows, err := db.QueryContext(ctx, `SELECT i.id FROM items_fts f JOIN items i ON i.id = f.item_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	foundFTS := false
	for _, v := range tr.Violations() {
		if v.Rule == "FTS_UNINDEXED" && v.Table == "items_fts" {
			foundFTS = true
		}
	}
	if !foundFTS {
		t.Fatalf("expected FTS_UNINDEXED on outer-loop FTS JOIN without WHERE, got %+v", tr.Violations())
	}

	// Single-table full COUNT(*) without WHERE or JOIN remains allowed.
	tr.Reset()
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items_fts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if len(tr.Violations()) != 0 {
		t.Fatalf("single-table COUNT(*) on FTS should not trigger violation, got %+v", tr.Violations())
	}
}
