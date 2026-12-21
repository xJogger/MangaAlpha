package extmeta

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func makeExportTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 24; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeExportTestJPEG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 24))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 24; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLibraryExportShareModeZeroUnpackAndZeroPrivacy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, manager, dataDir := newTestManager(t, ManagerOptions{})

	// Create a dummy archive dir on disk, seed DB, then REMOVE all archives before export
	// to prove 100% zero archive unpacking.
	comicsRoot := filepath.Join(t.TempDir(), "PrivateUserMangaRoot")
	seriesDir := filepath.Join(comicsRoot, "OrigFolder_StarGate")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cbz1 := filepath.Join(seriesDir, "[星辰工坊] 星辰之门 第01卷.cbz")
	cbz2 := filepath.Join(seriesDir, "[星辰工坊] 星辰之门 第02卷.cbz")
	if err := os.WriteFile(cbz1, []byte("not-a-valid-zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cbz2, []byte("not-a-valid-zip"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Prepare 3-tier pre-cached disk covers.
	seriesBgmCover := makeExportTestJPEG(t, 200, 40, 40)
	bookCustomCover := makeExportTestPNG(t, 40, 180, 60)
	bookThumbCover := makeExportTestPNG(t, 40, 90, 210)
	if err := os.MkdirAll(filepath.Join(dataDir, "thumbnails", "bangumi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "thumbnails", "bangumi", "bgm_551001.jpg"), seriesBgmCover, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "book-covers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-covers", "custom_a1.png"), bookCustomCover, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "book-thumbnails"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-thumbnails", "thumb_a2.png"), bookThumbCover, 0o600); err != nil {
		t.Fatal(err)
	}

	now := "2026-07-01T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_phys','Physical Library','root_phys','local',?,1,?,?),
  ('lib_115','Cloud Library','987654321012345','115','',1,?,?),
  ('lib_union','Virtual Union','union:lib_union','union','',1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_scraped','lib_phys','cid_s1','OrigFolder_StarGate','OrigFolder_StarGate',2,?,?,'scan1'),
  ('s_blank','lib_phys','cid_s2','BlankUnscrapedFolder','BlankUnscrapedFolder',1,?,?,'scan1'),
  ('s_union','lib_union','union:s_union','UnionVirtualSeries','UnionVirtualSeries',1,?,?,'scan1');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_a1','s_scraped','lib_phys','f_a1','cid_s1','[星辰工坊] 星辰之门 第01卷.cbz',1024,'pc_secret_1',1,?,?,'scan1'),
  ('b_a2','s_scraped','lib_phys','f_a2','cid_s1','[星辰工坊] 星辰之门 第02卷.cbz',2048,'pc_secret_2',2,?,?,'scan1'),
  ('b_blank','s_blank','lib_phys','f_b1','cid_s2','Blank Vol.01.cbz',512,'',1,?,?,'scan1'),
  ('b_union','s_union','lib_union','f_u1','union:s_union','Union Vol.01.cbz',512,'',1,?,?,'scan1');

INSERT INTO series_metadata(
  series_id,title,summary,status,publisher,language,tags_json,genres_json,authors_json,
  alternate_titles_json,links_json,bgm_subject_id,bgm_score,updated_at
) VALUES (
  's_scraped','星辰之门','合成测试作品简介','ENDED','测试出版','zh',
  '["科幻","星际"]','["少年漫画"]',
  '[{"name":"合成作者甲","role":"writer"}]',
  '[{"label":"en","title":"Star Gate Chronicle"}]',
  '[{"label":"official","url":"https://example.test/work/1"},{"label":"leak","url":"file:///etc/passwd"}]',
  551001,8.7,?
);
INSERT INTO series_metadata(series_id,title,summary,updated_at) VALUES
  ('s_union','联合库虚拟作品','不应被导出',?);

INSERT INTO book_metadata(book_id,title,number,number_sort,custom_cover_path,updated_at) VALUES
  ('b_a1','第一卷 启程','1',1,'custom_a1.png',?);

INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('b_a2','v1','thumb_a2.png','image/png',16,24,100,?,?);

INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
  ('admin','b_a1','s_scraped',14,0,?);
`,
		comicsRoot, now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now, now,
		now,
		now,
		now,
		now, now,
		now,
	); err != nil {
		t.Fatal(err)
	}

	// Physically delete ALL comic archives from disk BEFORE exporting!
	if err := os.RemoveAll(comicsRoot); err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(t.TempDir(), "share-export.sqlite")
	stats, err := manager.ExportLibraryToSQLite(ctx, outPath, LibraryExportOptions{
		CoverMode:              ExportCoverModeAll,
		IncludeReadingProgress: false,
	})
	if err != nil {
		t.Fatalf("ExportLibraryToSQLite(share): %v", err)
	}
	if stats.SeriesCount != 1 || stats.BookCount != 2 || stats.CoverCount != 3 || stats.ProgressCount != 0 || stats.SkippedBlankCount != 1 {
		t.Fatalf("unexpected share stats: %+v", stats)
	}

	db, err := openReadOnlySQLite(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Verify schema & absence of book_progress table in share mode.
	tables, err := listSQLiteTables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if tables["book_progress"] {
		t.Fatal("share mode must physically omit book_progress table")
	}
	var schemaVal, progressVal string
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema'`).Scan(&schemaVal); err != nil || schemaVal != SchemaMangaAlphaMetaV2 {
		t.Fatalf("meta.schema = %q (err=%v), want %q", schemaVal, err, SchemaMangaAlphaMetaV2)
	}
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='include_reading_progress'`).Scan(&progressVal); err != nil || progressVal != "0" {
		t.Fatalf("meta.include_reading_progress = %q (err=%v), want 0", progressVal, err)
	}

	// Verify entry fields, sanitized links, and exact disk-cached covers.
	var origName, title, linksJSON, coverURL string
	var seriesBlob []byte
	if err := db.QueryRowContext(ctx, `SELECT orig_name, title, links_json, cover_url, cover_blob FROM entries`).Scan(&origName, &title, &linksJSON, &coverURL, &seriesBlob); err != nil {
		t.Fatal(err)
	}
	if origName != "OrigFolder_StarGate" || title != "星辰之门" || coverURL != "" {
		t.Fatalf("unexpected entry row: orig=%q title=%q coverURL=%q", origName, title, coverURL)
	}
	if !bytes.Equal(seriesBlob, seriesBgmCover) {
		t.Fatalf("series cover blob mismatch: got %d bytes, want %d", len(seriesBlob), len(seriesBgmCover))
	}
	var parsedLinks []OpenLink
	if err := json.Unmarshal([]byte(linksJSON), &parsedLinks); err != nil || len(parsedLinks) != 1 || parsedLinks[0].URL != "https://example.test/work/1" {
		t.Fatalf("unexpected sanitized links: %s (err=%v)", linksJSON, err)
	}

	// Verify both book covers were exported from disk cache.
	bRows, err := db.QueryContext(ctx, `SELECT file_name, cover_blob FROM books ORDER BY rowid ASC`)
	if err != nil {
		t.Fatal(err)
	}
	var gotBlobs [][]byte
	for bRows.Next() {
		var fn string
		var blob []byte
		if err := bRows.Scan(&fn, &blob); err != nil {
			t.Fatal(err)
		}
		gotBlobs = append(gotBlobs, blob)
	}
	bRows.Close()
	if len(gotBlobs) != 2 || !bytes.Equal(gotBlobs[0], bookCustomCover) || !bytes.Equal(gotBlobs[1], bookThumbCover) {
		t.Fatalf("unexpected book cover blobs: count=%d", len(gotBlobs))
	}

	// Privacy scan across EVERY text value in meta, entries, and books.
	forbiddenSubstrings := []string{
		"PrivateUserMangaRoot",
		comicsRoot,
		dataDir,
		"987654321012345",
		"pc_secret_",
		"file://",
		"/etc/passwd",
		"UnionVirtualSeries",
		"BlankUnscrapedFolder",
	}
	scanTable := func(query string) {
		t.Helper()
		rows, err := db.QueryContext(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				var s string
				switch x := v.(type) {
				case string:
					s = x
				case []byte:
					if cols[i] == "cover_blob" {
						continue
					}
					s = string(x)
				default:
					continue
				}
				for _, bad := range forbiddenSubstrings {
					if bad != "" && strings.Contains(s, bad) {
						t.Fatalf("privacy leak in column %s: found %q inside %q", cols[i], bad, s)
					}
				}
			}
		}
	}
	scanTable(`SELECT * FROM meta`)
	scanTable(`SELECT * FROM entries`)
	scanTable(`SELECT * FROM books`)

	// Verify series_only and none cover modes.
	seriesOnlyPath := filepath.Join(t.TempDir(), "series-only.sqlite")
	soStats, err := manager.ExportLibraryToSQLite(ctx, seriesOnlyPath, LibraryExportOptions{
		CoverMode: ExportCoverModeSeriesOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if soStats.CoverCount != 1 {
		t.Fatalf("series_only CoverCount = %d, want 1", soStats.CoverCount)
	}
	nonePath := filepath.Join(t.TempDir(), "no-covers.sqlite")
	noneStats, err := manager.ExportLibraryToSQLite(ctx, nonePath, LibraryExportOptions{
		CoverMode: ExportCoverModeNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if noneStats.CoverCount != 0 {
		t.Fatalf("none CoverCount = %d, want 0", noneStats.CoverCount)
	}
}

func TestConvertLibraryToSourceMigrationRestoreAcrossRenameAndProgressMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, manager, dataDir := newTestManager(t, ManagerOptions{})

	// Seed pre-cached covers on disk (zero .cbz files even exist on disk!).
	seriesCover := makeExportTestJPEG(t, 25, 110, 220)
	vol1Cover := makeExportTestPNG(t, 220, 120, 30)
	vol2Cover := makeExportTestPNG(t, 120, 40, 200)
	if err := os.MkdirAll(filepath.Join(dataDir, "thumbnails", "bangumi"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "thumbnails", "bangumi", "bgm_882001.jpg"), seriesCover, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "book-covers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-covers", "cobalt_v1.png"), vol1Cover, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "book-thumbnails"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "book-thumbnails", "cobalt_v2.png"), vol2Cover, 0o600); err != nil {
		t.Fatal(err)
	}

	tOld := "2026-06-01T12:00:00Z"
	tNewer := "2026-09-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_old','Old Physical Library','root_old','local','/nonexistent/old',1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_old','lib_old','cid_old','OldDir_CobaltChronicle','OldDir_CobaltChronicle',2,?,?,'scan_old');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_old1','s_old','lib_old','f_old1','cid_old','[苍空汉化] 钴蓝编年史_Vol01_特别版.cbz',1000,'',1,?,?,'scan_old'),
  ('b_old2','s_old','lib_old','f_old2','cid_old','[苍空汉化] 钴蓝编年史_Vol02_特别版.cbz',1000,'',2,?,?,'scan_old');

INSERT INTO series_metadata(
  series_id,title,summary,status,publisher,language,tags_json,genres_json,authors_json,
  alternate_titles_json,bgm_subject_id,bgm_score,updated_at
) VALUES (
  's_old','钴蓝编年史','迁移测试完整简介','ENDED','青空书局','zh',
  '["奇幻","冒险"]','["青年漫画"]',
  '[{"name":"佐藤合成","role":"writer"}]',
  '[{"label":"en","title":"Cobalt Chronicle"}]',
  882001,9.1,?
);

INSERT INTO book_metadata(book_id,title,number,number_sort,custom_cover_path,updated_at) VALUES
  ('b_old1','第1卷 启示','1',1,'cobalt_v1.png',?);

INSERT INTO book_thumbnails(book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('b_old2','v1','cobalt_v2.png','image/png',16,24,100,?,?);

INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
  ('admin','b_old1','s_old',42,1,?),
  ('admin','b_old2','s_old',18,0,?);
`,
		tOld, tOld,
		tOld, tOld,
		tOld, tOld,
		tOld, tOld,
		tOld,
		tOld,
		tOld, tOld,
		tOld,
		tOld,
	); err != nil {
		t.Fatal(err)
	}

	// Step 1: One-click convert into local offline source with PinToTop=true and IncludeReadingProgress=true.
	conv, err := manager.ConvertLibraryToSource(ctx, ConvertLibrarySourceOptions{
		LibraryExportOptions: LibraryExportOptions{
			CoverMode:              ExportCoverModeAll,
			IncludeReadingProgress: true,
			ProgressUserID:         database.PrimaryAdminUserID,
		},
		SourceName: "迁移离线快照源",
		PinToTop:   true,
	})
	if err != nil {
		t.Fatalf("ConvertLibraryToSource: %v", err)
	}
	if !conv.PinnedToTop || conv.SeriesCount != 1 || conv.BookCount != 2 || conv.CoverCount != 3 || conv.ProgressCount != 2 {
		t.Fatalf("unexpected convert result: %+v", conv)
	}

	// Verify #1 priority in both global default chain and existing library chain without clobbering Bangumi.
	defChain, err := store.GetDefaultMetadataChain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(defChain) < 2 || defChain[0] != conv.SourceID || defChain[1] != "bangumi" {
		t.Fatalf("default chain = %v, want [%s bangumi ...]", defChain, conv.SourceID)
	}
	oldChain, err := store.ListLibraryMetadataSources(ctx, "lib_old")
	if err != nil {
		t.Fatal(err)
	}
	if len(oldChain) < 2 || oldChain[0].SourceID != conv.SourceID || oldChain[1].SourceID != "bangumi" {
		t.Fatalf("lib_old chain = %+v, want [%s bangumi ...]", oldChain, conv.SourceID)
	}

	// Step 2: Simulate reorganizing into a BRAND-NEW library with a completely renamed folder
	// (zero explicit per-library chain -> inherits pinned default chain automatically!).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_new','New Reorganized Library','root_new','local','/nonexistent/new_drive',1,?,?);

INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_moved','lib_new','cid_moved','TotallyRenamedFolder_XYZ999','Archive2026/TotallyRenamedFolder_XYZ999',2,?,?,'scan_new');

INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_new1','s_moved','lib_new','f_new1','cid_moved','[苍空汉化] 钴蓝编年史_Vol01_特别版.cbz',1000,'',1,?,?,'scan_new'),
  ('b_new2','s_moved','lib_new','f_new2','cid_moved','[苍空汉化] 钴蓝编年史_Vol02_特别版.cbz',1000,'',2,?,?,'scan_new');

-- Pre-seed NEWER reading progress on b_new2 to verify older exported progress never rolls it back!
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,updated_at) VALUES
  ('admin','b_new2','s_moved',77,0,?);
`,
		tNewer, tNewer,
		tNewer, tNewer,
		tNewer, tNewer,
		tNewer, tNewer,
		tNewer,
	); err != nil {
		t.Fatal(err)
	}

	// Run offline multi-scrape on the brand-new library (with caller user context).
	scrapeCtx := database.WithUserID(ctx, database.PrimaryAdminUserID)
	run, err := manager.StartMultiScrape(scrapeCtx, "lib_new", "force", false)
	if err != nil {
		t.Fatalf("StartMultiScrape: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		cur, err := manager.ScrapeRunByID(ctx, run.ID)
		if err != nil {
			t.Fatalf("ScrapeRunByID: %v", err)
		}
		if cur.Status == "success" {
			break
		}
		if cur.Status == "failed" || cur.Status == "canceled" {
			t.Fatalf("scrape run ended unexpectedly: %+v", cur)
		}
		if time.Now().After(deadline) {
			t.Fatalf("scrape run timed out: %+v", cur)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify metadata restored despite completely renamed folder (matched via distinctive filename keys!).
	var gotTitle, gotSummary, gotExtSrc, gotAuthors, gotTags string
	if err := store.DB().QueryRowContext(ctx, `
SELECT title, summary, ext_source_id, authors_json, tags_json
FROM series_metadata WHERE series_id='s_moved'`).Scan(&gotTitle, &gotSummary, &gotExtSrc, &gotAuthors, &gotTags); err != nil {
		t.Fatalf("query restored series_metadata: %v", err)
	}
	if gotTitle != "钴蓝编年史" || gotSummary != "迁移测试完整简介" || gotExtSrc != conv.SourceID {
		t.Fatalf("restored metadata mismatch: title=%q summary=%q extSrc=%q (want %q)", gotTitle, gotSummary, gotExtSrc, conv.SourceID)
	}
	if !strings.Contains(gotAuthors, "佐藤合成") || !strings.Contains(gotTags, "奇幻") {
		t.Fatalf("restored authors/tags mismatch: authors=%s tags=%s", gotAuthors, gotTags)
	}

	// Verify series cover & both book covers were imported as imported_file and match original bytes.
	var seriesCoverRef string
	if err := store.DB().QueryRowContext(ctx, `
SELECT cover_ref FROM series_cover_candidates
WHERE series_id='s_moved' AND cover_kind=?`, database.CoverKindImportedFile).Scan(&seriesCoverRef); err != nil {
		t.Fatalf("missing imported series cover candidate: %v", err)
	}
	gotSeriesBytes, _, err := importedcover.Read(filepath.Join(dataDir, "imported-covers"), seriesCoverRef)
	if err != nil || !bytes.Equal(gotSeriesBytes, seriesCover) {
		t.Fatalf("restored series cover mismatch: err=%v len=%d want=%d", err, len(gotSeriesBytes), len(seriesCover))
	}

	var b1CoverRef, b2CoverRef string
	if err := store.DB().QueryRowContext(ctx, `
SELECT cover_ref FROM book_cover_candidates
WHERE book_id='b_new1' AND cover_kind=?`, database.CoverKindImportedFile).Scan(&b1CoverRef); err != nil {
		t.Fatalf("missing imported book 1 cover candidate: %v", err)
	}
	if err := store.DB().QueryRowContext(ctx, `
SELECT cover_ref FROM book_cover_candidates
WHERE book_id='b_new2' AND cover_kind=?`, database.CoverKindImportedFile).Scan(&b2CoverRef); err != nil {
		t.Fatalf("missing imported book 2 cover candidate: %v", err)
	}
	gotB1Bytes, _, err := importedcover.Read(filepath.Join(dataDir, "imported-covers"), b1CoverRef)
	if err != nil || !bytes.Equal(gotB1Bytes, vol1Cover) {
		t.Fatalf("restored book 1 cover mismatch: err=%v", err)
	}
	gotB2Bytes, _, err := importedcover.Read(filepath.Join(dataDir, "imported-covers"), b2CoverRef)
	if err != nil || !bytes.Equal(gotB2Bytes, vol2Cover) {
		t.Fatalf("restored book 2 cover mismatch: err=%v", err)
	}

	// Verify reading progress restoration + anti-rollback:
	// b_new1 had no progress -> restored to page 42, completed=1.
	// b_new2 had newer progress (page 77 @ 2026-09-01) -> preserved at page 77, completed=0!
	var p1Page, p1Comp, p2Page, p2Comp int
	if err := store.DB().QueryRowContext(ctx, `SELECT page, completed FROM book_read_progress WHERE user_id='admin' AND book_id='b_new1'`).Scan(&p1Page, &p1Comp); err != nil {
		t.Fatalf("missing restored progress for b_new1: %v", err)
	}
	if p1Page != 42 || p1Comp != 1 {
		t.Fatalf("b_new1 progress = (page=%d, completed=%d), want (42, 1)", p1Page, p1Comp)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT page, completed FROM book_read_progress WHERE user_id='admin' AND book_id='b_new2'`).Scan(&p2Page, &p2Comp); err != nil {
		t.Fatalf("query progress for b_new2: %v", err)
	}
	if p2Page != 77 || p2Comp != 0 {
		t.Fatalf("b_new2 newer progress was overwritten! got (page=%d, completed=%d), want (77, 0)", p2Page, p2Comp)
	}
}
