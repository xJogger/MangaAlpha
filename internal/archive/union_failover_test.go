package archive_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makePNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{r, g, b, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTestCBZ(t *testing.T, filePath string, pages map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range pages {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUnionArchiveFailoverAndReadOnlyCoverReuse(t *testing.T) {
	tmp := t.TempDir()
	upperDir := filepath.Join(tmp, "UpperRoot")
	lowerDir := filepath.Join(tmp, "LowerRoot")

	upperImg := makePNGBytes(t, 220, 20, 20)
	lowerImg := makePNGBytes(t, 20, 40, 220)

	// Upper layer has 2-page CBZ; Lower layer has 3-page CBZ (different size & page count!)
	upperCBZ := filepath.Join(upperDir, "SeriesA", "Vol 01.cbz")
	lowerCBZ := filepath.Join(lowerDir, "SeriesA", "Vol 01.cbz")
	writeTestCBZ(t, upperCBZ, map[string][]byte{
		"01.png": upperImg,
		"02.png": upperImg,
	})
	writeTestCBZ(t, lowerCBZ, map[string][]byte{
		"01.png": lowerImg,
		"02.png": lowerImg,
		"03.png": lowerImg,
	})

	store, err := database.Open(filepath.Join(tmp, "failover.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_upper", Name: "本地上层", ProviderType: database.ProviderLocal,
		RootCID: "local:" + upperDir, RootPath: upperDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_lower", Name: "备份下层", ProviderType: database.ProviderLocal,
		RootCID: "local:" + lowerDir, RootPath: lowerDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	client := oneonefive.New(store, logger)
	wdMgr := webdav.NewManager()
	scanMgr := scanner.NewWithWebDAV(store, client, wdMgr, logger)
	defer scanMgr.Close()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, client, wdMgr, cacheMgr, logger)
	defer archSvc.Close()
	thumbSvc, err := thumbnail.New(store, filepath.Join(tmp, "thumbs", "series"), logger)
	if err != nil {
		t.Fatal(err)
	}

	// Scan both physical libraries synchronously
	for _, libID := range []string{"lib_upper", "lib_lower"} {
		run, err := scanMgr.StartLibrary(ctx, libID, "manual")
		if err != nil {
			t.Fatal(err)
		}
		for {
			cur, err := scanMgr.Run(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cur.Status == "success" {
				break
			}
			if cur.Status == "failed" || cur.Status == "canceled" {
				t.Fatalf("scan %s ended with %s: %s", libID, cur.Status, cur.Error)
			}
		}
	}

	// Generate a local first-volume cover on physical upper series BEFORE union enrollment
	upperSeriesList, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{"lib_upper"}, Size: 10})
	if err != nil || len(upperSeriesList) != 1 {
		t.Fatalf("upper series: err=%v len=%d", err, len(upperSeriesList))
	}
	upperFirstBook, err := store.FirstBookInSeries(ctx, upperSeriesList[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := thumbSvc.Generate(ctx, upperFirstBook, upperImg); err != nil {
		t.Fatal(err)
	}
	beforeThumbStats, _ := thumbSvc.Stats(ctx)

	// Create Union Library [lib_upper, lib_lower]
	unionLib, _, err := store.CreateUnionLibrary(ctx, "联合容灾库", true, []string{"lib_upper", "lib_lower"})
	if err != nil {
		t.Fatal(err)
	}
	uSeriesList, _, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series: err=%v len=%d", err, len(uSeriesList))
	}
	uBooks, _, err := store.BooksPage(ctx, database.BookQuery{SeriesID: uSeriesList[0].ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books: err=%v len=%d", err, len(uBooks))
	}
	uBook := uBooks[0]

	// 1. Read-only cover fallback: union series serves upper physical series's cover without duplicating disk files
	coverData, ok, err := thumbSvc.Get(ctx, uSeriesList[0].ID)
	if err != nil || !ok || len(coverData.Bytes) == 0 {
		t.Fatalf("expected union read-only cover fallback to succeed, ok=%v err=%v", ok, err)
	}
	afterThumbStats, _ := thumbSvc.Stats(ctx)
	if afterThumbStats.Files != beforeThumbStats.Files {
		t.Fatalf("expected zero duplicate series cover files, before=%d after=%d", beforeThumbStats.Files, afterThumbStats.Files)
	}

	// 2. Normal read hits Upper layer (2 pages, upperImg bytes)
	pages, err := archSvc.ListPages(ctx, uBook)
	if err != nil || len(pages) != 2 {
		t.Fatalf("expected 2 pages from upper layer, got len=%d err=%v", len(pages), err)
	}
	page1, err := archSvc.ReadPage(ctx, uBook, 1)
	if err != nil || !bytes.Equal(page1.Data, upperImg) {
		t.Fatalf("expected page 1 from upper layer, err=%v match=%v", err, bytes.Equal(page1.Data, upperImg))
	}

	// 3. Remove Upper file on disk (simulate SMB disconnect/missing file):
	// Reading uncached page 2 hits ENOENT on upper layer -> transparently falls back to Lower (3 pages, lowerImg!)
	if err := os.Remove(upperCBZ); err != nil {
		t.Fatal(err)
	}
	failPage2, err := archSvc.ReadPage(ctx, uBook, 2)
	if err != nil || failPage2.TotalPages != 3 || !bytes.Equal(failPage2.Data, lowerImg) {
		t.Fatalf("expected transparent failover to lower layer on uncached page 2 (3 pages, lowerImg), got total=%d match=%v err=%v",
			failPage2.TotalPages, bytes.Equal(failPage2.Data, lowerImg), err)
	}
	// And after clearing page cache, page 1 ALSO transparently falls back to Lower!
	if err := cacheMgr.Clear(ctx, cache.TypePage); err != nil {
		t.Fatal(err)
	}
	failPage1, err := archSvc.ReadPage(ctx, uBook, 1)
	if err != nil || failPage1.TotalPages != 3 || !bytes.Equal(failPage1.Data, lowerImg) {
		t.Fatalf("expected transparent failover to lower layer on page 1 after cache clear (3 pages, lowerImg), got total=%d match=%v err=%v",
			failPage1.TotalPages, bytes.Equal(failPage1.Data, lowerImg), err)
	}
}

func TestUnionPDFArchiveFailover(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	scans := scanner.NewWithWebDAV(store, nil, webdav.NewManager(), logger)
	t.Cleanup(scans.Close)

	for _, layer := range []struct {
		id              string
		locked, damaged []byte
	}{
		{"upper", pdffixture.Encrypted(t, "fixture password"), []byte("%PDF-1.4\nmissing cross-reference")},
		{"lower", pdffixture.Blank(2), pdffixture.Blank(3)},
	} {
		root := filepath.Join(tmp, layer.id)
		if err := os.MkdirAll(filepath.Join(root, "series"), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string][]byte{"locked.pdf": layer.locked, "damaged.pdf": layer.damaged} {
			if err := os.WriteFile(filepath.Join(root, "series", name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.UpsertLibrary(ctx, database.Library{
			ID: layer.id, Name: layer.id, ProviderType: database.ProviderLocal,
			RootCID: "local:" + root, RootPath: root, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		run, err := scans.StartLibrary(ctx, layer.id, "manual")
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for run.Status != "success" {
			if run.Status == "failed" || run.Status == "canceled" || time.Now().After(deadline) {
				t.Fatalf("scan did not succeed: %+v", run)
			}
			time.Sleep(10 * time.Millisecond)
			run, err = scans.Run(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	union, _, err := store.CreateUnionLibrary(ctx, "Fixture union", true, []string{"upper", "lower"})
	if err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || len(books) != 2 {
		t.Fatalf("union books=%+v err=%v", books, err)
	}
	archives := archive.NewService(store, nil, nil, logger)
	t.Cleanup(archives.Close)
	for _, book := range books {
		pages, indexErr := archives.ListPages(ctx, book)
		page, pageErr := archives.ReadPage(ctx, book, 1)
		if book.Name == "locked.pdf" {
			if !errors.Is(indexErr, archive.ErrEncryptedPDF) || !errors.Is(pageErr, archive.ErrEncryptedPDF) {
				t.Fatalf("encrypted upper PDF fell through: index=%v page=%v", indexErr, pageErr)
			}
			continue
		}
		if indexErr != nil || pageErr != nil || len(pages) != 3 || page.TotalPages != 3 || len(page.Data) == 0 {
			t.Fatalf("invalid upper PDF did not fall back to the healthy three-page PDF: index=%v page=%v total=%d", indexErr, pageErr, page.TotalPages)
		}
	}
}

func TestUnionWithLocalReplicaOnlyBlocksRemoteFallback(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	localRoot := filepath.Join(tmp, "LocalRoot")
	remoteImg := makePNGBytes(t, 20, 180, 90)

	var remoteCBZBuf bytes.Buffer
	zw := zip.NewWriter(&remoteCBZBuf)
	w, err := zw.Create("01.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(remoteImg); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	remoteCBZ := remoteCBZBuf.Bytes()

	// Build a minimal reflowable EPUB with an OPF cover image to test ReadEPUBCover too.
	var epubBuf bytes.Buffer
	ew := zip.NewWriter(&epubBuf)
	for name, content := range map[string][]byte{
		"mimetype": []byte("application/epub+zip"),
		"META-INF/container.xml": []byte(`<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`),
		"OEBPS/content.opf": []byte(`<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Reflow</dc:title></metadata>
  <manifest>
    <item id="cover-img" href="cover.png" media-type="image/png" properties="cover-image"/>
    <item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine><itemref idref="ch1"/></spine>
</package>`),
		"OEBPS/ch1.xhtml": []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><p>Hello</p></body></html>`),
		"OEBPS/cover.png": remoteImg,
	} {
		fw, err := ew.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := ew.Close(); err != nil {
		t.Fatal(err)
	}
	remoteEPUB := epubBuf.Bytes()

	var remoteHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHits.Add(1)
		switch r.URL.Path {
		case "/dav/SeriesA/Vol 01.cbz", "/dav/SeriesC/Vol 01.cbz":
			http.ServeContent(w, r, "Vol 01.cbz", time.Now(), bytes.NewReader(remoteCBZ))
		case "/dav/SeriesB/Novel.epub":
			http.ServeContent(w, r, "Novel.epub", time.Now(), bytes.NewReader(remoteEPUB))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := database.Open(filepath.Join(tmp, "local-only.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "TestDAV", BaseURL: srv.URL + "/dav", RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "m-local", Name: "Local", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "m-dav", Name: "DAV", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:m-dav", RootPath: "/", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	insert := func(libID, seriesID, seriesName, bookID, fileID, bookName string, size int) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan')`, seriesID, libID, "cid-"+seriesID, seriesName, libID+"/"+seriesName, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'','',?,?,1,?,?,'scan')`, bookID, seriesID, libID, fileID, "cid-"+seriesID, bookName, size, now, now, now, now); err != nil {
			t.Fatal(err)
		}
	}
	// Missing local files overlap with healthy WebDAV files.
	insert("m-local", "sl-a", "SeriesA", "bl-a", "SeriesA/Vol 01.cbz", "Vol 01.cbz", len(remoteCBZ))
	insert("m-dav", "sd-a", "SeriesA", "bd-a", "SeriesA/Vol 01.cbz", "Vol 01.cbz", len(remoteCBZ))
	insert("m-local", "sl-b", "SeriesB", "bl-b", "SeriesB/Novel.epub", "Novel.epub", len(remoteEPUB))
	insert("m-dav", "sd-b", "SeriesB", "bd-b", "SeriesB/Novel.epub", "Novel.epub", len(remoteEPUB))
	// Remote-only series (no local replica at all).
	insert("m-dav", "sd-c", "SeriesC", "bd-c", "SeriesC/Vol 01.cbz", "Vol 01.cbz", len(remoteCBZ))

	unionLib, _, err := store.CreateUnionLibrary(ctx, "Mixed", true, []string{"m-local", "m-dav"})
	if err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(books) != 3 {
		t.Fatalf("union books = %d, err = %v", len(books), err)
	}
	byName := map[string]database.Book{}
	for _, b := range books {
		var sName string
		if err := store.DB().QueryRowContext(ctx, `SELECT name FROM series WHERE id=?`, b.SeriesID).Scan(&sName); err != nil {
			t.Fatal(err)
		}
		byName[sName] = b
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	defer archSvc.Close()

	// 1. WithLocalReplicaOnly on missing local + healthy WebDAV must fail locally with 0 WebDAV requests.
	if _, err := archSvc.ReadPage(archive.WithLocalReplicaOnly(ctx), byName["SeriesA"], 1); err == nil {
		t.Fatal("expected missing local CBZ to fail under WithLocalReplicaOnly")
	}
	if _, err := archSvc.ReadEPUBCover(archive.WithLocalReplicaOnly(ctx), byName["SeriesB"]); err == nil {
		t.Fatal("expected missing local EPUB to fail under WithLocalReplicaOnly")
	}
	// 2. WithLocalReplicaOnly on remote-only union book must return ErrLocalReplicaUnavailable with 0 WebDAV requests.
	if _, err := archSvc.ReadPage(archive.WithLocalReplicaOnly(ctx), byName["SeriesC"], 1); !errors.Is(err, archive.ErrLocalReplicaUnavailable) {
		t.Fatalf("remote-only ReadPage under WithLocalReplicaOnly = %v, want ErrLocalReplicaUnavailable", err)
	}
	if hits := remoteHits.Load(); hits != 0 {
		t.Fatalf("WithLocalReplicaOnly leaked %d WebDAV requests, want 0", hits)
	}

	// 3. Sanity check: without WithLocalReplicaOnly, normal ReadPage and ReadEPUBCover DO fail over to WebDAV.
	if page, err := archSvc.ReadPage(ctx, byName["SeriesA"], 1); err != nil || !bytes.Equal(page.Data, remoteImg) {
		t.Fatalf("normal ReadPage failover failed: err=%v len=%d", err, len(page.Data))
	}
	if cover, err := archSvc.ReadEPUBCover(ctx, byName["SeriesB"]); err != nil || !bytes.Equal(cover, remoteImg) {
		t.Fatalf("normal ReadEPUBCover failover failed: err=%v len=%d", err, len(cover))
	}
	if remoteHits.Load() == 0 {
		t.Fatal("expected normal failover to hit WebDAV server")
	}
}
