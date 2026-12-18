package perfbench

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
)

func populateCatalog(ctx context.Context, tx *sql.Tx, plan []plannedSeries, m *Manifest) error {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE perf_plan (
ordinal INTEGER PRIMARY KEY, owner TEXT, title TEXT, volumes INTEGER,
subject INTEGER, nsfw INTEGER, modified TEXT, created TEXT, replica INTEGER
)`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO perf_plan VALUES(?,?,?,?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, p := range plan {
		if _, err := stmt.ExecContext(ctx, i+1, p.owner, p.title, p.volumes, p.subject, p.nsfw, p.modified, p.created, p.replica); err != nil {
			return err
		}
	}
	// The first duplicate is safe for work and its visible ID depends on the
	// assigned layer. Either the independent main shelf or the union owns it.
	lib := mainLibrary
	if plan[8].layers == 2 {
		lib = unionLibrary
	}
	m.Slots.DupBgmSeriesID = catalogSeriesID(9, lib)
	m.Slots.MedianSeriesID = medianSeries(plan)

	for _, step := range catalogSQL {
		if _, err := tx.ExecContext(ctx, step.sql); err != nil {
			return fmt.Errorf("seed %s: %w", step.name, err)
		}
	}
	return nil
}

var catalogSQL = []struct{ name, sql string }{
	{"series plan", `CREATE TEMP TABLE perf_series AS
WITH extended AS (
 SELECT p.*, owner AS lib, volumes AS n FROM perf_plan p
 UNION ALL SELECT p.*, 'perf-union', volumes FROM perf_plan p WHERE owner<>'perf-main'
 UNION ALL SELECT p.*, CASE WHEN owner='perf-secondary' THEN 'perf-vault' ELSE 'perf-secondary' END,
  min(volumes,3) FROM perf_plan p WHERE replica
)
SELECT *, printf('perf-s%05d-%s',ordinal,lib) AS sid, printf('%05d',ordinal) AS series_key,
 CASE WHEN volumes=1 THEN printf('_oneshots/Work %05d.cbz',ordinal) ELSE printf('Work %05d',ordinal) END AS rel
FROM extended`},
	{"enter bulk mode", `UPDATE shelf_revision SET bulk_mode=1 WHERE id=1`},
	{"series", `INSERT INTO series
(id,library_id,cid,name,relative_path,one_shot,file_modified_at,
 books_count,latest_book_modified_at,latest_book_created_at,
 ingest_batch_at,latest_book_content_updated_at,sort_modified_at,sort_created_at,created_at,updated_at,seen_scan_id)
SELECT sid,lib,series_key,title,rel,volumes=1,modified,n,modified,created,
 created,modified,modified||'|'||modified,created||'|'||created,created,modified,'perfseed'
FROM perf_series ORDER BY ordinal,lib`},
	{"books", `WITH RECURSIVE numbers(v) AS (SELECT 1 UNION ALL SELECT v+1 FROM numbers WHERE v<1000)
INSERT INTO books
(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,
 number_sort,content_updated_at,sort_created_at,sort_modified_at,created_at,updated_at,seen_scan_id)
SELECT printf('%s-` + perfBookIDPad + `-%04d',s.sid,v),s.sid,s.lib,
 CASE WHEN volumes=1 THEN rel ELSE rel||printf('/Volume %04d.cbz',v) END,
 CASE WHEN volumes=1 THEN '_oneshots' ELSE series_key END,
 CASE WHEN volumes=1 THEN printf('Work %05d.cbz',ordinal) ELSE printf('Volume %04d.cbz',v) END,
 1048576+(ordinal*8797+v*104729)%84000000,'',s.created,s.modified,v,
 s.modified,s.created||'|'||s.created,s.modified||'|'||s.modified,s.created,s.modified,'perfseed'
FROM perf_series s CROSS JOIN numbers WHERE v<=s.n`},
	{"series metadata", `INSERT INTO series_metadata
(series_id,bgm_subject_id,scrape_status,scrape_confidence,scrape_synced_at,cover_source,bgm_score,
 bgm_rank,status,title,title_sort,summary,reading_direction,publisher,age_rating,language,
 total_book_count,release_date,genres_json,tags_json,authors_json,alternate_titles_json,is_nsfw,match_origin,updated_at)
SELECT sid,nullif(subject,0),CASE WHEN subject>0 THEN 'matched' ELSE 'unmatched' END,
 CASE WHEN subject>0 THEN 0.80+(ordinal%20)/100.0 ELSE 0 END,modified,'book',
 CASE WHEN subject>0 THEN 5.0+(ordinal%50)/10.0 END,
 CASE WHEN subject>0 THEN 1+(ordinal*19)%50000 END,
 CASE WHEN ordinal%4=0 THEN 'ENDED' ELSE 'ONGOING' END,title,title,
 printf('合成书库作品 %05d。纸上城市的奇幻旅行与月台见闻。',ordinal),'RIGHT_TO_LEFT',
 printf('Perf Press %02d',ordinal%24),CASE WHEN nsfw THEN 18 ELSE 12 END,
 CASE WHEN ordinal%6=0 THEN 'ja' ELSE 'zh' END,n,substr(created,1,10),
 json_array(CASE WHEN ordinal%2=0 THEN 'Fantasy' ELSE 'Adventure' END),
 CASE WHEN ordinal%173=1 THEN json_array('perf-rare-chronicle','perf-common-fantasy')
      WHEN ordinal%5<>0 THEN json_array('perf-common-fantasy',printf('perf-theme-%02d',ordinal%48))
      ELSE json_array(printf('perf-theme-%02d',ordinal%48)) END,
 json_array(json_object('name',printf('Perf Studio %03d',ordinal%151),'role','writer')),
 json_array(json_object('label','en','title',printf('Perf Work %05d',ordinal))),
 nsfw AND (NOT replica OR lib IN ('perf-union','perf-vault')),CASE WHEN subject>0 THEN 'auto' ELSE '' END,modified
FROM perf_series`},
	{"tag index", `INSERT INTO series_tags(series_id,tag)
SELECT series_id,j.value FROM series_metadata m,json_each(m.tags_json) j`},
	{"genre index", `INSERT INTO series_genres(series_id,genre)
SELECT series_id,j.value FROM series_metadata m,json_each(m.genres_json) j`},
	{"author index", `INSERT INTO series_authors(series_id,name,role)
SELECT series_id,json_extract(j.value,'$.name'),json_extract(j.value,'$.role')
FROM series_metadata m,json_each(m.authors_json) j`},
	{"union series mappings", `INSERT INTO union_series_sources(union_series_id,priority,source_series_id,source_library_id)
SELECT printf('perf-s%05d-perf-union',ordinal),lib='perf-vault',sid,lib FROM perf_series
WHERE lib IN ('perf-secondary','perf-vault')`},
	{"union book mappings", `INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size)
SELECT printf('perf-s%05d-perf-union-` + perfBookIDPad + `-%04d',s.ordinal,b.number_sort),s.lib='perf-vault',b.id,s.lib,b.size
FROM perf_series s JOIN books b ON b.series_id=s.sid WHERE s.lib IN ('perf-secondary','perf-vault')`},
	{"volume metadata", `INSERT INTO book_metadata(book_id,title,summary,release_date,tags_json,authors_json,updated_at)
SELECT b.id,printf('Perf Volume %04d',b.number_sort),'合成连载章节',substr(b.file_created_at,1,10),
 '["perf-volume"]','[{"name":"Perf Studio","role":"writer"}]',b.updated_at
FROM perf_series s JOIN books b ON b.series_id=s.sid
WHERE (s.ordinal<=5 OR s.ordinal%19=0) AND (b.number_sort=1 OR b.number_sort%7=0)`},
	{"leave bulk mode", `UPDATE shelf_revision SET bulk_mode=0,catalog=catalog+1 WHERE id=1`},
	{"drop series plan", `DROP TABLE perf_series`},
	{"drop catalog plan", `DROP TABLE perf_plan`},
}

// Seed persisted performance data for the catalog-only volumes. The archive
// template is shared by the physical ZIP rows and requires no archive reads.
func seedPerformanceRows(ctx context.Context, tx *sql.Tx, spec scaleSpec) error {
	const pageCount = 48
	pages := make([]archive.PageEntry, pageCount)
	for i := range pages {
		pages[i] = archive.PageEntry{
			Number: i + 1, ArchiveIndex: i, Format: "zip",
			Name:           fmt.Sprintf("Synthetic Archive Edition/Digital Master/High Resolution Art Proof/Restored Color Pages/Chapter 001/Double Spread/Illustrated sequence %03d/Perf test Page %03d.jpg", i+1, i+1),
			CompressedSize: uint64(148000 + i*113), UncompressedSize: uint64(149000 + i*131),
			Method: 8, MimeType: "image/jpeg", DataOffset: int64(145000 + i*153011), CRC32: uint32(3700000000) + uint32(i)*32539,
		}
	}
	indexJSON, err := json.Marshal(pages)
	if err != nil {
		return err
	}
	for _, step := range []struct {
		name, query string
		args        []any
	}{
		{"physical archive indexes", `INSERT INTO zip_indexes
(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT id,printf('%s:zip:%d:%s:%s',file_id,size,sha1,replace(file_modified_at,'.000Z','Z')),?,?,1500000+rowid%9000000,created_at,updated_at
FROM books WHERE library_id IN (?,?,?) ORDER BY rowid LIMIT ?`,
			[]any{pageCount, string(indexJSON), mainLibrary, secondLibrary, vaultLibrary, spec.zipIndexes}},
		{"union archive indexes", `INSERT INTO zip_indexes
(book_id,version,page_count,index_json,index_duration_ns,created_at,updated_at)
SELECT union_book_id,version,page_count,'[]',index_duration_ns,created_at,updated_at
FROM (
 SELECT ubs.union_book_id,z.version,z.page_count,z.index_duration_ns,z.created_at,z.updated_at,
        row_number() OVER (PARTITION BY ubs.union_book_id ORDER BY ubs.priority) AS source_rank
 FROM zip_indexes z
 CROSS JOIN union_book_sources ubs ON ubs.source_book_id=z.book_id
 CROSS JOIN books ub ON ub.id=ubs.union_book_id
 WHERE ub.library_id=? AND ubs.source_size=ub.size
) WHERE source_rank=1`, []any{unionLibrary}},
		{"download statistics", `INSERT INTO book_download_stats(book_id,series_id,bytes,duration_ns,samples,updated_at)
SELECT id,series_id,size*(1+rowid%7),2000000+rowid%90000000,1+rowid%7,updated_at
FROM books ORDER BY rowid LIMIT ?`, []any{spec.downloads}},
		{"cache statistics", `INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
SELECT id||':perfseed',cache_type,printf('%s/perfseed/%08d.cache',cache_type,rowid),65536+rowid*997%262144,updated_at,created_at
FROM (
 SELECT id,rowid,updated_at,created_at,CASE rowid%3 WHEN 0 THEN ? WHEN 1 THEN ? ELSE ? END AS cache_type
 FROM books WHERE library_id IN (?,?,?) ORDER BY rowid LIMIT ?
)`, []any{cache.TypeRange, cache.TypePage, cache.TypePDFPage, mainLibrary, secondLibrary, vaultLibrary, spec.cacheEntries}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return fmt.Errorf("seed %s: %w", step.name, err)
		}
	}
	return nil
}
