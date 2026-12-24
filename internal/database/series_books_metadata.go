package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// SeriesBooksMetadata is the aggregate of a series's persisted book metadata.
type SeriesBooksMetadata struct {
	Summary       string
	SummaryNumber string
	ReleaseDate   string
	Authors       []Author
	Tags          []string
	UpdatedAt     time.Time
}

const seriesBooksMetadataColumns = "summary,summary_number,release_date,authors_json,tags_json,updated_at"

func scanSeriesBooksMetadata(row interface{ Scan(...any) error }, prefix ...any) (SeriesBooksMetadata, error) {
	var m SeriesBooksMetadata
	var authors, tags, updated string
	err := row.Scan(append(prefix, &m.Summary, &m.SummaryNumber, &m.ReleaseDate, &authors, &tags, &updated)...)
	if err != nil {
		return SeriesBooksMetadata{}, err
	}
	_ = json.Unmarshal([]byte(authors), &m.Authors)
	_ = json.Unmarshal([]byte(tags), &m.Tags)
	m.UpdatedAt = parseTime(updated)
	return m, nil
}

func (s *Store) SeriesBooksMetadataByID(ctx context.Context, seriesID string) (SeriesBooksMetadata, error) {
	m, err := scanSeriesBooksMetadata(s.db.QueryRowContext(ctx,
		"SELECT "+seriesBooksMetadataColumns+" FROM series_books_metadata WHERE series_id=?", seriesID))
	if errors.Is(err, sql.ErrNoRows) {
		return SeriesBooksMetadata{}, nil
	}
	return m, err
}

func (s *Store) SeriesBooksMetadataMap(ctx context.Context, seriesIDs []string) (map[string]SeriesBooksMetadata, error) {
	result := make(map[string]SeriesBooksMetadata, len(seriesIDs))
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		if err := func() error {
			rows, err := s.db.QueryContext(ctx, ExpandInPlaceholders("SELECT series_id,"+seriesBooksMetadataColumns+
				" FROM series_books_metadata WHERE series_id IN (?...)", len(args)), args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				m, err := scanSeriesBooksMetadata(rows, &id)
				if err != nil {
					return err
				}
				result[id] = m
			}
			return rows.Err()
		}(); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// deferSeriesBooksMetadataTx coalesces per-book writes in a single series edit.
func deferSeriesBooksMetadataTx(ctx context.Context, tx *sql.Tx, seriesID string) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO series_books_metadata_dirty(series_id,deferred) VALUES(?,1)
ON CONFLICT(series_id) DO UPDATE SET deferred=1`, seriesID)
	return err
}

func recomputeSeriesBooksMetadataTx(ctx context.Context, tx *sql.Tx, seriesIDs ...string) error {
	if len(seriesIDs) == 0 {
		_, err := tx.ExecContext(ctx, "DELETE FROM series_books_metadata_dirty")
		return err
	}
	for _, chunk := range chunkStrings(seriesIDs, sqlInChunkSize) {
		args := make([]any, len(chunk))
		values := make([]string, len(chunk))
		for i, id := range chunk {
			args[i], values[i] = id, "(?)"
		}
		//nolint:gosec // G202: values contains only literal "(?)" tuples; all values bound via ?
		if _, err := tx.ExecContext(ctx, "INSERT INTO series_books_metadata_dirty(series_id) VALUES "+
			strings.Join(values, ",")+" ON CONFLICT DO NOTHING", args...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, ExpandInPlaceholders("DELETE FROM series_books_metadata_dirty WHERE series_id IN (?...)", len(args)), args...); err != nil {
			return err
		}
	}
	return nil
}

// A single projection trigger serves direct SQL writers, bulk writers and migration.
// It reads only metadata attached to the actual books in the series, including for unions.
const seriesBooksMetadataProjectionTrigger = `
CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_recompute
AFTER DELETE ON series_books_metadata_dirty BEGIN
 INSERT INTO series_books_metadata(series_id,summary,summary_number,release_date,authors_json,tags_json,updated_at)
 SELECT OLD.series_id,summary,summary_number,release_date,authors_json,tags_json,strftime('%Y-%m-%dT%H:%M:%fZ','now')
 FROM (
  WITH volumes AS MATERIALIZED (
   SELECT row_number() OVER (ORDER BY b.number_sort,b.name,b.id) AS book_order,
          b.number_sort, m.summary, trim(m.number) AS number, trim(m.release_date) AS release_date,
          CASE WHEN json_valid(m.authors_json) THEN m.authors_json ELSE '[]' END AS authors,
          CASE WHEN json_valid(m.tags_json) THEN m.tags_json ELSE '[]' END AS tags
   FROM books b CROSS JOIN book_metadata m ON m.book_id=b.id
   WHERE b.series_id=OLD.series_id
  ),
  first_summary AS (
   SELECT summary,coalesce(nullif(number,''),CASE
    WHEN number_sort=CAST(number_sort AS INTEGER) THEN CAST(CAST(number_sort AS INTEGER) AS TEXT)
    ELSE CAST(number_sort AS TEXT) END) AS summary_number
   FROM volumes WHERE trim(summary)<>'' ORDER BY book_order LIMIT 1
  ),
  author_entries AS (
   SELECT book_order, j.key AS entry_order,
          trim(j.value->>'name') AS name,
          coalesce(nullif(lower(trim(j.value->>'role')),''),'writer') AS role
   FROM volumes v, json_each(v.authors) j
   WHERE j.type='object' AND typeof(j.key)='integer'
  ),
  authors AS (
   SELECT *,row_number() OVER (PARTITION BY name COLLATE NOCASE,role ORDER BY book_order,entry_order) AS occurrence
   FROM author_entries WHERE name<>''
  ),
  tags AS (
   SELECT trim(j.value) AS tag,book_order,j.key AS entry_order,
          row_number() OVER (PARTITION BY trim(j.value) COLLATE NOCASE ORDER BY book_order,j.key) AS occurrence
   FROM volumes v, json_each(v.tags) j
   WHERE j.type='text' AND typeof(j.key)='integer' AND trim(j.value)<>''
  )
  SELECT coalesce((SELECT summary FROM first_summary),'') AS summary,
         coalesce((SELECT summary_number FROM first_summary),'') AS summary_number,
         coalesce((SELECT min(release_date) FROM volumes
          WHERE release_date GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]'
            AND date(release_date,'+0 days')=release_date),'') AS release_date,
         (SELECT json_group_array(json_object('name',name,'role',role) ORDER BY book_order,entry_order)
          FROM authors WHERE occurrence=1) AS authors_json,
         (SELECT json_group_array(tag ORDER BY book_order,entry_order)
          FROM tags WHERE occurrence=1) AS tags_json
  WHERE EXISTS (SELECT 1 FROM series WHERE id=OLD.series_id)
    AND EXISTS (SELECT 1 FROM volumes)
 ) WHERE true
 ON CONFLICT(series_id) DO UPDATE SET summary=excluded.summary,summary_number=excluded.summary_number,
  release_date=excluded.release_date,authors_json=excluded.authors_json,tags_json=excluded.tags_json,updated_at=excluded.updated_at
 WHERE (summary,summary_number,release_date,authors_json,tags_json) IS NOT
       (excluded.summary,excluded.summary_number,excluded.release_date,excluded.authors_json,excluded.tags_json);

 DELETE FROM series_books_metadata WHERE series_id=OLD.series_id
  AND NOT EXISTS (
   SELECT 1 FROM books b CROSS JOIN book_metadata m ON m.book_id=b.id WHERE b.series_id=OLD.series_id
  );
 DELETE FROM series_book_tags WHERE series_id=OLD.series_id AND tag NOT IN (
  SELECT j.value FROM series_books_metadata m,json_each(m.tags_json) j WHERE m.series_id=OLD.series_id
 );
 INSERT INTO series_book_tags(series_id,tag)
 SELECT OLD.series_id,j.value FROM series_books_metadata m,json_each(m.tags_json) j
 WHERE m.series_id=OLD.series_id ON CONFLICT DO NOTHING;
END;

CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_bulk_end
AFTER UPDATE OF bulk_mode ON shelf_revision
WHEN OLD.bulk_mode<>0 AND NEW.bulk_mode=0 AND EXISTS (SELECT 1 FROM series_books_metadata_dirty) BEGIN
 DELETE FROM series_books_metadata_dirty;
END;

CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_book_move
AFTER UPDATE OF series_id,number_sort,name ON books
WHEN (NEW.series_id,NEW.number_sort,NEW.name) IS NOT (OLD.series_id,OLD.number_sort,OLD.name)
 AND EXISTS (SELECT 1 FROM book_metadata WHERE book_id=NEW.id) BEGIN
 INSERT INTO series_books_metadata_dirty(series_id) VALUES(OLD.series_id),(NEW.series_id)
 ON CONFLICT DO NOTHING;
 DELETE FROM series_books_metadata_dirty
 WHERE series_id IN (OLD.series_id,NEW.series_id) AND deferred=0
   AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0;
END;

CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_book_before_delete
BEFORE DELETE ON books WHEN EXISTS (SELECT 1 FROM book_metadata WHERE book_id=OLD.id) BEGIN
 INSERT INTO series_books_metadata_dirty(series_id) VALUES(OLD.series_id) ON CONFLICT DO NOTHING;
END;

CREATE TRIGGER IF NOT EXISTS trg_series_books_metadata_book_after_delete
AFTER DELETE ON books BEGIN
 DELETE FROM series_books_metadata_dirty WHERE series_id=OLD.series_id AND deferred=0
  AND (SELECT bulk_mode FROM shelf_revision WHERE id=1)=0;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_book_tags_ai AFTER INSERT ON series_book_tags BEGIN
 INSERT INTO search_fts_dirty(kind, row_id, gen)
 SELECT 's', s.rowid, 1 FROM series s WHERE s.id = NEW.series_id
 ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sfts_book_tags_ad AFTER DELETE ON series_book_tags BEGIN
 INSERT INTO search_fts_dirty(kind, row_id, gen)
 SELECT 's', s.rowid, 1 FROM series s WHERE s.id = OLD.series_id
 ON CONFLICT(kind, row_id) DO UPDATE SET gen = gen + 1;
END;
`
