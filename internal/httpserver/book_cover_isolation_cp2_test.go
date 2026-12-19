package httpserver

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func decodeDominantColor(t *testing.T, raw []byte) (r, g, b uint8) {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode image: %v", err)
	}
	bounds := img.Bounds()
	cr, cg, cb, _ := img.At(bounds.Min.X+bounds.Dx()/2, bounds.Min.Y+bounds.Dy()/2).RGBA()
	return uint8(cr >> 8), uint8(cg >> 8), uint8(cb >> 8)
}

func TestCP2FourEndpointsStrictBookCoverIsolation(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	root := t.TempDir()
	cbz1 := makeCBZBytes(t, map[string][]byte{"001.png": makeTestPNGBytes(t, 20, 180, 40)})
	cbz2 := makeCBZBytes(t, map[string][]byte{"001.png": makeTestPNGBytes(t, 200, 180, 20)})
	if err := os.WriteFile(filepath.Join(root, "v1.cbz"), cbz1, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "v2.cbz"), cbz2, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "iso-lib", Name: "Isolation Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('iso-s1','iso-lib','iso-s1','Iso Series 1','Iso Series 1',2,?,?,'scan'),
      ('iso-s2','iso-lib','iso-s2','Iso Series 2','Iso Series 2',1,?,?,'scan')`, now, now, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('iso-b1','iso-s1','iso-lib','v1.cbz','iso-s1','','Vol01.cbz',?,1,?,?,'scan'),
      ('iso-b2','iso-s1','iso-lib','v2.cbz','iso-s1','','Vol02.cbz',?,2,?,?,'scan'),
      ('iso-b3','iso-s2','iso-lib','v3.cbz','iso-s2','','Other01.cbz',?,1,?,?,'scan')`,
		len(cbz1), now, now, len(cbz2), now, now, len(cbz1), now, now)

	// Give iso-s1 a vivid RED series thumbnail, leaving book_thumbnails completely empty.
	b1, err := f.store.BookByID(ctx, "iso-b1")
	if err != nil {
		t.Fatal(err)
	}
	redSeriesPNG := makeTestPNGBytes(t, 230, 20, 20)
	if err := f.server.thumbs.Generate(ctx, b1, redSeriesPNG); err != nil {
		t.Fatalf("Generate series thumb: %v", err)
	}

	sRows, err := f.store.SeriesRowIDs(ctx, []string{"iso-s1", "iso-s2"})
	if err != nil {
		t.Fatal(err)
	}
	bRows, err := f.store.BookRowIDs(ctx, []string{"iso-b1", "iso-b2", "iso-b3"})
	if err != nil {
		t.Fatal(err)
	}

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Iso Kobo", "seriesIds": []string{"iso-s1"}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]any{"koboSync": true}, 204)
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Iso Kobo"})

	// Verify series thumbnail itself IS the vivid red cover.
	seriesRec := f.request(http.MethodGet, "/api/v1/series/iso-s1/thumbnail", owner, nil, nil, http.StatusOK)
	sr, sg, sb := decodeDominantColor(t, seriesRec.Body.Bytes())
	if sr < 180 || sg > 70 || sb > 70 {
		t.Fatalf("expected red series cover, got rgb=(%d,%d,%d)", sr, sg, sb)
	}

	// 1. Series has cover, book has NO cover -> all 4 endpoints must NOT borrow series cover!
	// 1a. Komga main endpoint
	komgaMiss := f.request(http.MethodGet, "/api/v1/books/iso-b1/thumbnail", owner, nil, nil, http.StatusNotFound)
	if komgaMiss.Header().Get("X-FK115-Cover-Status") != "missing" || komgaMiss.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("komga missing headers = %v", komgaMiss.Header())
	}
	komgaPh := f.request(http.MethodGet, "/api/v1/books/iso-b1/thumbnail?placeholder=1", owner, nil, nil, http.StatusOK)
	if komgaPh.Header().Get("Content-Type") != "image/png" || komgaPh.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("komga placeholder headers = %v", komgaPh.Header())
	}
	phImg, phFmt, err := image.Decode(bytes.NewReader(komgaPh.Body.Bytes()))
	if err != nil || phFmt != "png" || phImg.Bounds().Dx() != 1 || phImg.Bounds().Dy() != 1 {
		t.Fatalf("komga placeholder not 1x1 PNG: fmt=%q bounds=%v err=%v", phFmt, phImg.Bounds(), err)
	}

	// 1b. Standard Komga OPDS Tree 2
	opds2Miss := f.request(http.MethodGet, "/opds/v1.2/books/iso-b1/thumbnail", owner, nil, nil, http.StatusOK)
	if opds2Miss.Header().Get("Cache-Control") != "private, no-store" || !bytes.Equal(opds2Miss.Body.Bytes(), f.server.placeholder) {
		t.Fatalf("OPDS tree 2 must return uncached placeholder instead of series cover (len=%d, want=%d, cache=%q)",
			opds2Miss.Body.Len(), len(f.server.placeholder), opds2Miss.Header().Get("Cache-Control"))
	}
	f.request(http.MethodGet, "/opds/v1.2/books/iso-b1/thumbnail?placeholder=0", owner, nil, nil, http.StatusNotFound)

	// 1c. KOReader OPDS Tree 1 (/api/opds/v1.2/series/{s}/chapter/{b}/thumbnail)
	suwCh1ThumbPath := fmt.Sprintf("/api/opds/v1.2/series/%d/chapter/%d/thumbnail", sRows["iso-s1"], bRows["iso-b1"])
	suwCh2ThumbPath := fmt.Sprintf("/api/opds/v1.2/series/%d/chapter/%d/thumbnail", sRows["iso-s1"], bRows["iso-b2"])
	opds1Miss := f.request(http.MethodGet, suwCh1ThumbPath, owner, nil, nil, http.StatusOK)
	if opds1Miss.Header().Get("Cache-Control") != "private, no-store" || !bytes.Equal(opds1Miss.Body.Bytes(), f.server.placeholder) {
		t.Fatalf("OPDS tree 1 chapter thumbnail must return uncached placeholder instead of series cover (len=%d, want=%d)",
			opds1Miss.Body.Len(), len(f.server.placeholder))
	}
	f.request(http.MethodGet, suwCh1ThumbPath+"?placeholder=0", owner, nil, nil, http.StatusNotFound)
	// Cross-series mismatch & invalid rowids must return 404.
	f.request(http.MethodGet, fmt.Sprintf("/api/opds/v1.2/series/%d/chapter/%d/thumbnail", sRows["iso-s2"], bRows["iso-b1"]), owner, nil, nil, http.StatusNotFound)
	f.request(http.MethodGet, "/api/opds/v1.2/series/0/chapter/1/thumbnail", owner, nil, nil, http.StatusNotFound)
	// Chapters feed links per-chapter thumbnail URL (never series thumbnail).
	chapXML := f.request(http.MethodGet, fmt.Sprintf("/api/opds/v1.2/series/%d/chapters", sRows["iso-s1"]), owner, nil, nil, http.StatusOK).Body.String()
	if !strings.Contains(chapXML, `href="`+suwCh1ThumbPath+`"`) || !strings.Contains(chapXML, `href="`+suwCh2ThumbPath+`"`) {
		t.Fatalf("Suwayomi chapters feed missing per-chapter thumbnail links:\n%s", chapXML)
	}
	if strings.Contains(chapXML, fmt.Sprintf(`href="/api/opds/v1.2/series/%d/thumbnail"`, sRows["iso-s1"])) {
		t.Fatalf("Suwayomi chapters feed must NOT link series thumbnail for chapters:\n%s", chapXML)
	}

	// 1d. Kobo thumbnail endpoint
	koboMiss := f.request(http.MethodGet, devicePath+"/v1/books/comic:iso-b1/thumbnail", "", nil, nil, http.StatusOK)
	wantKoboPh := getKoboPlaceholderJPEG(f.server.placeholder)
	if !bytes.Equal(koboMiss.Body.Bytes(), wantKoboPh) {
		t.Fatalf("Kobo thumbnail without book cover must return Kobo placeholder JPEG (got %d bytes, want %d)",
			koboMiss.Body.Len(), len(wantKoboPh))
	}

	// Zero archive unpacks across all 4 endpoints!
	var zipCount int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&zipCount); err != nil || zipCount != 0 {
		t.Fatalf("expected 0 zip_indexes across all 4 thumbnail endpoints, got %d (err=%v)", zipCount, err)
	}

	// 2. Give iso-b1 its own vivid BLUE book cover; iso-b2 remains coverless.
	blueBookPNG := makeTestPNGBytes(t, 20, 40, 230)
	if err := f.server.thumbs.GenerateBookThumbnail(ctx, b1, blueBookPNG); err != nil {
		t.Fatalf("GenerateBookThumbnail(b1): %v", err)
	}
	for _, tc := range []struct {
		name string
		path string
		user string
	}{
		{"komga", "/api/v1/books/iso-b1/thumbnail", owner},
		{"opds2", "/opds/v1.2/books/iso-b1/thumbnail", owner},
		{"opds1", suwCh1ThumbPath, owner},
		{"kobo", devicePath + "/v1/books/comic:iso-b1/thumbnail", ""},
	} {
		rec := f.request(http.MethodGet, tc.path, tc.user, nil, nil, http.StatusOK)
		r, g, b := decodeDominantColor(t, rec.Body.Bytes())
		if b < 180 || r > 70 {
			t.Fatalf("%s for iso-b1 did not return its own blue book cover: rgb=(%d,%d,%d)", tc.name, r, g, b)
		}
	}

	// iso-b2 still has NO book cover -> all 4 endpoints return missing/placeholder (NOT red series, NOT blue b1).
	f.request(http.MethodGet, "/api/v1/books/iso-b2/thumbnail", owner, nil, nil, http.StatusNotFound)
	if rec := f.request(http.MethodGet, "/opds/v1.2/books/iso-b2/thumbnail", owner, nil, nil, http.StatusOK); !bytes.Equal(rec.Body.Bytes(), f.server.placeholder) {
		t.Fatalf("OPDS tree 2 for iso-b2 returned non-placeholder cover")
	}
	if rec := f.request(http.MethodGet, suwCh2ThumbPath, owner, nil, nil, http.StatusOK); !bytes.Equal(rec.Body.Bytes(), f.server.placeholder) {
		t.Fatalf("OPDS tree 1 for iso-b2 returned non-placeholder cover")
	}
	if rec := f.request(http.MethodGet, devicePath+"/v1/books/comic:iso-b2/thumbnail", "", nil, nil, http.StatusOK); !bytes.Equal(rec.Body.Bytes(), wantKoboPh) {
		t.Fatalf("Kobo for iso-b2 returned non-placeholder cover")
	}

	// Verify unauthorized user gets 404 on KOReader OPDS chapter thumbnail.
	if _, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "blocked-reader", Password: koboFixturePassword,
	}); err != nil {
		t.Fatal(err)
	}
	f.request(http.MethodGet, suwCh1ThumbPath, "blocked-reader", nil, nil, http.StatusNotFound)
}

func TestCP2KoboFullSyncFirstPageHookAndCachedKepubCover(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	// Wire the exact production hook from app.New.
	f.server.kobo.SetFirstPageThumbnailHook(func(hCtx context.Context, book database.Book, page1 []byte) {
		_ = f.server.thumbs.GenerateBookThumbnail(hCtx, book, page1)
	})

	root := t.TempDir()
	// Vivid GREEN page 1 inside the comic CBZ.
	greenPage1 := makeTestPNGBytes(t, 25, 210, 45)
	cbzPath := filepath.Join(root, "vol01.cbz")
	cbzBytes := makeCBZBytes(t, map[string][]byte{
		"001.png": greenPage1,
		"002.png": makeTestPNGBytes(t, 120, 120, 120),
	})
	if err := os.WriteFile(cbzPath, cbzBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "k1b-lib", Name: "Kobo 1B Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('k1b-s1','k1b-lib','k1b-s1','Kobo 1B Series','Kobo 1B Series',1,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('k1b-b1','k1b-s1','k1b-lib','vol01.cbz','k1b-s1','','Vol01.cbz',?,1,?,?,'scan')`, len(cbzBytes), now, now)

	book, err := f.store.BookByID(ctx, "k1b-b1")
	if err != nil {
		t.Fatal(err)
	}
	// Give owning series a vivid RED series thumbnail so we prove Kobo never borrows it.
	if err := f.server.thumbs.Generate(ctx, book, makeTestPNGBytes(t, 230, 20, 20)); err != nil {
		t.Fatal(err)
	}

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Kobo 1B Sync", "seriesIds": []string{"k1b-s1"}}, 200))
	f.jsonRequest("PATCH", "/api/v1/collections/"+col["id"].(string), owner, map[string]any{"koboSync": true}, 204)
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Kobo 1B Device"})

	// 1. 定案 1B: Unconverted CBZ MUST still appear in /v1/library/sync (full catalog sync preserved, zero unpack).
	syncRec := f.request(http.MethodGet, devicePath+"/v1/library/sync", "", nil, nil, http.StatusOK)
	wantAlias := database.KoboAliasID("comic", book.ID)
	if !strings.Contains(syncRec.Body.String(), `"NewEntitlement"`) || !strings.Contains(syncRec.Body.String(), wantAlias) {
		t.Fatalf("unconverted CBZ missing from Kobo PlanSync/library/sync: %s", syncRec.Body.String())
	}
	var zipCnt int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&zipCnt); err != nil || zipCnt != 0 {
		t.Fatalf("Kobo sync must not unpack archive: zip_indexes=%d err=%v", zipCnt, err)
	}
	// Before conversion, koboThumbnail returns placeholder (NOT red series cover).
	beforeThumb := f.request(http.MethodGet, devicePath+"/v1/books/comic:k1b-b1/thumbnail", "", nil, nil, http.StatusOK)
	if !bytes.Equal(beforeThumb.Body.Bytes(), getKoboPlaceholderJPEG(f.server.placeholder)) {
		t.Fatalf("koboThumbnail before conversion must return placeholder JPEG")
	}

	// 2. Download triggers KePub conversion -> hook populates book_thumbnails with page 1!
	dlRec := f.request(http.MethodGet, devicePath+"/v1/books/comic:k1b-b1/download", "", nil, nil, http.StatusOK)
	if dlRec.Body.Len() == 0 {
		t.Fatal("Kobo download returned empty KePub")
	}
	if has, err := f.server.thumbs.HasBookThumbnail(ctx, book); err != nil || !has {
		t.Fatalf("expected Kobo conversion hook to populate book_thumbnails, got (%v, %v)", has, err)
	}
	afterKomga := f.request(http.MethodGet, "/api/v1/books/k1b-b1/thumbnail", owner, nil, nil, http.StatusOK)
	r, g, b := decodeDominantColor(t, afterKomga.Body.Bytes())
	if g < 160 || r > 80 || b > 90 {
		t.Fatalf("Komga book thumbnail after Kobo conversion not green page 1: rgb=(%d,%d,%d)", r, g, b)
	}
	afterKobo := f.request(http.MethodGet, devicePath+"/v1/books/comic:k1b-b1/thumbnail", "", nil, nil, http.StatusOK)
	if _, err := jpeg.Decode(bytes.NewReader(afterKobo.Body.Bytes())); err != nil {
		t.Fatalf("koboThumbnail after conversion is not valid JPEG: %v", err)
	}
	r, g, b = decodeDominantColor(t, afterKobo.Body.Bytes())
	if g < 160 || r > 80 || b > 90 {
		t.Fatalf("koboThumbnail after conversion not green page 1: rgb=(%d,%d,%d)", r, g, b)
	}

	// 3. Delete book_thumbnails AND delete source CBZ from disk -> koboThumbnail falls back
	//    to step 3 (ReadCachedComicCover reading OEBPS/images/1.jpg from kobo-cache/.kepub.epub)
	//    with ZERO source archive access!
	f.sql(`DELETE FROM book_thumbnails WHERE book_id='k1b-b1'`)
	if err := os.Remove(cbzPath); err != nil {
		t.Fatal(err)
	}
	// Komga book thumbnail has no book_thumbnails -> 404 missing.
	f.request(http.MethodGet, "/api/v1/books/k1b-b1/thumbnail", owner, nil, nil, http.StatusNotFound)
	// Kobo thumbnail reads OEBPS/images/1.jpg directly from cached .kepub.epub -> valid JPEG (NOT placeholder, NOT red series cover)!
	cachedKobo := f.request(http.MethodGet, devicePath+"/v1/books/comic:k1b-b1/thumbnail", "", nil, nil, http.StatusOK)
	if bytes.Equal(cachedKobo.Body.Bytes(), getKoboPlaceholderJPEG(f.server.placeholder)) {
		t.Fatal("koboThumbnail should read cached .kepub.epub OEBPS/images/1.jpg instead of returning placeholder")
	}
	if _, err := jpeg.Decode(bytes.NewReader(cachedKobo.Body.Bytes())); err != nil {
		t.Fatalf("koboThumbnail cached fallback not valid JPEG: %v", err)
	}
	// Default Kobo device is grayscale (Clara/Libra/etc.), so check image is NOT red series cover.
	cr, cg, cb := decodeDominantColor(t, cachedKobo.Body.Bytes())
	if cr > 180 && cg < 70 && cb < 70 {
		t.Fatalf("koboThumbnail cached fallback unexpectedly returned red series cover: rgb=(%d,%d,%d)", cr, cg, cb)
	}
}
