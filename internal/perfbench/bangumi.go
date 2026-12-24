package perfbench

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	bangumiDir  = "bangumi"
	bangumiName = "bangumi-archive.db"
)

func bangumiPath(root string) string {
	return filepath.Join(root, "data", bangumiDir, bangumiName)
}

func seedBangumi(ctx context.Context, root string, subjects int, seed int64) (err error) {
	path := bangumiPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", database.SQLiteFileURI(path, "mode=rwc&_pragma=synchronous(OFF)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, bangumiSchema); err != nil {
		return err
	}
	// Each series has two title terms and one linked volume. Volume titles
	// stay out of the term dictionary, as in the production importer.
	if _, err := tx.ExecContext(ctx, `
WITH RECURSIVE ordinal(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM ordinal WHERE n<?)
INSERT INTO bgm_subjects
(id,platform,is_series,name,name_cn,summary,publisher,status,release_date,total_volumes,score,rank,
 genres_json,tags_json,authors_json,aliases_json)
SELECT 3000000+n,1001,n<=?1/2,printf('PerfArchive%016x%05d',?2,n),printf('合成图鉴%016x%05d',?2,n),
 '纯合成离线漫画资料。','Perf Archive Press','ENDED','2020-01-01',CASE WHEN n<=?1/2 THEN 1 END,
 5.0+n%50/10.0,n,'["Fantasy"]','["perf-archive"]','[]','[]'
FROM ordinal`, subjects, seed); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_terms(term_key,subject_id,is_primary)
SELECT lower(name),id,1 FROM bgm_subjects WHERE is_series
UNION ALL SELECT name_cn,id,1 FROM bgm_subjects WHERE is_series;
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE INDEX idx_bgm_subject_relations_src ON bgm_subject_relations(subject_id,relation_type,sort_order);
`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id,relation_type,related_subject_id,sort_order)
SELECT id,1003,id+?,1 FROM bgm_subjects WHERE is_series`, subjects/2); err != nil {
		return err
	}
	// Leave count keys absent to exercise loading an existing index that
	// predates cached counts, without triggering a format or terms rebuild.
	if _, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES
 ('dump_name','perfseed-synthetic'),('import_format_version','6'),
 ('terms_schema_version','5'),('dump_created_at',?1),('imported_at',?1),('includes_nsfw','1')
`, fixtureTime.Format(timeLayout)); err != nil {
		return err
	}
	return tx.Commit()
}

const bangumiSchema = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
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
  is_primary INTEGER NOT NULL,
  PRIMARY KEY(term_key, subject_id)
);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(subject_id, relation_type, related_subject_id)
);
`
