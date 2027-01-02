package database

import (
	"context"
	"database/sql"
	"slices"
	"strings"
)

type unionBookMove struct {
	oldID, newID, newSeries, newParent string
	sameArchive                        bool
}

type unionSeriesMove struct {
	oldID, newID string
}

func sameUnionArchive(old existingUnionBook, oldSources []unionBookSrcRef, book *unionMergedBook) bool {
	return len(oldSources) > 0 && oldSources[0].BookID == book.Sources[0].BookID &&
		old.Name == book.Name && old.Size == book.Size && old.SHA1 == book.SHA1 &&
		nullStrEqual(old.FileModifiedAt, book.FileModifiedAt)
}

func findUnionRegroupMoves(
	merged []*unionMergedSeries,
	oldBooks map[string]existingUnionBook, oldSources map[string][]unionBookSrcRef,
	desiredBooks, desiredSeries map[string]struct{},
) ([]unionBookMove, []unionSeriesMove, map[unionSeriesMove]struct{}) {
	oldBySource := make(map[string][]string)
	for oldID, sources := range oldSources {
		for _, source := range sources {
			oldBySource[source.BookID] = append(oldBySource[source.BookID], oldID)
		}
	}
	type match struct {
		book         *unionMergedBook
		series       *unionMergedSeries
		predecessors int
	}
	newByOld := make(map[string]match)
	lineage := make(map[unionSeriesMove]struct{})
	predecessors := make(map[string]struct{})
	for _, series := range merged {
		for _, book := range series.Books {
			clear(predecessors)
			for _, source := range book.Sources {
				for _, oldID := range oldBySource[source.BookID] {
					predecessors[oldID] = struct{}{}
				}
			}
			for oldID := range predecessors {
				oldSeriesID := oldBooks[oldID].SeriesID
				if oldSeriesID != series.ID {
					lineage[unionSeriesMove{oldSeriesID, series.ID}] = struct{}{}
				}
				if _, retained := desiredBooks[oldID]; retained && oldID != book.ID {
					continue
				}
				if _, seen := newByOld[oldID]; seen {
					newByOld[oldID] = match{} // One old volume has multiple successors.
				} else {
					newByOld[oldID] = match{book, series, len(predecessors)}
				}
			}
		}
	}

	type seriesMatch struct {
		newID string
		count int
	}
	var books []unionBookMove
	seriesByOld := make(map[string]seriesMatch)
	newSeriesSizes := make(map[string]int)
	oldSeriesSizes := make(map[string]int)
	for oldID, prev := range oldBooks {
		oldSeriesSizes[prev.SeriesID]++
		m := newByOld[oldID]
		if m.book == nil || (oldID == m.book.ID && prev.SeriesID == m.series.ID) {
			continue
		}
		books = append(books, unionBookMove{oldID, m.book.ID, m.series.ID, m.series.CID, sameUnionArchive(prev, oldSources[oldID], m.book)})

		// The series follows a bijection of logical volumes. Replicas may
		// have been added, removed or reordered without changing that bijection.
		if _, retained := desiredSeries[prev.SeriesID]; retained || m.predecessors != 1 {
			continue
		}
		correspondence := seriesByOld[prev.SeriesID]
		if correspondence.count == 0 {
			correspondence.newID = m.series.ID
		} else if correspondence.newID != m.series.ID {
			correspondence.newID = ""
		}
		correspondence.count++
		seriesByOld[prev.SeriesID] = correspondence
		newSeriesSizes[m.series.ID] = len(m.series.Books)
	}
	var series []unionSeriesMove
	for oldID, m := range seriesByOld {
		if m.newID != "" && m.count == oldSeriesSizes[oldID] && m.count == newSeriesSizes[m.newID] {
			series = append(series, unionSeriesMove{oldID, m.newID})
		}
	}
	slices.SortFunc(books, func(a, b unionBookMove) int { return strings.Compare(a.oldID, b.oldID) })
	return books, series, lineage
}

func propagateUnionRegroupNSFW(ctx context.Context, tx *sql.Tx, lineage map[unionSeriesMove]struct{}) error {
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE union_regroup_lineage(old_id TEXT NOT NULL,new_id TEXT NOT NULL,PRIMARY KEY(old_id,new_id)) WITHOUT ROWID`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO union_regroup_lineage VALUES(?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for move := range lineage {
		if _, err := stmt.ExecContext(ctx, move.oldID, move.newID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO series_metadata(series_id,reading_direction,is_nsfw,updated_at)
SELECT DISTINCT m.new_id,'',1,?
FROM union_regroup_lineage m JOIN series_metadata old ON old.series_id=m.old_id
WHERE old.is_nsfw=1
ON CONFLICT(series_id) DO UPDATE SET is_nsfw=1,updated_at=excluded.updated_at
WHERE series_metadata.nsfw_lock=0 AND series_metadata.is_nsfw=0;
DROP TABLE temp.union_regroup_lineage;`, nowText())
	return err
}

func moveUnionRegroupState(ctx context.Context, tx *sql.Tx, books []unionBookMove, series []unionSeriesMove) error {
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE union_regroup_books(
 old_id TEXT PRIMARY KEY, new_id TEXT NOT NULL, new_series TEXT NOT NULL, new_parent TEXT NOT NULL,
 old_file TEXT NOT NULL, new_file TEXT NOT NULL, same_archive INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX temp.union_regroup_books_new_idx ON union_regroup_books(new_id);`); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO union_regroup_books
SELECT old.id,new.id,?,?,old.file_id,new.file_id,?
FROM books old CROSS JOIN books new WHERE old.id=? AND new.id=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, move := range books {
		if _, err := stmt.ExecContext(ctx, move.newSeries, move.newParent, move.sameArchive, move.oldID, move.newID); err != nil {
			return err
		}
	}

	// A destination can already have state if its physical members were
	// rescanned separately. Resolve conflicts independently for each user.
	for _, item := range []struct{ table, columns, fields, timestamp string }{
		{"book_read_progress", "completed,page,read_date,completed_at,updated_at",
			"completed=excluded.completed,page=excluded.page,read_date=excluded.read_date,completed_at=excluded.completed_at,updated_at=excluded.updated_at", "updated_at"},
		{"book_read_progress_tombstones", "deleted_at", "deleted_at=excluded.deleted_at", "deleted_at"},
		{"book_page_progress", "last_loaded_page,max_loaded_page,page_count,updated_at",
			"last_loaded_page=excluded.last_loaded_page,max_loaded_page=excluded.max_loaded_page,page_count=excluded.page_count,updated_at=excluded.updated_at", "updated_at"},
	} {
		//nolint:gosec // G202: table/columns/fields come from hardcoded regroup table descriptors
		if _, err := tx.ExecContext(ctx, `
INSERT INTO `+item.table+`(user_id,book_id,series_id,`+item.columns+`)
SELECT old.user_id,m.new_id,m.new_series,`+item.columns+`
FROM union_regroup_books m JOIN `+item.table+` old ON old.book_id=m.old_id
WHERE true ORDER BY m.old_id
ON CONFLICT(user_id,book_id) DO UPDATE SET series_id=excluded.series_id,`+item.fields+`
WHERE rtrim(excluded.`+item.timestamp+`,'Z')>rtrim(`+item.table+`.`+item.timestamp+`,'Z')
   OR excluded.series_id IS NOT `+item.table+`.series_id;
DELETE FROM `+item.table+` WHERE book_id IN (SELECT old_id FROM union_regroup_books WHERE old_id<>new_id);`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM book_read_progress AS p
WHERE p.book_id IN (SELECT new_id FROM union_regroup_books)
  AND EXISTS (SELECT 1 FROM book_read_progress_tombstones t
              WHERE t.user_id=p.user_id AND t.book_id=p.book_id AND rtrim(t.deleted_at,'Z')>=rtrim(p.updated_at,'Z'));
DELETE FROM book_read_progress_tombstones AS t
WHERE t.book_id IN (SELECT new_id FROM union_regroup_books)
  AND EXISTS (SELECT 1 FROM book_read_progress p WHERE p.user_id=t.user_id AND p.book_id=t.book_id);

UPDATE OR IGNORE book_download_stats AS old SET book_id=m.new_id,series_id=m.new_series
FROM union_regroup_books m WHERE old.book_id=m.old_id;
UPDATE user_page_favorites AS old SET book_id=m.new_id,series_id=m.new_series
FROM union_regroup_books m WHERE old.book_id=m.old_id;
UPDATE OR IGNORE archive_password_bindings AS old SET book_id=m.new_id,series_id=m.new_series,parent_cid=m.new_parent
FROM union_regroup_books m WHERE old.book_id=m.old_id;
UPDATE maintenance_runs AS run
SET book_id=m.new_id,series_id=m.new_series,target_id=CASE WHEN run.target_type='book' THEN m.new_id ELSE run.target_id END
FROM union_regroup_books m WHERE run.book_id=m.old_id;

INSERT INTO readlist_books(readlist_id,book_id,position)
SELECT rb.readlist_id,m.new_id,min(rb.position)
FROM union_regroup_books m JOIN readlist_books rb ON rb.book_id=m.old_id
GROUP BY rb.readlist_id,m.new_id
ON CONFLICT(readlist_id,book_id) DO NOTHING;

INSERT INTO kobo_device_dismissed_items(device_id,item_type,item_id,dismissed_at)
SELECT dm.device_id,'comic',m.new_id,MAX(dm.dismissed_at)
FROM union_regroup_books m JOIN kobo_device_dismissed_items dm ON dm.item_type='comic' AND dm.item_id=m.old_id
GROUP BY dm.device_id,m.new_id
ON CONFLICT(device_id,item_type,item_id) DO UPDATE SET
 dismissed_at=MAX(kobo_device_dismissed_items.dismissed_at, excluded.dismissed_at);
DELETE FROM kobo_device_dismissed_items
WHERE item_type='comic' AND item_id IN (SELECT old_id FROM union_regroup_books WHERE old_id<>new_id);
`); err != nil {
		return err
	}

	for _, table := range []string{"book_source_bindings", "book_cover_candidates"} {
		//nolint:gosec // G202: table comes from hardcoded 2-element literal slice
		if _, err := tx.ExecContext(ctx, `
UPDATE OR IGNORE `+table+` AS old SET book_id=m.new_id FROM union_regroup_books m WHERE old.book_id=m.old_id`); err != nil {
			return err
		}
	}
	for _, item := range []struct{ table, id, version, condition string }{
		{"book_metadata", "book_id", "comicinfo_version", ""},
		{"book_thumbnails", "book_id", "source_version", " AND m.same_archive"},
		{"zip_indexes", "book_id", "version", " AND m.same_archive"},
		{"series_thumbnails", "source_book_id", "source_version", " AND m.same_archive"},
	} {
		// Archive versions start with the file ID. Union directory IDs
		// contain NUL, so the comparison and splice must use byte offsets.
		//nolint:gosec // G202: item fields come from hardcoded regroup table descriptors
		if _, err := tx.ExecContext(ctx, `
UPDATE OR IGNORE `+item.table+` AS old
SET `+item.id+`=m.new_id,
    `+item.version+`=CASE WHEN m.same_archive AND
      substr(CAST(old.`+item.version+` AS BLOB),1,length(CAST(m.old_file AS BLOB))+1)=CAST(m.old_file||':' AS BLOB)
      THEN m.new_file||CAST(substr(CAST(old.`+item.version+` AS BLOB),length(CAST(m.old_file AS BLOB))+1) AS TEXT)
      ELSE old.`+item.version+` END
FROM union_regroup_books m WHERE old.`+item.id+`=m.old_id`+item.condition); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
WITH covers AS MATERIALIZED (
 SELECT m.new_id,old.custom_cover_path,old.custom_cover_url,old.cover_source,
        row_number() OVER (PARTITION BY m.new_id ORDER BY old.updated_at DESC,old.book_id) AS rank
 FROM union_regroup_books m JOIN book_metadata old ON old.book_id=m.old_id
 WHERE old.custom_cover_path<>'' OR old.custom_cover_url<>''
)
UPDATE book_metadata AS target
SET custom_cover_path=c.custom_cover_path,custom_cover_url=c.custom_cover_url,
    cover_source=CASE WHEN target.cover_source='auto' THEN c.cover_source ELSE target.cover_source END
FROM covers c WHERE c.rank=1 AND target.book_id=c.new_id AND target.custom_cover_path='' AND target.custom_cover_url='';

UPDATE books AS new SET
 number_sort_override=CASE WHEN new.number_sort_override IS NULL THEN old.number_sort_override ELSE new.number_sort_override END,
 epub_mode_override=CASE WHEN new.epub_mode_override='' THEN old.epub_mode_override ELSE new.epub_mode_override END,
 epub_layout=CASE WHEN m.same_archive AND new.epub_layout='' THEN old.epub_layout ELSE new.epub_layout END,
 reading_dir_hint=CASE WHEN m.same_archive AND new.reading_dir_hint='' THEN old.reading_dir_hint ELSE new.reading_dir_hint END,
 epub_layout_version=CASE WHEN m.same_archive AND new.epub_layout_version='' THEN
   CASE WHEN substr(CAST(old.epub_layout_version AS BLOB),1,length(CAST(m.old_file AS BLOB))+1)=CAST(m.old_file||':' AS BLOB)
     THEN m.new_file||CAST(substr(CAST(old.epub_layout_version AS BLOB),length(CAST(m.old_file AS BLOB))+1) AS TEXT)
     ELSE old.epub_layout_version END
   ELSE new.epub_layout_version END
FROM union_regroup_books m JOIN books old ON old.id=m.old_id
WHERE new.id=m.new_id
  AND ((new.number_sort_override IS NULL AND old.number_sort_override IS NOT NULL)
       OR (new.epub_mode_override='' AND old.epub_mode_override<>'')
       OR (m.same_archive AND new.epub_layout='' AND old.epub_layout<>''));`); err != nil {
		return err
	}
	if err := moveUnionRegroupVirtualChaptersTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE temp.union_regroup_books;`); err != nil {
		return err
	}
	return moveUnionRegroupSeriesStateTx(ctx, tx, series)
}

func moveUnionRegroupSeriesStateTx(ctx context.Context, tx *sql.Tx, series []unionSeriesMove) error {
	if len(series) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
CREATE TEMP TABLE scan_series_successors(old_id TEXT PRIMARY KEY,new_id TEXT NOT NULL UNIQUE) WITHOUT ROWID`); err != nil {
		return err
	}
	seriesStmt, err := tx.PrepareContext(ctx, `INSERT INTO scan_series_successors VALUES(?,?)`)
	if err != nil {
		return err
	}
	defer seriesStmt.Close()
	for _, move := range series {
		if _, err := seriesStmt.ExecContext(ctx, move.oldID, move.newID); err != nil {
			return err
		}
	}
	if err := copySeriesState(ctx, tx); err != nil {
		return err
	}
	// Transferred imported covers remain referenced by the successor.
	if _, err := tx.ExecContext(ctx, `
DELETE FROM series_cover_candidates AS old WHERE EXISTS (
 SELECT 1 FROM scan_series_successors m JOIN series_cover_candidates next
 ON next.series_id=m.new_id AND next.source_id=old.source_id AND next.cover_kind=old.cover_kind AND next.cover_ref=old.cover_ref
 WHERE m.old_id=old.series_id
);
DROP TABLE temp.scan_series_successors;`); err != nil {
		return err
	}
	return nil
}
