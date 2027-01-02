package httpserver

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestVirtualChaptersReaderBootOrderAndSeriesFlattenedCounts(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)

	// Parse both Case 1 (SinglePackSeries: 2 chapters) and Case 2 (MixedManga: 199 + [vc1,vc2] + 202).
	recMix := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recMix.Code != http.StatusOK {
		t.Fatalf("parse mixed pack = %d", recMix.Code)
	}
	mixChs := decodeHTTPJSONMap(t, recMix)["chapters"].([]any)
	vc1ID := mixChs[0].(map[string]any)["id"].(string)
	vc2ID := mixChs[1].(map[string]any)["id"].(string)

	recSingle := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.singlePackID+"/virtual-chapters/parse", `{}`, nil)
	if recSingle.Code != http.StatusOK {
		t.Fatalf("parse single pack = %d", recSingle.Code)
	}
	singleChs := decodeHTTPJSONMap(t, recSingle)["chapters"].([]any)
	singleVC1 := singleChs[0].(map[string]any)["id"].(string)

	// 1. Reader boot order across mixed series must be strictly contiguous 1, 2, 3, 4 (zero collision on 202.cbz!).
	bootHeader := map[string]string{"X-FK115-Reader-Boot": "1"}
	for _, tc := range []struct {
		id    string
		order float64
	}{
		{f.book199ID, 1},
		{vc1ID, 2},
		{vc2ID, 3},
		{f.book202ID, 4},
	} {
		rec := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/books/"+tc.id, "", bootHeader)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /books/%s = %d", tc.id, rec.Code)
		}
		got := decodeHTTPJSONMap(t, rec)["readerSourceOrder"]
		if got != tc.order {
			t.Fatalf("readerSourceOrder(%s) = %v, want %v", tc.id, got, tc.order)
		}
	}

	// 2. Mark 199.cbz and vc1 read in MixedManga; mark singleVC1 read in SinglePackSeries.
	if rec := f.doReq(t, f.adminKey, http.MethodPatch, "/api/v1/books/"+f.book199ID+"/read-progress", `{"completed":true}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("mark 199 read = %d", rec.Code)
	}
	if rec := f.doReq(t, f.adminKey, http.MethodPatch, "/api/v1/books/"+vc1ID+"/read-progress", `{"completed":true}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("mark vc1 read = %d", rec.Code)
	}
	if rec := f.doReq(t, f.adminKey, http.MethodPatch, "/api/v1/books/"+singleVC1+"/read-progress", `{"completed":true}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("mark singleVC1 read = %d", rec.Code)
	}

	// Case 1: GET /api/v1/series/{singleSeries} returns flattened counts (2 total, 1 read, 1 unread),
	// whereas ?collapseVirtualPacks=true and /admin/api/series/{id}/detail preserve physical count=1.
	serSingleFlat := decodeHTTPJSONMap(t, f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.singleSeries, "", nil))
	if serSingleFlat["booksCount"] != float64(2) || serSingleFlat["booksReadCount"] != float64(1) || serSingleFlat["booksUnreadCount"] != float64(1) {
		t.Fatalf("Case 1 flattened series counts = %+v, want count=2 read=1 unread=1", serSingleFlat)
	}
	serSingleCol := decodeHTTPJSONMap(t, f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.singleSeries+"?collapseVirtualPacks=true", "", nil))
	if serSingleCol["booksCount"] != float64(1) {
		t.Fatalf("Case 1 collapsed series booksCount = %v, want 1", serSingleCol["booksCount"])
	}
	adminSingle := decodeHTTPJSONMap(t, f.doReq(t, f.adminKey, http.MethodGet, "/admin/api/series/"+f.singleSeries+"/detail?includeMaint=0", "", nil))
	if adminSingle["series"].(map[string]any)["booksCount"] != float64(1) {
		t.Fatalf("admin detail series booksCount = %v, want physical 1", adminSingle["series"].(map[string]any)["booksCount"])
	}

	// Case 2: GET /api/v1/series/{mixedSeries} returns flattened counts (4 total, 2 read, 2 unread),
	// while ?collapseVirtualPacks=true returns physical counts (3 total, 1 read, 1 in-progress, 1 unread).
	serMixFlat := decodeHTTPJSONMap(t, f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID, "", nil))
	if serMixFlat["booksCount"] != float64(4) || serMixFlat["booksReadCount"] != float64(2) || serMixFlat["booksUnreadCount"] != float64(2) || serMixFlat["booksInProgressCount"] != float64(0) {
		t.Fatalf("Case 2 flattened series counts = %+v, want count=4 read=2 unread=2 inProg=0", serMixFlat)
	}
	serMixCol := decodeHTTPJSONMap(t, f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"?collapseVirtualPacks=true", "", nil))
	if serMixCol["booksCount"] != float64(3) || serMixCol["booksReadCount"] != float64(1) || serMixCol["booksInProgressCount"] != float64(1) || serMixCol["booksUnreadCount"] != float64(1) {
		t.Fatalf("Case 2 collapsed series counts = %+v, want count=3 read=1 inProg=1 unread=1", serMixCol)
	}
}

func TestVirtualChaptersPageFavoritesExposeVirtualIDAndRelativePage(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)

	recParse := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recParse.Code != http.StatusOK {
		t.Fatalf("parse pack = %d", recParse.Code)
	}
	vc2ID := decodeHTTPJSONMap(t, recParse)["chapters"].([]any)[1].(map[string]any)["id"].(string)

	// POST /books/{vc2}/page-favorites (chapter-relative page 2 = parent absolute page 4).
	recCreate := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+vc2ID+"/page-favorites", `{"pageNumber":2}`, nil)
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("POST vc2 page-favorites = %d body=%s", recCreate.Code, recCreate.Body.String())
	}
	created := decodeHTTPJSONMap(t, recCreate)
	if created["bookId"] != vc2ID || created["pageNumber"] != float64(2) || created["bookTitle"] != "第201话" {
		t.Fatalf("POST response leaked parent coordinates: %+v", created)
	}

	// Idempotent duplicate POST must also return vc2ID and relative pageNumber=2.
	recDup := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+vc2ID+"/page-favorites", `{"pageNumber":2}`, nil)
	if recDup.Code != http.StatusOK {
		t.Fatalf("duplicate POST = %d body=%s", recDup.Code, recDup.Body.String())
	}
	dup := decodeHTTPJSONMap(t, recDup)
	if dup["bookId"] != vc2ID || dup["pageNumber"] != float64(2) {
		t.Fatalf("duplicate POST leaked parent coordinates: %+v", dup)
	}

	// Global GET /api/v1/page-favorites must enrich live parsed pack rows back to (vc2ID, pageNumber=2, "第201话").
	recGlobal := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/page-favorites", "", nil)
	if recGlobal.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/page-favorites = %d body=%s", recGlobal.Code, recGlobal.Body.String())
	}
	items := decodeHTTPJSONMap(t, recGlobal)["content"].([]any)
	if len(items) != 1 {
		t.Fatalf("global page-favorites len = %d, want 1", len(items))
	}
	fav := items[0].(map[string]any)
	if fav["bookId"] != vc2ID || fav["pageNumber"] != float64(2) || fav["bookTitle"] != "第201话" || fav["sourceAvailable"] != true {
		t.Fatalf("global page-favorites item leaked parent coordinates: %+v", fav)
	}

	// Physical DB row must still persist parent physical book_id + absolute page 4.
	var storedPage int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT page_number FROM user_page_favorites WHERE id=?`, created["id"]).Scan(&storedPage); err != nil || storedPage != 4 {
		t.Fatalf("physical user_page_favorites.page_number = %d err=%v, want absolute page 4", storedPage, err)
	}
}

func TestVirtualChaptersBooksListAndSeriesFilterCJKParity(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)
	ctx := t.Context()

	recParse := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recParse.Code != http.StatusOK {
		t.Fatalf("parse pack = %d", recParse.Code)
	}
	chs := decodeHTTPJSONMap(t, recParse)["chapters"].([]any)
	vc1ID := chs[0].(map[string]any)["id"].(string)
	vc2ID := chs[1].(map[string]any)["id"].(string)

	// Mark vc1 read and seed series tag + book_metadata.title on 199.cbz.
	if rec := f.doReq(t, f.adminKey, http.MethodPatch, "/api/v1/books/"+vc1ID+"/read-progress", `{"completed":true}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("mark vc1 read = %d", rec.Code)
	}
	mixSeries, err := f.store.SeriesByID(ctx, f.mixedSeriesID)
	if err != nil {
		t.Fatal(err)
	}
	b199, err := f.store.BookByID(ctx, f.book199ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(ctx, `INSERT INTO series_tags(series_id,tag) VALUES(?,'冒险')`, mixSeries.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,title,updated_at) VALUES(?,'第199卷 特装版',?)
ON CONFLICT(book_id) DO UPDATE SET title=excluded.title, updated_at=excluded.updated_at`,
		b199.ID, now); err != nil {
		t.Fatal(err)
	}

	// 1. POST /api/v1/books/list with single seriesId condition MUST default to 2A flattening (4 items).
	listBody := `{"condition":{"seriesId":{"operator":"is","value":"` + f.mixedSeriesID + `"}}}`
	recList := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/list?size=20", listBody, nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("POST /books/list = %d body=%s", recList.Code, recList.Body.String())
	}
	content := decodeHTTPJSONMap(t, recList)["content"].([]any)
	if len(content) != 4 || content[1].(map[string]any)["id"] != vc1ID || content[2].(map[string]any)["id"] != vc2ID {
		t.Fatalf("POST /books/list did not flatten virtual pack: %+v", content)
	}

	// 2. POST /api/v1/books/list?collapseVirtualPacks=true returns 3 collapsed physical books.
	recCol := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/list?collapseVirtualPacks=true&size=20", listBody, nil)
	if recCol.Code != http.StatusOK {
		t.Fatalf("POST /books/list collapsed = %d", recCol.Code)
	}
	colContent := decodeHTTPJSONMap(t, recCol)["content"].([]any)
	if len(colContent) != 3 || colContent[1].(map[string]any)["isVirtualPack"] != true {
		t.Fatalf("POST /books/list collapsed mismatch: %+v", colContent)
	}

	// 3. POST /api/v1/books/list with allOf (seriesId + readStatus=READ) returns only vc1.
	readListBody := `{"condition":{"allOf":[{"seriesId":{"operator":"is","value":"` + f.mixedSeriesID + `"}},{"readStatus":{"operator":"is","value":"READ"}}]}}`
	recRead := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/list?size=20", readListBody, nil)
	if recRead.Code != http.StatusOK {
		t.Fatalf("POST /books/list READ = %d body=%s", recRead.Code, recRead.Body.String())
	}
	readItems := decodeHTTPJSONMap(t, recRead)["content"].([]any)
	if len(readItems) != 1 || readItems[0].(map[string]any)["id"] != vc1ID {
		t.Fatalf("POST /books/list READ = %+v, want [%s]", readItems, vc1ID)
	}

	// 4. GET /api/v1/series/{id}/books CJK folding search + book_metadata.title + tag filter parity.
	recTrad := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?search="+url.QueryEscape("第201話"), "", nil)
	if recTrad.Code != http.StatusOK {
		t.Fatalf("GET flattened Traditional search = %d", recTrad.Code)
	}
	tradItems := decodeHTTPJSONMap(t, recTrad)["content"].([]any)
	if len(tradItems) != 1 || tradItems[0].(map[string]any)["id"] != vc2ID {
		t.Fatalf("Traditional search '第201話' = %+v, want [%s]", tradItems, vc2ID)
	}
	recMeta := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?search="+url.QueryEscape("特裝"), "", nil)
	if recMeta.Code != http.StatusOK {
		t.Fatalf("GET flattened book_metadata.title search = %d", recMeta.Code)
	}
	metaItems := decodeHTTPJSONMap(t, recMeta)["content"].([]any)
	if len(metaItems) != 1 || metaItems[0].(map[string]any)["id"] != f.book199ID {
		t.Fatalf("book_metadata.title search '特裝' = %+v, want [%s]", metaItems, f.book199ID)
	}
	recTagMiss := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?tag="+url.QueryEscape("不存在"), "", nil)
	if recTagMiss.Code != http.StatusOK || len(decodeHTTPJSONMap(t, recTagMiss)["content"].([]any)) != 0 {
		t.Fatalf("non-matching tag filter should return 0 items: %s", recTagMiss.Body.String())
	}
	recTagHit := f.doReq(t, f.adminKey, http.MethodGet, "/api/v1/series/"+f.mixedSeriesID+"/books?tag="+url.QueryEscape("冒險"), "", nil)
	if recTagHit.Code != http.StatusOK || len(decodeHTTPJSONMap(t, recTagHit)["content"].([]any)) != 4 {
		t.Fatalf("matching CJK tag filter should return 4 items: %s", recTagHit.Body.String())
	}
}

func TestVirtualChaptersOPDSMixedReflowEPUBAndChapterPrefetch(t *testing.T) {
	t.Parallel()
	f := setupVirtualChaptersHTTPFixture(t)
	ctx := t.Context()

	recParse := f.doReq(t, f.adminKey, http.MethodPost, "/api/v1/books/"+f.bookPackID+"/virtual-chapters/parse", `{}`, nil)
	if recParse.Code != http.StatusOK {
		t.Fatalf("parse pack = %d", recParse.Code)
	}
	vc2ID := decodeHTTPJSONMap(t, recParse)["chapters"].([]any)[1].(map[string]any)["id"].(string)

	// Insert a reflow EPUB with non-zero cached zip_indexes.page_count into MixedManga.
	mixSeries, err := f.store.SeriesByID(ctx, f.mixedSeriesID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_modified_at,number_sort,epub_layout,created_at,updated_at,seen_scan_id)
VALUES('b-reflow','breflow',?,?,?,'cid-ref','205.epub',2048,'MixedManga/205.epub','',?,205,'reflow',?,?,'scan')`,
		mixSeries.ID, mixSeries.LibraryID, "MixedManga/205.epub", now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,index_json,page_count,created_at,updated_at)
VALUES('b-reflow','v1','[]',10,?,?)`, now, now); err != nil {
		t.Fatal(err)
	}

	// OPDS flattened series feed MUST run checkOPDSPDFPageCounts and strip PSE stream from reflow EPUB.
	recFeed := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/series/"+f.mixedSeriesID, "", nil)
	if recFeed.Code != http.StatusOK {
		t.Fatalf("OPDS series feed = %d body=%s", recFeed.Code, recFeed.Body.String())
	}
	xmlBody := recFeed.Body.String()
	if !strings.Contains(xmlBody, `pse:count="3"`) {
		t.Fatalf("OPDS feed missing vc2 PSE stream: %s", xmlBody)
	}
	if strings.Contains(xmlBody, `pse:count="10"`) {
		t.Fatalf("OPDS flattened series feed emitted PSE stream for reflow EPUB (missed checkOPDSPDFPageCounts): %s", xmlBody)
	}

	// Reading OPDS vc2 page 0 (abs page 3 of 5, vc2 spans abs 3..5) must trigger chapter-bounded prefetch for abs page 4.
	if err := f.store.SetSetting(ctx, "page_prefetch_count", "2"); err != nil {
		t.Fatal(err)
	}
	recPage := f.doReq(t, f.adminKey, http.MethodGet, "/opds/v1.2/books/"+vc2ID+"/pages/0?zero_based=true&updateProgress=true", "", nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("OPDS vc2 page 0 = %d", recPage.Code)
	}
	parentBook, err := f.store.BookByID(ctx, f.bookPackID)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	prefetched := false
	for time.Now().Before(deadline) {
		if data, hit := f.srv.lookupCachedBookPage(ctx, parentBook, 4); hit && len(data) > 0 {
			prefetched = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !prefetched {
		t.Fatal("OPDS virtual chapter page read did not prefetch next chapter page (abs page 4)")
	}
}
