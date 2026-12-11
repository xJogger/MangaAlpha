package database

import (
	"path/filepath"
	"testing"
)

func TestGalleryTitleRowsPagePastHiddenLibraries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "gallery-visibility.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, lib := range []Library{
		{ID: "hidden", Name: "Hidden", RootCID: "hidden"},
		{ID: "visible", Name: "Visible", RootCID: "visible", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<?)
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
SELECT printf('hidden-%04d',n),'hidden',printf('%04d',n),'Hidden','Hidden','now','now','fixture' FROM seq;
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('visible-series','visible','visible-series','Visible','Visible','now','now','fixture');
INSERT INTO series_metadata(series_id,title,ext_source_id,ext_entry_id,updated_at)
SELECT id,'Original','gallery','101','now' FROM series;
INSERT INTO series_source_bindings(series_id,source_id,entry_id,updated_at)
SELECT id,'gallery','101','now' FROM series WHERE id LIKE 'hidden-%' AND rowid%2=0
`, 2*GalleryTitleBatchSize); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListGalleryTitleRows(ctx, "gallery", "")
	if err != nil || len(rows) != 1 || rows[0].SeriesID != "visible-series" {
		t.Fatalf("title refresh page = %+v, %v", rows, err)
	}
	disabled := false
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "visible", nil, &disabled, nil, nil); err != nil {
		t.Fatal(err)
	}
	count, err := store.ApplyGalleryTitleUpdates(ctx, []GalleryTitleUpdate{
		{Before: rows[0], Title: "Rewritten", TitleSort: "Rewritten", Aliases: "[]"},
	})
	if err != nil || count != 0 {
		t.Fatalf("write after library was hidden changed %d rows, %v", count, err)
	}
	var title string
	if err := store.DB().QueryRowContext(ctx, "SELECT title FROM series_metadata WHERE series_id='visible-series'").Scan(&title); err != nil || title != "Original" {
		t.Fatalf("hidden title = %q, %v", title, err)
	}
}
