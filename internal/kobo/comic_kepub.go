package kobo

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// ErrComicHasNoPages is returned when a comic archive yields zero convertible pages.
var ErrComicHasNoPages = errors.New("comic has no pages")

const (
	comicPageMapEntry         = "META-INF/mangaalpha-pages.json"
	epubMimetype              = "application/epub+zip"
	maxCapturedFirstPageBytes = 16 << 20
	epubContainer             = `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`
)

// PageSource calls beforePage before reading each original page, then calls
// visit once with the image. Both callbacks run synchronously in page order.
type PageSource func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error

type ComicMeta struct {
	ID, Title, Author, Language string
	Modified                    time.Time
}

func writeMimetype(zw *zip.Writer) error {
	w, err := zw.CreateRaw(&zip.FileHeader{Name: "mimetype", Method: zip.Store, CRC32: crc32.ChecksumIEEE([]byte(epubMimetype)), CompressedSize64: uint64(len(epubMimetype)), UncompressedSize64: uint64(len(epubMimetype))})
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, epubMimetype)
	return err
}

func writeEPUBEntry(zw *zip.Writer, name, content string) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, content)
	return err
}

func xmlText(value string) string {
	var out bytes.Buffer
	_ = xml.EscapeText(&out, []byte(value))
	return out.String()
}

// ConvertComicToKepub writes fixed-layout EPUB3 to dst. A caller publishing a
// file should commit it only after this function succeeds.
func ConvertComicToKepub(ctx context.Context, dst io.Writer, meta ComicMeta, device database.KoboDevice,
	source PageSource, wait func(context.Context) error,
) error {
	return convertComicToKepub(ctx, dst, meta, device, source, wait, nil)
}

func convertComicToKepub(ctx context.Context, dst io.Writer, meta ComicMeta, device database.KoboDevice,
	source PageSource, wait func(context.Context) error, savePageMap func([]int) error,
) error {
	return convertComicToKepubWithFirstPage(ctx, dst, meta, device, source, wait, savePageMap, nil)
}

func convertComicToKepubWithFirstPage(ctx context.Context, dst io.Writer, meta ComicMeta, device database.KoboDevice,
	source PageSource, wait func(context.Context) error, savePageMap func([]int) error, onFirstPage func([]byte),
) error {
	model, err := ResolveModel(device)
	if err != nil {
		return err
	}
	if device.Gamma == 0 {
		device.Gamma = 1
	}
	direction := "rtl"
	if strings.EqualFold(device.ReadingDirection, "LTR") {
		direction = "ltr"
	}
	usePNG := comicUsesPNG(model, device)
	zw := zip.NewWriter(dst)
	if err := writeMimetype(zw); err != nil {
		return err
	}
	if err := writeEPUBEntry(zw, "META-INF/container.xml", epubContainer); err != nil {
		return err
	}
	sourcePage := 0
	var pageMap []int
	var firstPageBytes []byte
	captureFirstPage := onFirstPage != nil
	err = source(ctx, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if wait != nil {
			return wait(ctx)
		}
		return nil
	}, func(page archive.ConversionPage) error {
		sourcePage++
		if captureFirstPage && sourcePage == 1 && len(page.Data) > 0 && len(page.Data) <= maxCapturedFirstPageBytes {
			firstPageBytes = append([]byte(nil), page.Data...)
		}
		src, err := decodeComicPage(page)
		if err != nil {
			return err
		}
		bounds := src.Bounds()
		if device.CropMargins {
			bounds, err = cropComicMarginsCtx(ctx, src, bounds)
			if err != nil {
				return err
			}
		}
		parts := comicParts(bounds, device.SpreadMode, direction)
		if captureFirstPage && sourcePage == 1 && len(firstPageBytes) == 0 &&
			(!device.IsColor || (!model.IsColor && !model.PreserveOriginal) || len(parts) > 1 || (len(parts) == 1 && parts[0].rotation != 0)) {
			var buf bytes.Buffer
			if encErr := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 82}); encErr == nil &&
				buf.Len() > 0 && buf.Len() <= maxCapturedFirstPageBytes {
				firstPageBytes = buf.Bytes()
			}
		}
		for _, part := range parts {
			if err := ctx.Err(); err != nil {
				return err
			}
			if device.CropMargins && len(parts) > 1 {
				part.bounds, err = cropComicMarginsCtx(ctx, src, part.bounds)
				if err != nil {
					return err
				}
			}
			img, err := processComicImageCtx(ctx, src, part, model, device)
			if err != nil {
				return err
			}
			pageMap = append(pageMap, sourcePage)
			wantCapture := captureFirstPage && len(pageMap) == 1 && len(firstPageBytes) == 0
			encoded, err := writeComicPage(zw, len(pageMap), img, direction, usePNG, wantCapture)
			if err != nil {
				return err
			}
			if wantCapture && len(encoded) > 0 && len(encoded) <= maxCapturedFirstPageBytes {
				firstPageBytes = encoded
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(pageMap) == 0 {
		return ErrComicHasNoPages
	}
	if len(pageMap) != sourcePage {
		data, err := json.Marshal(pageMap)
		if err != nil {
			return err
		}
		if err := writeEPUBEntry(zw, comicPageMapEntry, string(data)); err != nil {
			return err
		}
	}
	if err := writeComicPackage(zw, meta, len(pageMap), direction, usePNG); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if len(pageMap) != sourcePage && savePageMap != nil {
		if err := savePageMap(pageMap); err != nil {
			return err
		}
	}
	if onFirstPage != nil && len(firstPageBytes) > 0 {
		onFirstPage(firstPageBytes)
	}
	return nil
}

func decodeComicPage(page archive.ConversionPage) (image.Image, error) {
	if page.Rendered != nil {
		return page.Rendered, nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(page.Data))
	if err != nil {
		return nil, fmt.Errorf("comic page image header: %w", err)
	}
	// Cap decoded source memory before allocating. Output has a tighter cap.
	if config.Width < 1 || config.Height < 1 || max(config.Width, config.Height) > 32768 ||
		config.Width > 64_000_000/config.Height {
		return nil, archive.ErrPageTooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(page.Data))
	if err != nil {
		return nil, fmt.Errorf("decode comic page: %w", err)
	}
	return img, nil
}

func writeComicPage(zw *zip.Writer, number int, img image.Image, direction string, usePNG, captureEncoded bool) ([]byte, error) {
	ext := "jpg"
	if usePNG {
		ext = "png"
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("OEBPS/images/%d.%s", number, ext), Method: zip.Store})
	if err != nil {
		return nil, err
	}
	encodeImg := func(dst io.Writer) error {
		if usePNG {
			return (&png.Encoder{CompressionLevel: png.DefaultCompression}).Encode(dst, img)
		}
		return jpeg.Encode(dst, img, &jpeg.Options{Quality: 82})
	}
	var captured []byte
	if captureEncoded {
		var buf bytes.Buffer
		if err := encodeImg(&buf); err != nil {
			return nil, err
		}
		captured = buf.Bytes()
		if _, err := w.Write(captured); err != nil {
			return nil, err
		}
	} else {
		if err := encodeImg(w); err != nil {
			return nil, err
		}
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	xhtml := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" dir="%s"><head><title>%d</title><meta name="viewport" content="width=%d, height=%d"/><style>@page{margin:0}html,body{margin:0;padding:0;width:100%%;height:100%%;text-align:center}img{display:block;margin:0 auto}</style></head><body><div id="book-columns"><div id="book-inner"><span class="koboSpan" id="kobo.1.1"><img src="images/%d.%s" width="%d" height="%d" alt="Page %d"/></span></div></div></body></html>`,
		direction, number, width, height, number, ext, width, height, number)
	return captured, writeEPUBEntry(zw, fmt.Sprintf("OEBPS/page-%d.xhtml", number), xhtml)
}

func writeComicPackage(zw *zip.Writer, meta ComicMeta, count int, direction string, usePNG bool) error {
	if meta.Language == "" {
		meta.Language = "und"
	}
	if meta.Modified.IsZero() {
		meta.Modified = time.Unix(0, 0)
	}
	title, id := xmlText(meta.Title), xmlText(meta.ID)
	if title == "" {
		title = "Comic"
	}
	if id == "" {
		id = title
	}
	ext, mediaType := "jpg", "image/jpeg"
	if usePNG {
		ext, mediaType = "png", "image/png"
	}
	var manifest, spine strings.Builder
	if meta.Author != "" {
		fmt.Fprintf(&manifest, "<dc:creator>%s</dc:creator>", xmlText(meta.Author))
	}
	fmt.Fprintf(&manifest, `<meta property="dcterms:modified">%s</meta><meta property="rendition:layout">pre-paginated</meta><meta property="rendition:spread">none</meta></metadata>
<manifest><item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/><item id="ncx" href="toc.ncx" media-type="application/x-dtbncx+xml"/>`,
		meta.Modified.UTC().Format("2006-01-02T15:04:05Z"))
	for n := 1; n <= count; n++ {
		cover := ""
		if n == 1 {
			cover = ` properties="cover-image"`
		}
		fmt.Fprintf(&manifest, `<item id="image%d" href="images/%d.%s" media-type="%s"%s/><item id="page%d" href="page-%d.xhtml" media-type="application/xhtml+xml"/>`, n, n, ext, mediaType, cover, n, n)
		fmt.Fprintf(&spine, `<itemref idref="page%d"/>`, n)
	}
	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="book-id" prefix="rendition: http://www.idpf.org/vocab/rendition/#"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:identifier id="book-id">%s</dc:identifier><dc:title>%s</dc:title><dc:language>%s</dc:language>%s</manifest><spine toc="ncx" page-progression-direction="%s">%s</spine></package>`, id, title, xmlText(meta.Language), manifest.String(), direction, spine.String())
	if err := writeEPUBEntry(zw, "OEBPS/content.opf", opf); err != nil {
		return err
	}
	if err := writeEPUBEntry(zw, "OEBPS/nav.xhtml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops"><head><title>%s</title></head><body><nav epub:type="toc" id="toc"><h1>Contents</h1><ol><li><a href="page-1.xhtml">%s</a></li></ol></nav></body></html>`, title, title)); err != nil {
		return err
	}
	return writeEPUBEntry(zw, "OEBPS/toc.ncx", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/" version="2005-1"><head><meta name="dtb:uid" content="%s"/><meta name="dtb:depth" content="1"/><meta name="dtb:totalPageCount" content="0"/><meta name="dtb:maxPageNumber" content="0"/></head><docTitle><text>%s</text></docTitle><navMap><navPoint id="start" playOrder="1"><navLabel><text>%s</text></navLabel><content src="page-1.xhtml"/></navPoint></navMap></ncx>`, id, title, title))
}

// readComicPageMap reads only the generated KePub, without opening the source comic.
func readComicPageMap(file string) []int {
	zr, err := zip.OpenReader(file)
	if err != nil {
		return nil
	}
	defer zr.Close()
	count := 0
	for _, entry := range zr.File {
		if strings.HasPrefix(entry.Name, "OEBPS/page-") && strings.HasSuffix(entry.Name, ".xhtml") {
			count++
		}
		if entry.Name != comicPageMapEntry || entry.UncompressedSize64 > 4<<20 {
			continue
		}
		data, err := readEPUBEntry(entry, 4<<20)
		if err != nil {
			return nil
		}
		var pages []int
		if json.Unmarshal(data, &pages) != nil || len(pages) == 0 || pages[0] != 1 {
			return nil
		}
		for i := 1; i < len(pages); i++ {
			if pages[i] < pages[i-1] || pages[i] > pages[i-1]+1 {
				return nil
			}
		}
		return pages
	}
	// An unsplit conversion preserves the original XHTML names and page order.
	pages := make([]int, count)
	for i := range pages {
		pages[i] = i + 1
	}
	return pages
}

func ComicSplitsSpreads(device database.KoboDevice) bool {
	return device.SpreadMode != "keep" && device.SpreadMode != "rotate"
}
