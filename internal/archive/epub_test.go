package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

type readRange struct {
	off int64
	end int64
}

type countingEPUBReader struct {
	data   []byte
	mu     sync.Mutex
	calls  int
	bytes  int64
	ranges []readRange
}

func (r *countingEPUBReader) ReadAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	r.calls++
	if off < 0 || off >= int64(len(r.data)) {
		r.mu.Unlock()
		return 0, io.EOF
	}
	n := copy(p, r.data[off:])
	r.bytes += int64(n)
	r.ranges = append(r.ranges, readRange{off: off, end: off + int64(n)})
	r.mu.Unlock()
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (r *countingEPUBReader) Close() error { return nil }

func (r *countingEPUBReader) stats() (int, int64, []readRange) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := append([]readRange(nil), r.ranges...)
	return r.calls, r.bytes, cp
}

type testEPUBCoverSink struct {
	mu     sync.Mutex
	saved  map[string][]byte
	called int
}

func (s *testEPUBCoverSink) NeedsEPUBCover(_ context.Context, book database.Book) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.saved[book.ID]
	return !ok
}

func (s *testEPUBCoverSink) SaveEPUBCover(_ context.Context, book database.Book, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved == nil {
		s.saved = make(map[string][]byte)
	}
	s.saved[book.ID] = append([]byte(nil), data...)
	s.called++
	return nil
}

func makeTestJPEG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type epubZipEntry struct {
	name   string
	data   []byte
	method uint16
}

func buildEPUBBytes(t *testing.T, entries []epubZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: e.method,
		}
		if hdr.Method == 0 && e.name != "mimetype" {
			hdr.Method = zip.Deflate
		}
		if e.name == "mimetype" {
			hdr.Method = zip.Store
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const stdContainerXML = `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`

func newTestEPUBEnv(t *testing.T) (*database.Store, *Service, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "test.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	client := oneonefive.New(store, logger)
	svc := NewService(store, client, cm, logger)
	t.Cleanup(svc.Close)
	return store, svc, dir
}

func insertTestEPUBBook(t *testing.T, store *database.Store, rootDir, bookID, seriesID, fileName string, raw []byte) database.Book {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	libID := "lib-" + bookID
	if _, err := store.DB().ExecContext(ctx, `
INSERT OR IGNORE INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, libID, "EPUB Lib "+bookID, "local:"+libID, rootDir, now, now); err != nil {
		t.Fatal(err)
	}
	relPath := filepath.Join(seriesID, fileName)
	fullPath := filepath.Join(rootDir, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,1,?,?,'scan1')`, seriesID, libID, seriesID, "Test Series", filepath.ToSlash(filepath.Join("Lib", seriesID)), now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,'',1,?,?,'scan1')`, bookID, seriesID, libID, filepath.ToSlash(relPath), seriesID, fileName, len(raw), now, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.BookByID(ctx, bookID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func buildClustered200PageMangaEPUB(t *testing.T) ([]byte, []byte, []byte, []byte) {
	t.Helper()
	coverImg := makeTestJPEG(t, 20, 30, color.RGBA{200, 10, 10, 255})
	firstPageImg := makeTestJPEG(t, 24, 36, color.RGBA{10, 200, 10, 255})
	evenPageImg := makeTestPNG(t, 24, 36, color.RGBA{10, 10, 200, 255})
	pixelImg := makeTestPNG(t, 1, 1, color.RGBA{0, 0, 0, 0})

	var manifest strings.Builder
	var spine strings.Builder
	manifest.WriteString(`<item id="cover-img" href="images/cover.jpg" media-type="image/jpeg" properties="cover-image"/>`)
	manifest.WriteString(`<item id="pixel-img" href="images/pixel.png" media-type="image/png"/>`)
	manifest.WriteString(`<item id="nav" href="text/nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>`)

	var xhtmlEntries []epubZipEntry
	var imageEntries []epubZipEntry
	imageEntries = append(imageEntries,
		epubZipEntry{name: "OEBPS/images/cover.jpg", data: coverImg, method: zip.Store},
		epubZipEntry{name: "OEBPS/images/pixel.png", data: pixelImg, method: zip.Store},
	)

	xhtmlEntries = append(xhtmlEntries, epubZipEntry{
		name: "OEBPS/text/nav.xhtml",
		data: []byte(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><body><nav epub:type="toc"><img src="../images/cover.jpg"/></nav></body></html>`),
	})
	spine.WriteString(`<itemref idref="nav"/>`)

	for i := 1; i <= 200; i++ {
		var imgName, imgMime, body string
		var imgBytes []byte
		if i%2 == 1 {
			imgName = fmt.Sprintf("images/%03d.jpg", i)
			imgMime = "image/jpeg"
			imgBytes = firstPageImg
			body = fmt.Sprintf(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><head><title>P%d</title></head><body><img src="../images/pixel.png" width="1" height="1"/><img src="../%s" width="800" height="1200"/></body></html>`, i, imgName)
		} else {
			imgName = fmt.Sprintf("images/%03d.png", i)
			imgMime = "image/png"
			imgBytes = evenPageImg
			body = fmt.Sprintf(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml" xmlns:xlink="http://www.w3.org/1999/xlink"><head><title>P%d</title></head><body><svg viewBox="0 0 800 1200"><image width="800" height="1200" xlink:href="../%s"/></svg></body></html>`, i, imgName)
		}
		manifest.WriteString(fmt.Sprintf(`<item id="img%03d" href="%s" media-type="%s"/>`, i, imgName, imgMime))
		manifest.WriteString(fmt.Sprintf(`<item id="p%03d" href="text/p%03d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="p%03d"/>`, i))
		xhtmlEntries = append(xhtmlEntries, epubZipEntry{name: fmt.Sprintf("OEBPS/text/p%03d.xhtml", i), data: []byte(body)})
		imageEntries = append(imageEntries, epubZipEntry{name: "OEBPS/" + imgName, data: imgBytes, method: zip.Store})
	}

	// Two trailing text-only colophon pages
	for i := 1; i <= 2; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="col%d" href="text/colophon%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="col%d"/>`, i))
		xhtmlEntries = append(xhtmlEntries, epubZipEntry{
			name: fmt.Sprintf("OEBPS/text/colophon%d.xhtml", i),
			data: []byte(fmt.Sprintf(`<!DOCTYPE html><html xmlns="http://www.w3.org/1999/xhtml"><body><p>版权页 %d：本书仅供测试使用。</p></body></html>`, i)),
		})
	}

	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Clustered Manga Vol.1</dc:title>
    <dc:creator>Manga Author</dc:creator>
    <dc:publisher>Test Press</dc:publisher>
    <dc:description>A 200-page fixed-layout manga.</dc:description>
    <dc:language>ja</dc:language>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>%s</manifest>
  <spine page-progression-direction="rtl">%s</spine>
</package>`, manifest.String(), spine.String())

	entries := []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip"), method: zip.Store},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
		{name: "OEBPS/content.opf", data: []byte(opf)},
	}
	entries = append(entries, xhtmlEntries...)
	entries = append(entries, imageEntries...)
	return buildEPUBBytes(t, entries), coverImg, firstPageImg, evenPageImg
}

func TestEPUBClustered200PagesLowRangeBudget(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	raw, coverImg, firstPageImg, evenPageImg := buildClustered200PageMangaEPUB(t)
	book := insertTestEPUBBook(t, store, filepath.Join(dir, "lib"), "epub-200", "s-200", "Manga200.epub", raw)

	counter := &countingEPUBReader{data: raw}
	var openCount atomic.Int32
	svc.epub.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		openCount.Add(1)
		return counter, int64(len(raw)), nil
	}
	coverSink := &testEPUBCoverSink{}
	svc.SetEPUBCoverSink(coverSink)

	ctx := context.Background()
	pages, err := svc.ListPages(ctx, book)
	if err != nil {
		t.Fatalf("ListPages failed: %v", err)
	}
	if len(pages) != 200 {
		t.Fatalf("pages=%d want 200", len(pages))
	}
	if pages[0].Name != "OEBPS/images/001.jpg" {
		t.Fatalf("page 1=%q want OEBPS/images/001.jpg (cover must not duplicate page 1)", pages[0].Name)
	}
	if pages[1].Name != "OEBPS/images/002.png" {
		t.Fatalf("page 2=%q want OEBPS/images/002.png (svg image xlink:href)", pages[1].Name)
	}
	calls, _, _ := counter.stats()
	if calls > 4 {
		t.Fatalf("clustered 200-page EPUB triggered %d ReadAt calls, want <= 4", calls)
	}

	// Verify out-of-spine cover was cached by coverSink without duplicating page 1.
	if !bytes.Equal(coverSink.saved[book.ID], coverImg) {
		t.Fatalf("expected out-of-spine cover cached by coverSink")
	}

	// Verify narrow state persisted on books row.
	fresh, err := store.BookByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.EPUBLayout != database.EPUBLayoutComic || fresh.ReadingDirHint != "rtl" {
		t.Fatalf("unexpected persisted EPUB state: layout=%q dir=%q", fresh.EPUBLayout, fresh.ReadingDirHint)
	}

	// Second ListPages must do 0 opens and 0 reads.
	prevOpens := openCount.Load()
	prevCalls, _, _ := counter.stats()
	pages2, err := svc.ListPages(ctx, fresh)
	if err != nil || len(pages2) != 200 {
		t.Fatalf("2nd ListPages=%d err=%v", len(pages2), err)
	}
	afterCalls, _, _ := counter.stats()
	if openCount.Load() != prevOpens || afterCalls != prevCalls {
		t.Fatalf("2nd ListPages should do 0 opens/reads, got opens=%d->%d calls=%d->%d", prevOpens, openCount.Load(), prevCalls, afterCalls)
	}

	// Verify on-demand page streaming reads exact JPEG and PNG bytes.
	p1, err := svc.ReadPage(ctx, fresh, 1)
	if err != nil || !bytes.Equal(p1.Data, firstPageImg) {
		t.Fatalf("ReadPage(1) mismatch, err=%v len=%d", err, len(p1.Data))
	}
	p200, err := svc.ReadPage(ctx, fresh, 200)
	if err != nil || !bytes.Equal(p200.Data, evenPageImg) {
		t.Fatalf("ReadPage(200) mismatch, err=%v len=%d", err, len(p200.Data))
	}
}

func TestEPUBInterleavedLayoutDoesNotDownloadLargeImagesDuringIndex(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)

	// Build an interleaved EPUB where each XHTML is separated by a 100 KiB stored image (> 64 KiB gap).
	largeImg := bytes.Repeat([]byte{0xFF, 0xD8, 0xAB, 0xCD}, 25<<10) // 100 KiB per image
	var manifest, spine strings.Builder
	entries := []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip"), method: zip.Store},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
	}
	var payloadEntries []epubZipEntry
	for i := 1; i <= 10; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="p%d" href="p%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		manifest.WriteString(fmt.Sprintf(`<item id="i%d" href="img%d.jpg" media-type="image/jpeg"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="p%d"/>`, i))
		payloadEntries = append(payloadEntries,
			epubZipEntry{name: fmt.Sprintf("OEBPS/p%d.xhtml", i), data: []byte(fmt.Sprintf(`<html><body><img src="img%d.jpg"/></body></html>`, i))},
			epubZipEntry{name: fmt.Sprintf("OEBPS/img%d.jpg", i), data: largeImg, method: zip.Store},
		)
	}
	opf := fmt.Sprintf(`<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Interleaved</dc:title><meta property="rendition:layout">pre-paginated</meta></metadata><manifest>%s</manifest><spine>%s</spine></package>`, manifest.String(), spine.String())
	entries = append(entries, epubZipEntry{name: "OEBPS/content.opf", data: []byte(opf)})
	entries = append(entries, payloadEntries...)
	raw := buildEPUBBytes(t, entries)

	book := insertTestEPUBBook(t, store, filepath.Join(dir, "lib"), "epub-inter", "s-inter", "Interleaved.epub", raw)
	counter := &countingEPUBReader{data: raw}
	svc.epub.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		return counter, int64(len(raw)), nil
	}

	pages, err := svc.ListPages(context.Background(), book)
	if err != nil {
		t.Fatalf("ListPages failed: %v", err)
	}
	if len(pages) != 10 {
		t.Fatalf("pages=%d want 10", len(pages))
	}
	_, totalBytesRead, _ := counter.stats()
	// Total archive is > 1 MiB (10 * 100 KiB images); indexing must read far less than half (only CD + OPF + tiny XHTMLs).
	if totalBytesRead > 256<<10 {
		t.Fatalf("interleaved EPUB read %d bytes during ListPages (archive=%d bytes), large images should not be downloaded", totalBytesRead, len(raw))
	}
}

func buildLightNovelEPUB(t *testing.T) ([]byte, []byte) {
	t.Helper()
	coverImg := makeTestJPEG(t, 20, 30, color.RGBA{180, 120, 40, 255})
	illusImg := makeTestJPEG(t, 24, 36, color.RGBA{40, 120, 180, 255})

	var manifest, spine strings.Builder
	manifest.WriteString(`<item id="cover-img" href="images/cover.jpg" media-type="image/jpeg" properties="cover-image"/>`)
	entries := []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip"), method: zip.Store},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
	}
	var xhtmls, images []epubZipEntry
	images = append(images, epubZipEntry{name: "OEBPS/images/cover.jpg", data: coverImg, method: zip.Store})

	// 8 color illustration XHTMLs
	for i := 1; i <= 8; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="ill-img-%d" href="images/ill%d.jpg" media-type="image/jpeg"/>`, i, i))
		manifest.WriteString(fmt.Sprintf(`<item id="ill-%d" href="text/ill%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="ill-%d"/>`, i))
		xhtmls = append(xhtmls, epubZipEntry{
			name: fmt.Sprintf("OEBPS/text/ill%d.xhtml", i),
			data: []byte(fmt.Sprintf(`<html><body><img src="../images/ill%d.jpg"/></body></html>`, i)),
		})
		images = append(images, epubZipEntry{name: fmt.Sprintf("OEBPS/images/ill%d.jpg", i), data: illusImg, method: zip.Store})
	}

	// 10 chapters totaling 20,000 CJK characters (2,000 runes per chapter)
	chapterBody := strings.Repeat("这是一段轻小说正文测试内容用于验证图文混排分类算法。", 84) // 24 * 84 = 2016 runes
	for i := 1; i <= 10; i++ {
		manifest.WriteString(fmt.Sprintf(`<item id="ch-%d" href="text/ch%d.xhtml" media-type="application/xhtml+xml"/>`, i, i))
		spine.WriteString(fmt.Sprintf(`<itemref idref="ch-%d"/>`, i))
		xhtmls = append(xhtmls, epubZipEntry{
			name: fmt.Sprintf("OEBPS/text/ch%d.xhtml", i),
			data: []byte(fmt.Sprintf(`<html><head><title>第%d章</title></head><body><h1>第%d章</h1><p>%s</p></body></html>`, i, i, chapterBody)),
		})
	}

	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>测试轻小说 第一卷</dc:title>
    <dc:creator>轻小说作者</dc:creator>
    <dc:publisher>电击文库测试</dc:publisher>
    <dc:description>带彩插的轻小说简介。</dc:description>
    <dc:language>zh-CN</dc:language>
  </metadata>
  <manifest>%s</manifest>
  <spine page-progression-direction="ltr">%s</spine>
</package>`, manifest.String(), spine.String())

	entries = append(entries, epubZipEntry{name: "OEBPS/content.opf", data: []byte(opf)})
	entries = append(entries, xhtmls...)
	entries = append(entries, images...)
	return buildEPUBBytes(t, entries), coverImg
}

func TestEPUBLightNovelReflowPersistenceAndForceImages(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	raw, coverImg := buildLightNovelEPUB(t)
	book := insertTestEPUBBook(t, store, filepath.Join(dir, "lib"), "ln-1", "s-ln", "LightNovel.epub", raw)

	counter := &countingEPUBReader{data: raw}
	var openCount atomic.Int32
	svc.epub.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		openCount.Add(1)
		return counter, int64(len(raw)), nil
	}
	coverSink := &testEPUBCoverSink{}
	svc.SetEPUBCoverSink(coverSink)

	ctx := context.Background()
	_, err := svc.ListPages(ctx, book)
	if !errors.Is(err, ErrEPUBReflowUnsupported) {
		t.Fatalf("1st ListPages err=%v want ErrEPUBReflowUnsupported", err)
	}
	if !bytes.Equal(coverSink.saved[book.ID], coverImg) {
		t.Fatalf("expected reflow EPUB cover extracted on first open")
	}

	fresh, err := store.BookByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.EPUBLayout != database.EPUBLayoutReflow || fresh.ReadingDirHint != "ltr" {
		t.Fatalf("unexpected persisted reflow state: %+v", fresh)
	}

	// Second ListPages must return ErrEPUBReflowUnsupported with 0 opens / 0 reads.
	prevOpens := openCount.Load()
	prevCalls, _, _ := counter.stats()
	_, err = svc.ListPages(ctx, fresh)
	if !errors.Is(err, ErrEPUBReflowUnsupported) {
		t.Fatalf("2nd ListPages err=%v want ErrEPUBReflowUnsupported", err)
	}
	afterCalls, _, _ := counter.stats()
	if openCount.Load() != prevOpens || afterCalls != prevCalls {
		t.Fatalf("2nd ListPages must do 0 opens/reads, got opens=%d->%d calls=%d->%d", prevOpens, openCount.Load(), prevCalls, afterCalls)
	}

	// Switching mode override to force_images extracts the 8 illustration pages.
	if err := store.SetBookEPUBModeOverride(ctx, book.ID, database.EPUBModeForceImages); err != nil {
		t.Fatal(err)
	}
	forced, err := store.BookByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := svc.ListPages(ctx, forced)
	if err != nil {
		t.Fatalf("force_images ListPages err=%v", err)
	}
	if len(pages) != 8 {
		t.Fatalf("force_images pages=%d want 8", len(pages))
	}
}

func TestEPUBDRMVsFontObfuscationAndInvalidNoZIPFallback(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	pageImg := makeTestJPEG(t, 20, 30, color.RGBA{50, 150, 50, 255})

	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Font Obfuscated Manga</dc:title>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>
    <item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/>
    <item id="img1" href="images/01.jpg" media-type="image/jpeg"/>
    <item id="f1" href="fonts/book.ttf" media-type="font/ttf"/>
    <item id="f2" href="fonts/adobe.otf" media-type="application/vnd.ms-opentype"/>
  </manifest>
  <spine page-progression-direction="rtl"><itemref idref="p1"/></spine>
</package>`

	fontEncXML := `<?xml version="1.0" encoding="UTF-8"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
  <enc:EncryptedData>
    <enc:EncryptionMethod Algorithm="http://www.idpf.org/2008/embedding"/>
    <enc:CipherData><enc:CipherReference URI="OEBPS/fonts/book.ttf"/></enc:CipherData>
  </enc:EncryptedData>
  <enc:EncryptedData>
    <enc:EncryptionMethod Algorithm="http://ns.adobe.com/pdf/enc#RC"/>
    <enc:CipherData><enc:CipherReference URI="OEBPS/fonts/adobe.otf"/></enc:CipherData>
  </enc:EncryptedData>
</encryption>`

	okRaw := buildEPUBBytes(t, []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip"), method: zip.Store},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
		{name: "META-INF/encryption.xml", data: []byte(fontEncXML)},
		{name: "OEBPS/content.opf", data: []byte(opf)},
		{name: "OEBPS/text/p1.xhtml", data: []byte(`<html><body><img src="../images/01.jpg"/></body></html>`)},
		{name: "OEBPS/images/01.jpg", data: pageImg, method: zip.Store},
		{name: "OEBPS/fonts/book.ttf", data: []byte("obfuscated-font-bytes")},
		{name: "OEBPS/fonts/adobe.otf", data: []byte("adobe-obfuscated-font")},
	})
	okBook := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-ok"), "epub-font-ok", "s-font", "FontOK.epub", okRaw)
	pages, err := svc.ListPages(ctx, okBook)
	if err != nil || len(pages) != 1 {
		t.Fatalf("font-obfuscated EPUB should succeed, got pages=%d err=%v", len(pages), err)
	}
	if p1, err := svc.ReadPage(ctx, okBook, 1); err != nil || !bytes.Equal(p1.Data, pageImg) {
		t.Fatalf("font-obfuscated EPUB ReadPage failed: %v", err)
	}

	drmEncXML := `<?xml version="1.0" encoding="UTF-8"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
  <enc:EncryptedData>
    <enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/>
    <enc:CipherData><enc:CipherReference URI="OEBPS/text/p1.xhtml"/></enc:CipherData>
  </enc:EncryptedData>
</encryption>`
	drmRaw := buildEPUBBytes(t, []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip"), method: zip.Store},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
		{name: "META-INF/encryption.xml", data: []byte(drmEncXML)},
		{name: "OEBPS/content.opf", data: []byte(opf)},
		{name: "OEBPS/text/p1.xhtml", data: []byte("encrypted-ciphertext")},
		{name: "OEBPS/images/01.jpg", data: pageImg, method: zip.Store},
	})
	drmBook := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-drm"), "epub-drm", "s-drm", "DRM.epub", drmRaw)
	_, err = svc.ListPages(ctx, drmBook)
	if !errors.Is(err, ErrEPUBDRMUnsupported) {
		t.Fatalf("DRM EPUB err=%v want ErrEPUBDRMUnsupported", err)
	}
	freshDRM, err := store.BookByID(ctx, drmBook.ID)
	if err != nil || freshDRM.EPUBLayout != database.EPUBLayoutDRM {
		t.Fatalf("expected persisted drm layout, got %+v err=%v", freshDRM, err)
	}

	// Corrupt EPUB (valid ZIP containing a JPG, but missing container.xml) must return ErrInvalidEPUB, NEVER fall back to ZIP!
	corruptRaw := buildEPUBBytes(t, []epubZipEntry{
		{name: "001.jpg", data: pageImg, method: zip.Store},
	})
	corruptBook := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-bad"), "epub-bad", "s-bad", "Broken.epub", corruptRaw)
	_, err = svc.ListPages(ctx, corruptBook)
	if !errors.Is(err, ErrInvalidEPUB) {
		t.Fatalf("corrupt EPUB err=%v want ErrInvalidEPUB (must not fall back to ZIP)", err)
	}
}

func TestEPUBOPFMetadataBackfillRespectsLocks(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	raw, _ := buildLightNovelEPUB(t)
	book := insertTestEPUBBook(t, store, filepath.Join(dir, "lib"), "ln-meta", "s-meta", "NovelMeta.epub", raw)

	// Lock publisher before extraction to ensure OPF backfill never overwrites locked fields.
	lockedPub := "Manual Locked Publisher"
	lockTrue := true
	seriesRec, err := store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PatchSeriesMetadata(ctx, seriesRec, database.SeriesMetadataPatch{
		Publisher:     &lockedPub,
		PublisherLock: &lockTrue,
	}); err != nil {
		t.Fatal(err)
	}

	status, err := svc.ExtractBookComicInfo(ctx, book)
	if err != nil {
		t.Fatalf("ExtractBookComicInfo failed: %v", err)
	}
	if status != ComicInfoParsed {
		t.Fatalf("status=%q want %q", status, ComicInfoParsed)
	}
	bMeta, ok, err := store.BookMetadataByID(ctx, book.ID)
	if err != nil || !ok {
		t.Fatalf("BookMetadataByID ok=%v err=%v", ok, err)
	}
	if bMeta.Title != "测试轻小说 第一卷" || bMeta.Summary != "带彩插的轻小说简介。" || len(bMeta.Authors) != 1 || bMeta.Authors[0].Name != "轻小说作者" {
		t.Fatalf("unexpected backfilled book metadata: %+v", bMeta)
	}
	series, err := store.SeriesByID(ctx, book.SeriesID)
	if err != nil {
		t.Fatal(err)
	}
	sMeta, err := store.SeriesMetadataByID(ctx, series)
	if err != nil {
		t.Fatal(err)
	}
	if sMeta.Publisher != lockedPub {
		t.Fatalf("locked publisher overwritten: got %q want %q", sMeta.Publisher, lockedPub)
	}
	if sMeta.Language != "zh-CN" || sMeta.Summary != "带彩插的轻小说简介。" {
		t.Fatalf("unexpected backfilled series metadata: %+v", sMeta)
	}
}

func TestVolumePrefetchSkipsColdEPUB(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	if err := store.SetSetting(ctx, "volume_index_prefetch_enabled", "true"); err != nil {
		t.Fatal(err)
	}
	libDir := filepath.Join(dir, "lib")
	raw, _ := buildLightNovelEPUB(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	libID := "lib-pf"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, libID, "Prefetch Lib", "local:"+libID, libDir, now, now); err != nil {
		t.Fatal(err)
	}
	_, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-pf',?,'s-pf','PF','Lib/PF',2,?,?,'scan1')`, libID, now, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(libDir, "s-pf"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "s-pf", "Vol02.epub"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-pf-1','s-pf',?,'s-pf/Vol01.cbz','s-pf','Vol01.cbz',100,'',1,?,?,'scan1'),
      ('b-pf-2','s-pf',?,'s-pf/Vol02.epub','s-pf','Vol02.epub',?,'',2,?,?,'scan1')`,
		libID, now, now, libID, len(raw), now, now)
	if err != nil {
		t.Fatal(err)
	}

	var epubOpens atomic.Int32
	svc.epub.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		epubOpens.Add(1)
		return &countingEPUBReader{data: raw}, int64(len(raw)), nil
	}

	b1, err := store.BookByID(ctx, "b-pf-1")
	if err != nil {
		t.Fatal(err)
	}
	svc.PrefetchNextVolumeIndex(b1, 10, 10)
	// Drain prefetcher worker by closing cleanly.
	svc.volumePrefetch.Close()
	if epubOpens.Load() != 0 {
		t.Fatalf("PrefetchNextVolumeIndex opened cold EPUB %d times, want 0", epubOpens.Load())
	}
	if _, ok, err := store.ArchiveIndexRaw(ctx, "b-pf-2"); err != nil || ok {
		t.Fatalf("cold EPUB must remain unindexed after prefetch, ok=%v err=%v", ok, err)
	}
}

func TestEPUBUnionLibraryDelegationAndStateSync(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	comicRaw, _, firstPageImg, _ := buildClustered200PageMangaEPUB(t)
	lnRaw, _ := buildLightNovelEPUB(t)

	rootA := filepath.Join(dir, "layerA")
	rootB := filepath.Join(dir, "layerB")
	for _, pair := range []struct {
		libID, root, sID, bID string
		raw                   []byte
	}{
		{"lib-ua", rootA, "s-ua", "b-ua", comicRaw},
		{"lib-ub", rootB, "s-ub", "b-ub", lnRaw},
	} {
		if err := os.MkdirAll(filepath.Join(pair.root, "Work"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pair.root, "Work", "Vol01.epub"), pair.raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, pair.libID, pair.libID, "local:"+pair.libID, pair.root, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,'Work','Work','Root/Work',1,?,?,'scan1')`, pair.sID, pair.libID, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,'Work/Vol01.epub','Work','Vol01.epub',?,'',1,?,?,'scan1')`, pair.bID, pair.sID, pair.libID, len(pair.raw), now, now); err != nil {
			t.Fatal(err)
		}
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionEPUB", true, []string{"lib-ua", "lib-ub"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	books, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(books) != 1 {
		t.Fatalf("union books=%d err=%v", len(books), err)
	}
	uBook := books[0]

	pages, err := svc.ListPages(ctx, uBook)
	if err != nil || len(pages) != 200 {
		t.Fatalf("union EPUB ListPages=%d err=%v", len(pages), err)
	}
	p1, err := svc.ReadPage(ctx, uBook, 1)
	if err != nil || !bytes.Equal(p1.Data, firstPageImg) {
		t.Fatalf("union EPUB ReadPage(1) mismatch, err=%v", err)
	}
	fresh, err := store.BookByID(ctx, uBook.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.EPUBLayout != database.EPUBLayoutComic || fresh.ReadingDirHint != "rtl" || fresh.PageCount != 200 {
		t.Fatalf("unexpected union EPUB synced state: layout=%q dir=%q pages=%d", fresh.EPUBLayout, fresh.ReadingDirHint, fresh.PageCount)
	}
}

func TestEPUBEncryptedDeflateOPFDetectedAsDRMAndCorruptSidecarOPFIgnored(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	pageImg := makeTestJPEG(t, 20, 30, color.RGBA{90, 60, 210, 255})

	// 1. DRM EPUB whose OPF itself is XML-encrypted and stored with Method=Deflate raw ciphertext.
	// parsePackage must NOT speculatively decompress the OPF before parsing META-INF/encryption.xml.
	opfEncXML := `<?xml version="1.0" encoding="UTF-8"?>
<encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#">
  <enc:EncryptedData>
    <enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/>
    <enc:CipherData><enc:CipherReference URI="OEBPS/content.opf"/></enc:CipherData>
  </enc:EncryptedData>
</encryption>`
	var drmBuf bytes.Buffer
	zw := zip.NewWriter(&drmBuf)
	writeEntry := func(name string, data []byte, method uint16) {
		t.Helper()
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry("mimetype", []byte("application/epub+zip"), zip.Store)
	writeEntry("META-INF/container.xml", []byte(stdContainerXML), zip.Deflate)
	// Place raw ciphertext OPF right next to container.xml with Method=Deflate and bogus CRC/uncompressed size.
	ciphertext := []byte{0xff, 0x00, 0xaa, 0x55, 0xde, 0xad, 0xbe, 0xef, 0x13, 0x37, 0x42, 0x99, 0x77, 0x88, 0x66, 0x11}
	rawOPF, err := zw.CreateRaw(&zip.FileHeader{
		Name:               "OEBPS/content.opf",
		Method:             zip.Deflate,
		CompressedSize64:   uint64(len(ciphertext)),
		UncompressedSize64: 512,
		CRC32:              0xdeadbeef,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawOPF.Write(ciphertext); err != nil {
		t.Fatal(err)
	}
	writeEntry("META-INF/encryption.xml", []byte(opfEncXML), zip.Deflate)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	drmBook := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-drm-opf"), "epub-drm-opf", "s-drm-opf", "EncryptedOPF.epub", drmBuf.Bytes())
	_, err = svc.ListPages(ctx, drmBook)
	if !errors.Is(err, ErrEPUBDRMUnsupported) {
		t.Fatalf("encrypted Deflate OPF err=%v, want ErrEPUBDRMUnsupported", err)
	}
	freshDRM, err := store.BookByID(ctx, drmBook.ID)
	if err != nil {
		t.Fatal(err)
	}
	if freshDRM.EPUBLayout != database.EPUBLayoutDRM || freshDRM.EPUBLayoutVersion != BookVersion(freshDRM) {
		t.Fatalf("expected persisted drm layout for encrypted OPF, got layout=%q version=%q", freshDRM.EPUBLayout, freshDRM.EPUBLayoutVersion)
	}

	// 2. Non-DRM EPUB with an unrelated corrupt .opf next to container.xml must still parse cleanly
	// because container.xml points to the valid OEBPS/content.opf.
	validOPF := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Sidecar Resilient Manga</dc:title>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>
    <item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/>
    <item id="img1" href="images/01.jpg" media-type="image/jpeg"/>
  </manifest>
  <spine page-progression-direction="rtl"><itemref idref="p1"/></spine>
</package>`
	var sidecarBuf bytes.Buffer
	zw2 := zip.NewWriter(&sidecarBuf)
	writeEntry2 := func(name string, data []byte, method uint16) {
		t.Helper()
		w, err := zw2.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry2("mimetype", []byte("application/epub+zip"), zip.Store)
	writeEntry2("META-INF/container.xml", []byte(stdContainerXML), zip.Deflate)
	rawBroken, err := zw2.CreateRaw(&zip.FileHeader{
		Name:               "OEBPS/unused-corrupt.opf",
		Method:             zip.Deflate,
		CompressedSize64:   uint64(len(ciphertext)),
		UncompressedSize64: 256,
		CRC32:              0x12345678,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawBroken.Write(ciphertext); err != nil {
		t.Fatal(err)
	}
	writeEntry2("OEBPS/content.opf", []byte(validOPF), zip.Deflate)
	writeEntry2("OEBPS/text/p1.xhtml", []byte(`<html><body><img src="../images/01.jpg"/></body></html>`), zip.Deflate)
	writeEntry2("OEBPS/images/01.jpg", pageImg, zip.Store)
	if err := zw2.Close(); err != nil {
		t.Fatal(err)
	}

	sidecarBook := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-sidecar"), "epub-sidecar", "s-sidecar", "SidecarOK.epub", sidecarBuf.Bytes())
	pages, err := svc.ListPages(ctx, sidecarBook)
	if err != nil || len(pages) != 1 {
		t.Fatalf("EPUB with unrelated corrupt .opf should succeed, got pages=%d err=%v", len(pages), err)
	}
}

func TestEPUBUnionForceImagesConsistencyAfterUpperLayerOverride(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)

	lnLowRaw, _ := buildLightNovelEPUB(t)
	lnTopRaw, _ := buildLightNovelEPUB(t)

	rootTop := filepath.Join(dir, "layerTop")
	rootLow := filepath.Join(dir, "layerLow")
	for _, pair := range []struct{ libID, root string }{
		{"lib-fi-top", rootTop},
		{"lib-fi-low", rootLow},
	} {
		if err := os.MkdirAll(filepath.Join(pair.root, "Work"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES(?,?,'local',?,?,1,?,?)`, pair.libID, pair.libID, "local:"+pair.libID, pair.root, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rootLow, "Work", "Novel.epub"), lnLowRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-fi-low','lib-fi-low','Work','Work','Root/Work',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-fi-low','s-fi-low','lib-fi-low','Work/Novel.epub','Work','Novel.epub',?,'',1,?,?,'scan1')`, len(lnLowRaw), now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionForceImages", true, []string{"lib-fi-top", "lib-fi-low"})
	if err != nil {
		t.Fatal(err)
	}
	uBooks, _, err := store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{unionLib.ID}, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books=%d err=%v", len(uBooks), err)
	}
	uBook := uBooks[0]

	if err := store.SetBookEPUBModeOverride(ctx, uBook.ID, database.EPUBModeForceImages); err != nil {
		t.Fatal(err)
	}
	uBook, err = store.BookByID(ctx, uBook.ID)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := svc.ListPages(ctx, uBook)
	if err != nil || len(pages) != 8 {
		t.Fatalf("union force_images ListPages=%d err=%v, want 8", len(pages), err)
	}

	// Add a new upper-layer file (with default empty epub_mode_override) overriding the lower layer.
	if err := os.WriteFile(filepath.Join(rootTop, "Work", "Novel.epub"), lnTopRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-fi-top','lib-fi-top','Work','Work','Root/Work',1,?,?,'scan1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-fi-top','s-fi-top','lib-fi-top','Work/Novel.epub','Work','Novel.epub',?,'',1,?,?,'scan1')`, len(lnTopRaw), now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RefreshUnionLibrary(ctx, unionLib.ID); err != nil {
		t.Fatal(err)
	}
	uBook, err = store.BookByID(ctx, uBook.ID)
	if err != nil {
		t.Fatal(err)
	}
	pages, err = svc.ListPages(ctx, uBook)
	if err != nil || len(pages) != 8 {
		t.Fatalf("upper-layer replaced union force_images ListPages=%d err=%v, want 8", len(pages), err)
	}
	if _, err := svc.ReadPage(ctx, uBook, 1); err != nil {
		t.Fatalf("ReadPage(1) after upper-layer replacement failed: %v", err)
	}
	freshTop, err := store.BookByIDAny(ctx, "b-fi-top")
	if err != nil {
		t.Fatal(err)
	}
	if freshTop.EPUBModeOverride != database.EPUBModeForceImages || freshTop.EPUBLayout != database.EPUBLayoutComic {
		t.Fatalf("expected upper-layer source aligned to force_images+comic, got %+v", freshTop)
	}
}

func TestEPUBConcurrentModeSwitchDuringProbeDoesNotOverwriteState(t *testing.T) {
	store, svc, dir := newTestEPUBEnv(t)
	ctx := context.Background()
	raw, _ := buildLightNovelEPUB(t)
	book := insertTestEPUBBook(t, store, filepath.Join(dir, "lib-race"), "ln-race", "s-race", "RaceNovel.epub", raw)

	entered := make(chan struct{})
	release := make(chan struct{})
	var firstOpen atomic.Bool
	svc.epub.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		if firstOpen.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return &countingEPUBReader{data: raw}, int64(len(raw)), nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := svc.ListPages(ctx, book)
		done <- err
	}()

	<-entered
	// Concurrently switch the book to force_images while the auto probe is still running.
	if err := store.SetBookEPUBModeOverride(ctx, book.ID, database.EPUBModeForceImages); err != nil {
		close(release)
		t.Fatalf("SetBookEPUBModeOverride: %v", err)
	}
	close(release)

	if err := <-done; !errors.Is(err, ErrEPUBReflowUnsupported) {
		t.Fatalf("in-flight auto probe err=%v, want ErrEPUBReflowUnsupported", err)
	}

	// Verify the stale auto probe did NOT overwrite books.epub_layout or zip_indexes.
	afterRace, err := store.BookByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterRace.EPUBModeOverride != database.EPUBModeForceImages ||
		afterRace.EPUBLayout != "" || afterRace.EPUBLayoutVersion != "" || afterRace.ReadingDirHint != "" {
		t.Fatalf("stale auto probe clobbered force_images state: %+v", afterRace)
	}
	if rawIdx, ok, err := store.ArchiveIndexRaw(ctx, book.ID); err != nil || ok {
		t.Fatalf("stale auto probe clobbered zip_indexes: ok=%v raw=%q err=%v", ok, rawIdx, err)
	}

	// Next probe under force_images extracts all 8 illustrations cleanly.
	pages, err := svc.ListPages(ctx, afterRace)
	if err != nil || len(pages) != 8 {
		t.Fatalf("subsequent force_images ListPages=%d err=%v, want 8", len(pages), err)
	}
	finalBook, err := store.BookByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finalBook.EPUBLayout != database.EPUBLayoutComic || finalBook.PageCount != 8 {
		t.Fatalf("expected comic layout with 8 pages, got %+v", finalBook)
	}
}

func TestUnionZeroSizeEPUBProbeCalibratesLogicalBookCoverAndLayout(t *testing.T) {
	ctx := t.Context()
	store, svc, dir := newTestEPUBEnv(t)

	coverJPG := makeTestJPEG(t, 40, 60, color.RGBA{R: 200, G: 60, B: 40, A: 255})
	page1JPG := makeTestJPEG(t, 40, 60, color.RGBA{R: 40, G: 160, B: 200, A: 255})
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Union Calibrated EPUB</dc:title>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>
    <item id="cov" href="images/cover.jpg" media-type="image/jpeg" properties="cover-image"/>
    <item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/>
    <item id="img1" href="images/001.jpg" media-type="image/jpeg"/>
  </manifest>
  <spine page-progression-direction="rtl">
    <itemref idref="p1"/>
  </spine>
</package>`
	p1HTML := `<?xml version="1.0" encoding="UTF-8"?><html xmlns="http://www.w3.org/1999/xhtml"><body><img src="../images/001.jpg"/></body></html>`
	raw := buildEPUBBytes(t, []epubZipEntry{
		{name: "mimetype", data: []byte("application/epub+zip")},
		{name: "META-INF/container.xml", data: []byte(stdContainerXML)},
		{name: "OEBPS/content.opf", data: []byte(opf)},
		{name: "OEBPS/images/cover.jpg", data: coverJPG},
		{name: "OEBPS/images/001.jpg", data: page1JPG},
		{name: "OEBPS/text/p1.xhtml", data: []byte(p1HTML)},
	})

	physRoot := filepath.Join(dir, "phys_epub")
	physRel := filepath.Join("UnionEPUBSeries", "Vol01.epub")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(physRoot, physRel)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(physRoot, physRel), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_phys_ue", Name: "PhysUE", ProviderType: database.ProviderLocal,
		RootCID: "local:" + physRoot, RootPath: physRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_phys_ue','lib_phys_ue','UnionEPUBSeries','UnionEPUBSeries','PhysUE/UnionEPUBSeries',1,?,?,'scan')`,
		now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_phys_ue','s_phys_ue','lib_phys_ue',?,'UnionEPUBSeries','Vol01.epub',0,0,1,'',1,?,?,'scan')`,
		filepath.ToSlash(physRel), now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionEPUB", true, []string{"lib_phys_ue"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var unionBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, unionLib.ID).Scan(&unionBookID); err != nil {
		t.Fatalf("query union book: %v", err)
	}
	unionBook, err := store.BookByIDAny(ctx, unionBookID)
	if err != nil {
		t.Fatal(err)
	}
	if unionBook.Size != 0 {
		t.Fatalf("expected initial union book size 0, got %d", unionBook.Size)
	}

	// Track exact database.Book snapshots passed to SaveEPUBCover.
	var (
		sinkMu    sync.Mutex
		savedBook = make(map[string]database.Book)
	)
	sink := &recordingEPUBCoverSink{
		onSave: func(book database.Book, data []byte) {
			sinkMu.Lock()
			savedBook[book.ID] = book
			sinkMu.Unlock()
		},
	}
	svc.SetEPUBCoverSink(sink)

	pages, err := svc.ListPages(WithoutComicInfoCaching(ctx), unionBook)
	if err != nil || len(pages) != 1 {
		t.Fatalf("ListPages(unionBook) = (len=%d, err=%v), want 1 page", len(pages), err)
	}

	afterUnion, err := store.BookByIDAny(ctx, unionBookID)
	if err != nil {
		t.Fatal(err)
	}
	if afterUnion.Size != int64(len(raw)) || afterUnion.NeedSizeCalibration {
		t.Fatalf("union book not calibrated: size=%d want=%d needCal=%v", afterUnion.Size, len(raw), afterUnion.NeedSizeCalibration)
	}
	if afterUnion.EPUBLayout != database.EPUBLayoutComic || afterUnion.EPUBLayoutVersion != BookVersion(afterUnion) {
		t.Fatalf("union EPUB layout/version mismatch: layout=%q version=%q want=%q",
			afterUnion.EPUBLayout, afterUnion.EPUBLayoutVersion, BookVersion(afterUnion))
	}

	sinkMu.Lock()
	gotLogical, okLogical := savedBook[unionBookID]
	sinkMu.Unlock()
	if !okLogical {
		t.Fatal("expected SaveEPUBCover to be invoked for union logical book")
	}
	if gotLogical.Size != int64(len(raw)) || BookVersion(gotLogical) != BookVersion(afterUnion) {
		t.Fatalf("SaveEPUBCover received stale logical book version: got size=%d (%q), want size=%d (%q)",
			gotLogical.Size, BookVersion(gotLogical), afterUnion.Size, BookVersion(afterUnion))
	}
}

type recordingEPUBCoverSink struct {
	onSave func(database.Book, []byte)
}

func (s *recordingEPUBCoverSink) NeedsEPUBCover(context.Context, database.Book) bool { return true }
func (s *recordingEPUBCoverSink) SaveEPUBCover(_ context.Context, book database.Book, data []byte) error {
	if s.onSave != nil {
		s.onSave(book, data)
	}
	return nil
}
