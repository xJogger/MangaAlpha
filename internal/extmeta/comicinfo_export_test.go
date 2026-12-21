package extmeta

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestBuildComicInfoXMLRoundTripAndEscaping(t *testing.T) {
	t.Parallel()

	count13 := 13
	age15 := 15
	input := ComicInfoBuildInput{
		Series:          `Star & Moon <Chronicle> "Special" 'Ed'`,
		SeriesSort:      "Star & Moon, The",
		LocalizedSeries: "星月物语 <特别篇>",
		Title:           "Vol. 03.5: Light & Shadow",
		Number:          "03.5",
		Volume:          "3",
		Count:           &count13,
		Summary:         "Line 1: A < B & C > D \"quoted\" 'single'\x00\x0b\nLine 2: 合成简介",
		Publisher:       "星辰 & 出版社",
		LanguageISO:     "zh",
		ReleaseDate:     "2020-12-18",
		Authors: []database.Author{
			{Name: "作者甲", Role: "writer"},
			{Name: "画师乙", Role: "penciller"},
			{Name: "描线丙", Role: "inker"},
			{Name: "上色丁", Role: "colorist"},
			{Name: "嵌字戊", Role: "letterer"},
			{Name: "封面己", Role: "cover"},
			{Name: "编辑庚", Role: "editor"},
			{Name: "译者辛", Role: "translator"},
		},
		Genres: []string{"科幻", "冒险 & 奇幻"},
		Tags:   []string{"魔法", "A<B"},
		Links: []database.Link{
			{Label: "Bangumi", URL: "https://bgm.tv/subject/305025"},
			{Label: "Unsafe", URL: "javascript:alert(1)"},
			{Label: "LocalFile", URL: "file:///etc/passwd"},
			{Label: "AniList", URL: "https://anilist.co/manga/118586/"},
		},
		AgeRating:        &age15,
		IsNSFW:           false,
		ReadingDirection: "RIGHT_TO_LEFT",
		ISBN:             "978-4098502851",
		SeriesGroup:      "Sunday Comics",
		StoryArc:         "Arc <1> & Beyond",
		StoryArcNumber:   "2",
		PageCount:        192,
	}

	raw, err := BuildComicInfoXML(input)
	if err != nil {
		t.Fatalf("BuildComicInfoXML: %v", err)
	}
	xmlText := string(raw)
	if !strings.HasPrefix(xmlText, `<?xml version="1.0" encoding="utf-8"?>`) {
		t.Fatalf("missing utf-8 XML declaration: %q", xmlText[:min(80, len(xmlText))])
	}
	if strings.Contains(xmlText, "javascript:") || strings.Contains(xmlText, "file://") {
		t.Fatalf("unsafe link leaked into ComicInfo.xml:\n%s", xmlText)
	}
	if !strings.Contains(xmlText, "<PageCount>192</PageCount>") {
		t.Fatalf("missing PageCount element:\n%s", xmlText)
	}

	parsed, err := ParseComicInfoXML(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseComicInfoXML round-trip failed: %v\nXML:\n%s", err, xmlText)
	}
	if parsed.Series != input.Series || parsed.SeriesSort != input.SeriesSort || parsed.LocalizedSeries != input.LocalizedSeries {
		t.Fatalf("series round-trip mismatch: got %+v", parsed)
	}
	if parsed.Title != input.Title || parsed.Number != input.Number || parsed.Volume != input.Volume {
		t.Fatalf("title/number/volume mismatch: got %+v", parsed)
	}
	if parsed.NumberSort == nil || *parsed.NumberSort != 3.5 || parsed.Count == nil || *parsed.Count != 13 {
		t.Fatalf("numberSort/count mismatch: sort=%v count=%v", parsed.NumberSort, parsed.Count)
	}
	wantSummary := "Line 1: A < B & C > D \"quoted\" 'single'\nLine 2: 合成简介"
	if parsed.Summary != wantSummary {
		t.Fatalf("summary mismatch: got %q want %q", parsed.Summary, wantSummary)
	}
	if parsed.Publisher != input.Publisher || parsed.LanguageISO != input.LanguageISO || parsed.ReleaseDate != "2020-12-18" {
		t.Fatalf("publisher/lang/date mismatch: %+v", parsed)
	}
	if parsed.ReadingDirection != "RIGHT_TO_LEFT" {
		t.Fatalf("ReadingDirection = %q, want RIGHT_TO_LEFT", parsed.ReadingDirection)
	}
	if parsed.AgeRating != "MA15+" || parsed.AgeRatingInt == nil || *parsed.AgeRatingInt != 15 || parsed.IsNSFW {
		t.Fatalf("AgeRating round-trip mismatch: %+v", parsed)
	}
	if parsed.ISBN != input.ISBN || parsed.SeriesGroup != input.SeriesGroup || parsed.StoryArc != input.StoryArc || parsed.StoryArcNumber != input.StoryArcNumber {
		t.Fatalf("ISBN/arc/group mismatch: %+v", parsed)
	}
	if len(parsed.DetailedAuthors) != 8 || len(parsed.Genres) != 2 || len(parsed.Tags) != 2 || len(parsed.Links) != 2 {
		t.Fatalf("collections round-trip mismatch: authors=%d genres=%v tags=%v links=%v",
			len(parsed.DetailedAuthors), parsed.Genres, parsed.Tags, parsed.Links)
	}

	// Verify all 4 ReadingDirections + NSFW AgeRating + partial dates round-trip losslessly.
	for _, dir := range []string{"RIGHT_TO_LEFT", "LEFT_TO_RIGHT", "VERTICAL", "WEBTOON"} {
		b, err := BuildComicInfoXML(ComicInfoBuildInput{
			Series:           "Dir Test",
			ReadingDirection: dir,
			IsNSFW:           true,
			ReleaseDate:      "2024-05",
		})
		if err != nil {
			t.Fatalf("BuildComicInfoXML(%s): %v", dir, err)
		}
		p, err := ParseComicInfoXML(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("ParseComicInfoXML(%s): %v", dir, err)
		}
		if p.ReadingDirection != dir {
			t.Errorf("ReadingDirection %q round-tripped to %q\n%s", dir, p.ReadingDirection, string(b))
		}
		if !p.IsNSFW || p.AgeRating != "Adults Only 18+" || p.AgeRatingInt == nil || *p.AgeRatingInt != 18 {
			t.Errorf("NSFW AgeRating round-trip mismatch: %+v", p)
		}
		if p.ReleaseDate != "2024-05" {
			t.Errorf("partial ReleaseDate got %q want 2024-05", p.ReleaseDate)
		}
	}
}

func TestExportComicInfoZipScopesDedupSanitizationRoundTripAndZeroUnpack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _, _ := newTestManager(t, ManagerOptions{})

	// Create fake comic archive files on disk, seed DB, then DELETE the entire folder before export
	// so any attempted archive read would fail and prove 0 archive opens.
	comicsRoot := filepath.Join(t.TempDir(), "TestComicsRoot")
	if err := os.MkdirAll(filepath.Join(comicsRoot, "ManualSeries"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(comicsRoot, "ManualSeries", "01.cbz"), []byte("corrupt-not-zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(comicsRoot, "ManualSeries", "01.zip"), []byte("corrupt-not-zip"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := "2026-07-06T09:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id, name, root_cid, provider_type, root_path, enabled, created_at, updated_at) VALUES
  ('lib_norm', '正常物理库',       'root_norm',  'local', ?, 1, ?, ?),
  ('lib_evil', '../../etc/passwd', 'root_evil',  'local', '/nonexistent/evil', 1, ?, ?),
  ('lib_u',    '虚拟联合库',       'union:lib_u','union', '', 1, ?, ?)`,
		comicsRoot, now, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed libraries: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
  ('s_auto',   'lib_norm', 'c_auto',   'AutoSeries',   '分类/自动刮削作品', 2, ?, ?, 'scan1'),
  ('s_manual', 'lib_norm', 'c_manual', 'ManualSeries', '分类/人工绑定作品', 2, ?, ?, 'scan1'),
  ('s_agent',  'lib_norm', 'c_agent',  'AgentSeries',  'Agent作品',         1, ?, ?, 'scan1'),
  ('s_blank',  'lib_norm', 'c_blank',  'BlankSeries',  '空白未刮削',         1, ?, ?, 'scan1'),
  ('s_evil',   'lib_evil', 'c_evil',   'EvilSeries',   '../../etc/passwd/CON/Bad:Dir<1>', 1, ?, ?, 'scan1'),
  ('s_union',  'lib_u',    'union:su', 'UnionSeries',  '联合虚影',          1, ?, ?, 'scan1')`,
		now, now, now, now, now, now, now, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id) VALUES
  ('b_auto_1',   's_auto',   'lib_norm', 'f_a1', 'c_auto',   'Auto 01.cbz', 1000, '', 1, ?, ?, 'scan1'),
  ('b_auto_2',   's_auto',   'lib_norm', 'f_a2', 'c_auto',   'Auto 02.cbz', 1000, '', 2, ?, ?, 'scan1'),
  ('b_man_cbz',  's_manual', 'lib_norm', 'f_m1', 'c_manual', '01.cbz',      2000, '', 1, ?, ?, 'scan1'),
  ('b_man_zip',  's_manual', 'lib_norm', 'f_m2', 'c_manual', '01.zip',      2000, '', 1, ?, ?, 'scan1'),
  ('b_agent_1',  's_agent',  'lib_norm', 'f_g1', 'c_agent',  'Vol & <01>.cbz', 1500, '', 1, ?, ?, 'scan1'),
  ('b_blank_1',  's_blank',  'lib_norm', 'f_bl', 'c_blank',  'Blank 01.cbz', 500, '', 1, ?, ?, 'scan1'),
  ('b_evil_1',   's_evil',   'lib_evil', 'f_ev', 'c_evil',   '../../evil<vol>.cbz', 800, '', 1, ?, ?, 'scan1'),
  ('b_union_1',  's_union',  'lib_u',    'f_un', 'union:su', 'Union 01.cbz', 800, '', 1, ?, ?, 'scan1')`,
		now, now, now, now, now, now, now, now, now, now, now, now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed books: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id, version, page_count, index_json, created_at, updated_at) VALUES
  ('b_man_cbz', 'v1', 210, '[]', ?, ?)`, now, now,
	); err != nil {
		t.Fatalf("seed zip_indexes: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(
  series_id, bgm_subject_id, scrape_status, match_origin, title, summary, publisher,
  language, reading_direction, age_rating, is_nsfw, total_book_count, release_date,
  genres_json, tags_json, authors_json, links_json,
  title_lock, summary_lock, updated_at
) VALUES
  ('s_auto',   10010, 'matched', 'auto',   '自动刮削作品', '自动简介', '自动社', 'ja', 'RIGHT_TO_LEFT', 13, 0, 2, '2021-01-02',
   '["冒险"]', '["奇幻"]', '[{"name":"自动作者","role":"writer"}]', '[]', 0, 0, ?),
  ('s_manual', 20020, 'matched', 'manual', '人工锁定作品', '人工校对简介', '星辰社', 'zh', 'WEBTOON', 18, 1, 2, '2022-06-15',
   '["成人"]', '["精选"]', '[{"name":"作者A","role":"writer"},{"name":"画师B","role":"penciller"}]',
   '[{"label":"Ref","url":"https://example.test/manual"}]', 1, 0, ?),
  ('s_agent',  30030, 'matched', 'agent',  'Agent & <Special> Title', 'A < B & C > D', 'Pub & Co', 'zh', 'VERTICAL', 10, 0, 1, '2023-03',
   '["日常"]', '["标签&1"]', '[{"name":"Agent & Author","role":"writer"}]', '[]', 0, 0, ?),
  ('s_evil',   NULL,  'none',    '',       '路径穿越测试', '手工锁定简介', '测试社', 'zh', 'LEFT_TO_RIGHT', 0, 0, 1, '2024',
   '[]', '[]', '[{"name":"安全作者","role":"writer"}]', '[]', 0, 1, ?),
  ('s_union',  40040, 'matched', 'manual', '不应导出联合作品', '联合简介', '联合社', 'zh', 'RIGHT_TO_LEFT', 0, 0, 1, '2025-01-01',
   '[]', '[]', '[]', '[]', 1, 1, ?)`,
		now, now, now, now, now,
	); err != nil {
		t.Fatalf("seed series_metadata: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id, title, summary, number, number_sort, title_lock, explicit_empty, updated_at) VALUES
  ('b_auto_2', '第二卷 手改标题', '单卷手改简介', '2', 2, 1, 1, ?)`, now,
	); err != nil {
		t.Fatalf("seed book_metadata: %v", err)
	}

	// Physically delete ALL source archive files before running export.
	if err := os.RemoveAll(comicsRoot); err != nil {
		t.Fatal(err)
	}

	var catalogBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogBefore); err != nil {
		t.Fatal(err)
	}

	readZipAndVerify := func(scope string) (map[string][]byte, ComicInfoManifest) {
		t.Helper()
		var buf bytes.Buffer
		stats, err := ExportComicInfoZip(ctx, store, &buf, ComicInfoExportOptions{
			Scope:   scope,
			TempDir: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("ExportComicInfoZip(%s): %v", scope, err)
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatalf("zip.NewReader(%s): %v", scope, err)
		}
		files := make(map[string][]byte, len(zr.File))
		for _, f := range zr.File {
			// Strict path-traversal & Windows-illegal character check on EVERY zip entry!
			if strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, `\`) || strings.Contains(f.Name, "..") {
				t.Fatalf("unsafe zip entry path: %q", f.Name)
			}
			for _, seg := range strings.Split(f.Name, "/") {
				if strings.ContainsAny(seg, `:*?"<>|`) {
					t.Fatalf("illegal Windows char in zip entry %q (seg=%q)", f.Name, seg)
				}
				if strings.EqualFold(seg, "CON") {
					t.Fatalf("unprotected Windows reserved device segment in %q", f.Name)
				}
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open zip entry %q: %v", f.Name, err)
			}
			data, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read zip entry %q: %v", f.Name, err)
			}
			if _, dup := files[f.Name]; dup {
				t.Fatalf("duplicate zip entry %q", f.Name)
			}
			files[f.Name] = data
		}

		rawManifest, ok := files["manifest.json"]
		if !ok {
			t.Fatalf("missing root manifest.json in ZIP (%s)", scope)
		}
		var manifest ComicInfoManifest
		if err := json.Unmarshal(rawManifest, &manifest); err != nil {
			t.Fatalf("invalid manifest.json: %v\n%s", err, string(rawManifest))
		}
		if manifest.TotalXMLFiles != stats.TotalXMLFiles || manifest.TotalXMLFiles != len(manifest.Entries) {
			t.Fatalf("manifest count mismatch: stats=%d manifest=%d entries=%d",
				stats.TotalXMLFiles, manifest.TotalXMLFiles, len(manifest.Entries))
		}
		if manifest.TotalXMLFiles != len(files)-1 {
			t.Fatalf("zip xml count (%d) != manifest totalXmlFiles (%d)", len(files)-1, manifest.TotalXMLFiles)
		}
		// Feed EVERY single exported ComicInfo.xml back into ParseComicInfoXML!
		for _, entry := range manifest.Entries {
			xmlData, ok := files[entry.ZipPath]
			if !ok {
				t.Fatalf("manifest entry zipPath %q missing from ZIP", entry.ZipPath)
			}
			if !strings.HasSuffix(entry.ZipPath, "/ComicInfo.xml") {
				t.Fatalf("unexpected zipPath suffix: %q", entry.ZipPath)
			}
			parsed, err := ParseComicInfoXML(bytes.NewReader(xmlData))
			if err != nil {
				t.Fatalf("ParseComicInfoXML failed for %q: %v\n%s", entry.ZipPath, err, string(xmlData))
			}
			if parsed.Series == "" || parsed.Title == "" {
				t.Fatalf("empty Series/Title after round-trip for %q: %+v", entry.ZipPath, parsed)
			}
		}
		return files, manifest
	}

	// 1. Default scope ("": normalizes to "edited_only")
	editedFiles, editedManifest := readZipAndVerify("")
	if editedManifest.Scope != ComicInfoScopeEditedOnly {
		t.Fatalf("default scope = %q, want %q", editedManifest.Scope, ComicInfoScopeEditedOnly)
	}
	// Expected 5 books: b_auto_2 (book-edited), b_man_cbz, b_man_zip, b_agent_1, b_evil_1.
	// Excluded: b_auto_1 (untouched auto-scraped), b_blank_1 (blank), b_union_1 (virtual union).
	if editedManifest.TotalXMLFiles != 5 {
		t.Fatalf("edited_only TotalXMLFiles = %d, want 5; entries=%+v", editedManifest.TotalXMLFiles, editedManifest.Entries)
	}
	byBookID := make(map[string]ComicInfoManifestEntry, len(editedManifest.Entries))
	for _, e := range editedManifest.Entries {
		byBookID[e.BookID] = e
	}
	for _, excluded := range []string{"b_auto_1", "b_blank_1", "b_union_1"} {
		if _, found := byBookID[excluded]; found {
			t.Fatalf("book %q must be excluded in edited_only mode", excluded)
		}
	}

	// Verify same-dir same-stem different-extension deduplication: "01 (cbz)" and "01 (zip)".
	cbzEntry, ok1 := byBookID["b_man_cbz"]
	zipEntry, ok2 := byBookID["b_man_zip"]
	if !ok1 || !ok2 {
		t.Fatalf("expected both b_man_cbz and b_man_zip in edited_only export: %+v", byBookID)
	}
	if cbzEntry.ZipPath != "正常物理库/分类/人工绑定作品/01 (cbz)/ComicInfo.xml" {
		t.Fatalf("unexpected cbz zipPath: %q", cbzEntry.ZipPath)
	}
	if zipEntry.ZipPath != "正常物理库/分类/人工绑定作品/01 (zip)/ComicInfo.xml" {
		t.Fatalf("unexpected zip zipPath: %q", zipEntry.ZipPath)
	}
	// Verify PageCount & NSFW & WEBTOON round-trip on b_man_cbz.
	if !strings.Contains(string(editedFiles[cbzEntry.ZipPath]), "<PageCount>210</PageCount>") {
		t.Fatalf("expected PageCount=210 in b_man_cbz ComicInfo.xml:\n%s", string(editedFiles[cbzEntry.ZipPath]))
	}
	manParsed, err := ParseComicInfoXML(bytes.NewReader(editedFiles[cbzEntry.ZipPath]))
	if err != nil {
		t.Fatal(err)
	}
	if !manParsed.IsNSFW || manParsed.AgeRating != "Adults Only 18+" || manParsed.ReadingDirection != "WEBTOON" || manParsed.ExternalID != "20020" {
		t.Fatalf("manual series round-trip mismatch: %+v", manParsed)
	}

	// Verify XML special chars on b_agent_1 round-trip cleanly.
	agentEntry := byBookID["b_agent_1"]
	agentParsed, err := ParseComicInfoXML(bytes.NewReader(editedFiles[agentEntry.ZipPath]))
	if err != nil {
		t.Fatal(err)
	}
	if agentParsed.Series != "Agent & <Special> Title" || agentParsed.Summary != "A < B & C > D" || agentParsed.ReadingDirection != "VERTICAL" {
		t.Fatalf("agent special-char round-trip mismatch: %+v", agentParsed)
	}

	// Verify evil traversal library/path/book was safely sanitized.
	evilEntry := byBookID["b_evil_1"]
	if evilEntry.ZipPath != "etc_passwd/etc/passwd/CON_/Bad_Dir_1/evil_vol/ComicInfo.xml" {
		t.Fatalf("unexpected sanitized evil zipPath: %q", evilEntry.ZipPath)
	}

	// 2. Scope = "all_scraped": now includes b_auto_1 as well (total = 6), still excludes b_blank_1 and b_union_1!
	_, allManifest := readZipAndVerify(ComicInfoScopeAllScraped)
	if allManifest.Scope != ComicInfoScopeAllScraped || allManifest.TotalXMLFiles != 6 {
		t.Fatalf("all_scraped manifest = %d (scope=%q), want 6", allManifest.TotalXMLFiles, allManifest.Scope)
	}
	foundAuto1 := false
	for _, e := range allManifest.Entries {
		if e.BookID == "b_auto_1" {
			foundAuto1 = true
		}
		if e.BookID == "b_blank_1" || e.BookID == "b_union_1" {
			t.Fatalf("book %q must remain excluded in all_scraped mode", e.BookID)
		}
	}
	if !foundAuto1 {
		t.Fatal("expected b_auto_1 to be included in all_scraped mode")
	}

	// Verify shelf_revision.catalog did not change (+0).
	var catalogAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogAfter); err != nil {
		t.Fatal(err)
	}
	if catalogAfter != catalogBefore {
		t.Fatalf("shelf_revision.catalog bumped from %d to %d, want +0", catalogBefore, catalogAfter)
	}
}

type failingAfterNWriter struct {
	buf       bytes.Buffer
	failAfter int
	err       error
}

func (f *failingAfterNWriter) Write(p []byte) (int, error) {
	if f.buf.Len() >= f.failAfter {
		return 0, f.err
	}
	remain := f.failAfter - f.buf.Len()
	if len(p) > remain {
		_, _ = f.buf.Write(p[:remain])
		return remain, f.err
	}
	return f.buf.Write(p)
}

func TestStreamingZipWriterZIP64Over65535EntriesAndCleanTemp(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	outPath := filepath.Join(t.TempDir(), "zip64-entries.zip")
	outFile, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}

	zw, err := newStreamingZipWriter(outFile, tmpDir)
	if err != nil {
		_ = outFile.Close()
		t.Fatal(err)
	}
	defer zw.Abort()

	const totalEntries = 65540
	modTime := time.Date(2026, 12, 21, 12, 30, 0, 0, time.UTC)
	payload := []byte("<ComicInfo><Title>测试</Title></ComicInfo>")
	for i := 0; i < totalEntries; i++ {
		name := fmt.Sprintf("物理库/系列_%05d/ComicInfo.xml", i)
		if err := zw.WriteBytes(name, modTime, payload); err != nil {
			_ = outFile.Close()
			t.Fatalf("WriteBytes(%d): %v", i, err)
		}
	}
	manifestBody := []byte(`{"scope":"all_scraped","totalXmlFiles":65540,"entries":[]}`)
	if err := zw.WriteStream("manifest.json", modTime, uint64(len(manifestBody)), func(w io.Writer) error {
		_, err := w.Write(manifestBody)
		return err
	}); err != nil {
		_ = outFile.Close()
		t.Fatalf("WriteStream(manifest.json): %v", err)
	}
	if err := zw.Close(); err != nil {
		_ = outFile.Close()
		t.Fatalf("Close: %v", err)
	}
	if err := outFile.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify stdlib archive/zip reads all 65,541 ZIP64 entries losslessly.
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("zip.OpenReader(ZIP64): %v", err)
	}
	defer zr.Close()
	if len(zr.File) != totalEntries+1 {
		t.Fatalf("zip64 entry count = %d, want %d", len(zr.File), totalEntries+1)
	}
	for _, idx := range []int{0, 32768, totalEntries - 1, totalEntries} {
		f := zr.File[idx]
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %d (%q): %v", idx, f.Name, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read entry %d: %v", idx, err)
		}
		if idx == totalEntries {
			if f.Name != "manifest.json" || !bytes.Equal(got, manifestBody) {
				t.Fatalf("manifest entry mismatch: name=%q body=%q", f.Name, string(got))
			}
		} else {
			wantName := fmt.Sprintf("物理库/系列_%05d/ComicInfo.xml", idx)
			if f.Name != wantName || !bytes.Equal(got, payload) {
				t.Fatalf("entry %d mismatch: name=%q want=%q", idx, f.Name, wantName)
			}
		}
	}

	// Zero leftover CD spill temp files.
	if leftovers, _ := os.ReadDir(tmpDir); len(leftovers) != 0 {
		t.Fatalf("leftover temp files after ZIP64 Close: %v", leftovers)
	}
}

func TestExportComicInfoZipMidStreamErrorNoFakeValidEOCDAndPreflight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, _, _ := newTestManager(t, ManagerOptions{})

	now := "2026-07-06T09:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id, name, root_cid, provider_type, root_path, enabled, created_at, updated_at) VALUES
  ('lib_err', '故障测试库', 'root_err', 'local', '/nonexistent/err', 1, ?, ?);
INSERT INTO series(id, library_id, cid, name, relative_path, books_count, created_at, updated_at, seen_scan_id) VALUES
  ('s_err', 'lib_err', 'c_err', 'SeriesErr', 'SeriesErr', 400, ?, ?, 'scan1');
INSERT INTO series_metadata(series_id, bgm_subject_id, scrape_status, match_origin, title, summary, title_lock, updated_at) VALUES
  ('s_err', 99001, 'matched', 'manual', '大批量测试作品', ?, 1, ?)`,
		now, now, now, now, strings.Repeat("简介内容ABCDEFG", 40), now,
	); err != nil {
		t.Fatalf("seed series: %v", err)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO books(id, series_id, library_id, file_id, parent_cid, name, size, pick_code, number_sort, created_at, updated_at, seen_scan_id)
VALUES(?, 's_err', 'lib_err', ?, 'c_err', ?, 1024, '', ?, ?, ?, 'scan1')`,
			fmt.Sprintf("b_err_%03d", i), fmt.Sprintf("f_err_%03d", i), fmt.Sprintf("Vol %03d.cbz", i+1), i+1, now, now,
		); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seed book %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 1. Mid-stream downstream write failure must return error, omit EOCD, and clean temp files.
	tmpDir := t.TempDir()
	failErr := errors.New("simulated broken pipe")
	fw := &failingAfterNWriter{failAfter: 70 << 10, err: failErr}
	onReadyCalled := false
	_, err = ExportComicInfoZip(ctx, store, fw, ComicInfoExportOptions{
		Scope:   ComicInfoScopeEditedOnly,
		TempDir: tmpDir,
		OnReady: func() { onReadyCalled = true },
	})
	if !errors.Is(err, failErr) {
		t.Fatalf("expected failErr, got %v", err)
	}
	if !onReadyCalled {
		t.Fatal("expected OnReady to fire before streaming")
	}
	if fw.buf.Len() == 0 {
		t.Fatal("expected partial bytes written before failure")
	}
	if _, zErr := zip.NewReader(bytes.NewReader(fw.buf.Bytes()), int64(fw.buf.Len())); zErr == nil {
		t.Fatal("truncated mid-stream failure output must NOT parse as a valid ZIP archive")
	}
	if bytes.Contains(fw.buf.Bytes()[max(0, fw.buf.Len()-128):], []byte{0x50, 0x4b, 0x05, 0x06}) {
		t.Fatal("truncated mid-stream failure must NOT emit EOCD signature")
	}
	if leftovers, _ := os.ReadDir(tmpDir); len(leftovers) != 0 {
		t.Fatalf("leftover temp files after mid-stream error: %v", leftovers)
	}

	// 2. Context cancellation mid-stream also omits EOCD and cleans temp files.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	var cancelBuf bytes.Buffer
	_, cErr := ExportComicInfoZip(cancelCtx, store, &cancelBuf, ComicInfoExportOptions{
		Scope:   ComicInfoScopeEditedOnly,
		TempDir: tmpDir,
	})
	if !errors.Is(cErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", cErr)
	}
	if _, zErr := zip.NewReader(bytes.NewReader(cancelBuf.Bytes()), int64(cancelBuf.Len())); zErr == nil {
		t.Fatal("canceled export must NOT produce a valid ZIP archive")
	}
	if leftovers, _ := os.ReadDir(tmpDir); len(leftovers) != 0 {
		t.Fatalf("leftover temp files after cancel: %v", leftovers)
	}

	// 3. Preflight failure (unwritable TempDir path blocked by regular file) must fail BEFORE OnReady.
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var preflightBuf bytes.Buffer
	preflightReady := false
	_, preErr := ExportComicInfoZip(ctx, store, &preflightBuf, ComicInfoExportOptions{
		Scope:   ComicInfoScopeEditedOnly,
		TempDir: blockerFile,
		OnReady: func() { preflightReady = true },
	})
	if preErr == nil {
		t.Fatal("expected preflight error when TempDir is blocked by regular file")
	}
	if preflightReady {
		t.Fatal("OnReady must NOT be called when TempDir preflight fails")
	}
	if preflightBuf.Len() != 0 {
		t.Fatalf("expected 0 bytes written on preflight failure, got %d", preflightBuf.Len())
	}
}
