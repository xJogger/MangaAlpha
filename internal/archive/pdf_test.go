package archive

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
)

func pdfFixtureStream(dict string, data []byte) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

type pdfFixture struct {
	bytes.Buffer
	offsets []int
}

func newPDFFixture() *pdfFixture {
	p := &pdfFixture{offsets: []int{0}}
	p.WriteString("%PDF-1.5\n")
	return p
}

func (p *pdfFixture) add(object string) {
	p.offsets = append(p.offsets, 0)
	p.set(len(p.offsets)-1, object)
}

func (p *pdfFixture) set(n int, object string) {
	p.offsets[n] = p.Len()
	fmt.Fprintf(p, "%d 0 obj\n%s\nendobj\n", n, object)
}

func (p *pdfFixture) classic(trailer string) int {
	at := p.Len()
	fmt.Fprintf(p, "xref\n0 %d\n0000000000 65535 f \n", len(p.offsets))
	for _, offset := range p.offsets[1:] {
		if offset == 0 {
			p.WriteString("0000000000 00000 f \n")
		} else {
			fmt.Fprintf(p, "%010d 00000 n \n", offset)
		}
	}
	fmt.Fprintf(p, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(p.offsets), trailer, at)
	return at
}

func pdfFixtureBase(content, resource, inherited string) *pdfFixture {
	p := newPDFFixture()
	p.add("<< /Type /Catalog /Pages 2 0 R >>")
	p.add(fmt.Sprintf("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] %s %s >>", resource, inherited))
	if content == "" {
		p.add("<< /Type /Page /Parent 2 0 R >>")
	} else {
		p.add("<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>")
		p.add(pdfFixtureStream("", []byte(content)))
	}
	return p
}

func pdfFixtureJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 3))
	for y := range 3 {
		for x := range 2 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(50 + x*180), G: uint8(y * 100), A: 255})
		}
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, img, nil); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func pdfFixtureFlate(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zlib.NewWriter(&b)
	if _, err := z.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pdfFixtureReader(t *testing.T, raw []byte) *pdfReader {
	t.Helper()
	return &pdfReader{ctx: t.Context(), source: bytes.NewReader(raw), size: int64(len(raw)), remaining: pdfParseBudget}
}

func pdfFixtureFast(t *testing.T, raw []byte, page int) ([]byte, string) {
	t.Helper()
	reader := pdfFixtureReader(t, raw)
	doc, err := openPDF(reader)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := doc.pageIndex()
	if err != nil || page < 1 || page > len(entries) {
		t.Fatalf("page %d, index %+v, err=%v", page, entries, err)
	}
	data, mime, err := fastPDFPage(reader, entries[page-1].PDF, page)
	if err != nil {
		t.Fatal(err)
	}
	return data, mime
}

func TestPDFJPEGAndIndexPersistence(t *testing.T) {
	t.Parallel()
	jpg := pdfFixtureJPEG(t)
	p := pdfFixtureBase("q 0 0 200 300 re W n 200 0 0 300 0 0 cm /I#6d Do Q",
		"/Resources << /XObject << /Im 5 0 R >> >>", "")
	p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", jpg))
	p.classic("")
	store, service, book, file := comicInfoFixture(t, "")
	book = replaceComicInfoArchive(t, store, book, file, "scan.PDF", p.Bytes())

	pages, err := service.ListPages(t.Context(), book)
	if err != nil || len(pages) != 1 || pages[0].PDF.Object != 3 || pages[0].PDF.Version != pdfIndexVersion {
		t.Fatalf("pages=%+v err=%v", pages, err)
	}
	got, err := service.ReadPage(t.Context(), book, 1)
	if err != nil || got.Entry.MimeType != "image/jpeg" || !bytes.Equal(got.Data, jpg) {
		t.Fatalf("direct JPEG differs, media=%s err=%v", got.Entry.MimeType, err)
	}
	if service.pdf.renderer.pool != nil {
		t.Fatal("PDFium initialized for a direct JPEG")
	}
	if _, ok, err := store.BookMetadataByID(t.Context(), book.ID); err != nil || ok {
		t.Fatalf("PDF extraction enqueued ComicInfo, found=%v err=%v", ok, err)
	}
	if _, ok, err := store.ArchiveIndexRawForVersion(t.Context(), book.ID, bookVersion(book)); err != nil || !ok {
		t.Fatalf("index persisted=%v err=%v", ok, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListPages(t.Context(), book); err != nil {
		t.Fatalf("cached index reopened PDF: %v", err)
	}
	if status, changed, err := service.ExtractBookComicInfoWithOptions(t.Context(), book, true); err != nil || changed || status != ComicInfoSkippedUnsupported {
		t.Fatalf("PDF ComicInfo status=%q changed=%v err=%v", status, changed, err)
	}
	stats, err := service.pdf.cache.Stats(t.Context())
	if err != nil || stats[1].Files != 0 {
		t.Fatalf("direct JPEG was cached: %+v, %v", stats, err)
	}
}

func TestPDFFlateColorsAndRotate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, space, params string
		raw                 []byte
		topLeft, topRight   color.Color
	}{
		{"rgb-tiff", "/DeviceRGB", "/Predictor 2 /Columns 2 /Colors 3",
			[]byte{10, 20, 30, 20, 20, 20, 60, 70, 80, 20, 20, 20, 120, 130, 140, 20, 20, 20},
			color.RGBA{120, 130, 140, 255}, color.RGBA{10, 20, 30, 255}},
		{"gray-png", "/DeviceGray", "/Predictor 15 /Columns 2",
			[]byte{1, 10, 5, 2, 50, 50, 0, 120, 140}, color.Gray{120}, color.Gray{10}},
		{"indexed", "[/Indexed /DeviceRGB 2 <ff000000ff000000ff>]", "",
			[]byte{0, 1, 0, 1, 2, 1}, color.RGBA{0, 0, 255, 255}, color.RGBA{255, 0, 0, 255}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pdfFixtureBase("q 200 0 0 300 0 0 cm /Img Do Q", "/Resources << /XObject << /Img 5 0 R >> >>", "/Rotate 90")
			p.add(pdfFixtureStream(fmt.Sprintf("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace %s /Filter /FlateDecode /DecodeParms << %s >>", tc.space, tc.params), pdfFixtureFlate(t, tc.raw)))
			p.classic("")
			data, mime := pdfFixtureFast(t, p.Bytes(), 1)
			img, format, err := image.Decode(bytes.NewReader(data))
			if err != nil || format != "png" || mime != "image/png" || img.Bounds().Dx() != 3 || img.Bounds().Dy() != 2 {
				t.Fatalf("rotate/encoding result %v %q %q %v", img, format, mime, err)
			}
			if color.RGBAModel.Convert(img.At(0, 0)) != color.RGBAModel.Convert(tc.topLeft) ||
				color.RGBAModel.Convert(img.At(2, 0)) != color.RGBAModel.Convert(tc.topRight) {
				t.Fatalf("unexpected rotated pixels %v %v", img.At(0, 0), img.At(2, 0))
			}
		})
	}
}

func TestPDFFlatePackedSamples(t *testing.T) {
	t.Parallel()
	const gray = "/DeviceGray"
	const indexed = "[/Indexed /DeviceRGB 3 <ff000000ff000000ffff00ff>]"
	const indexed16 = "[/Indexed /DeviceGray 15 <000102030405060708090a0b0c0d0e0f>]"
	for _, tc := range []struct {
		name, space, options, inherited string
		bits, width, height             int
		raw                             []byte
		wantSize                        image.Point
		wantRGB                         []uint32
	}{
		{"gray 1", gray, "", "", 1, 3, 2, []byte{0x5f, 0xbf},
			image.Pt(3, 2), []uint32{0, 0xffffff, 0, 0xffffff, 0, 0xffffff}},
		{"gray 1 inverted", gray, "/Decode [1 0]", "", 1, 3, 2, []byte{0x5f, 0xbf},
			image.Pt(3, 2), []uint32{0xffffff, 0, 0xffffff, 0, 0xffffff, 0}},
		{"gray 2", gray, "", "", 2, 3, 2, []byte{0x1b, 0xe7},
			image.Pt(3, 2), []uint32{0, 0x555555, 0xaaaaaa, 0xffffff, 0xaaaaaa, 0x555555}},
		{"gray 4", gray, "", "", 4, 3, 2, []byte{0x01, 0x7e, 0xf8, 0x2f},
			image.Pt(3, 2), []uint32{0, 0x111111, 0x777777, 0xffffff, 0x888888, 0x222222}},
		{"indexed 1", indexed, "/Decode [0 1]", "", 1, 3, 1, []byte{0xa0},
			image.Pt(3, 1), []uint32{0x00ff00, 0xff0000, 0x00ff00}},
		{"indexed 2", indexed, "/Decode [0 3]", "", 2, 3, 2, []byte{0x1b, 0xe7},
			image.Pt(3, 2), []uint32{0xff0000, 0x00ff00, 0x0000ff, 0xff00ff, 0x0000ff, 0x00ff00}},
		// Sub and Up filters reconstruct rows 0x01234f and 0xfedcba.
		{"indexed 4 png predictor rotated", indexed16, "/Decode [0 15] /DecodeParms << /Predictor 15 /Columns 5 /Colors 1 /BitsPerComponent 4 >>",
			"/Rotate 90", 4, 5, 2, []byte{1, 0x01, 0x22, 0x2c, 2, 0xfd, 0xb9, 0x6b},
			image.Pt(2, 5), []uint32{0x0f0f0f, 0, 0x0e0e0e, 0x010101, 0x0d0d0d, 0x020202, 0x0c0c0c, 0x030303, 0x0b0b0b, 0x040404}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pdfFixtureBase("200 0 0 300 0 0 cm /Im Do", "/Resources << /XObject << /Im 5 0 R >> >>", tc.inherited)
			dict := fmt.Sprintf("/Subtype /Image /Width %d /Height %d /BitsPerComponent %d /ColorSpace %s /Filter /FlateDecode %s",
				tc.width, tc.height, tc.bits, tc.space, tc.options)
			p.add(pdfFixtureStream(dict, pdfFixtureFlate(t, tc.raw)))
			p.classic("")
			data, mime := pdfFixtureFast(t, p.Bytes(), 1)
			img, format, err := image.Decode(bytes.NewReader(data))
			if err != nil || format != "png" || mime != "image/png" || img.Bounds().Size() != tc.wantSize {
				t.Fatalf("packed PNG: image=%v format=%q MIME=%q err=%v", img, format, mime, err)
			}
			for i, want := range tc.wantRGB {
				x, y := i%tc.wantSize.X, i/tc.wantSize.X
				r, g, b, a := img.At(x, y).RGBA()
				if got := r>>8<<16 | g>>8<<8 | b>>8; got != want || a != 0xffff {
					t.Fatalf("pixel (%d,%d) = #%06x, alpha %04x, want #%06x opaque", x, y, got, a, want)
				}
			}
		})
	}
}

func TestPDFFlatePackedFallback(t *testing.T) {
	t.Parallel()
	store, service, book, file := comicInfoFixture(t, "")
	for _, tc := range []struct {
		name, dict, placement string
		raw                   []byte
	}{
		{"palette index out of range", "/ColorSpace [/Indexed /DeviceRGB 1 <ff000000ff00>]", "200 0 0 300 0 0", []byte{0xc0}},
		{"predictor bit depth mismatch", "/ColorSpace /DeviceGray /DecodeParms << /Predictor 15 /Columns 3 /Colors 1 /BitsPerComponent 1 >>",
			"200 0 0 300 0 0", []byte{0, 0x60}},
		{"placement outside tolerance", "/ColorSpace /DeviceGray", "199.4 0 0 300 0.6 0", []byte{0x18}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pdfFixtureBase(tc.placement+" cm /Im Do", "/Resources << /XObject << /Im 5 0 R >> >>", "")
			p.add(pdfFixtureStream("/Subtype /Image /Width 3 /Height 1 /BitsPerComponent 2 /Filter /FlateDecode "+tc.dict, pdfFixtureFlate(t, tc.raw)))
			p.classic("")
			reader := pdfFixtureReader(t, p.Bytes())
			doc, err := openPDF(reader)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := doc.pageIndex()
			if err != nil || len(entries) != 1 {
				t.Fatalf("index: %v, %v", entries, err)
			}
			if _, _, err := fastPDFPage(reader, entries[0].PDF, 1); !errors.Is(err, errPDFSyntax) {
				t.Fatalf("fast path accepted unsupported packed image: %v", err)
			}
			fixture := replaceComicInfoArchive(t, store, book, file, "packed.pdf", p.Bytes())
			page, err := service.ReadPage(t.Context(), fixture, 1)
			if err != nil || page.Entry.MimeType != "image/jpeg" || service.pdf.renderer.pool == nil {
				t.Fatalf("fallback: MIME=%q err=%v", page.Entry.MimeType, err)
			}
			if _, err := jpeg.DecodeConfig(bytes.NewReader(page.Data)); err != nil {
				t.Fatalf("fallback did not produce JPEG: %v", err)
			}
		})
	}
}

func pdfFixtureBits(bits string) []byte {
	data := make([]byte, (len(bits)+7)/8)
	for i, b := range bits {
		if b == '1' {
			data[i/8] |= 1 << (7 - i%8)
		}
	}
	return data
}

func TestPDFCCITT(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		k    int
		bits string
		want color.Gray
	}{
		{"group3", 0, "000000000001" + "10011" + "000000000001" + strings.Repeat("000000000001", 5), color.Gray{255}},
		{"group4", -1, "001" + "00110101" + "000101" + "000000000001000000000001", color.Gray{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pdfFixtureBase("200 0 0 300 0 0 cm /Im Do", "/Resources << /XObject << /Im 5 0 R >> >>", "")
			p.add(pdfFixtureStream(fmt.Sprintf("/Subtype /Image /Width 8 /Height 1 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K %d /Columns 8 /Rows 1 >>", tc.k), pdfFixtureBits(tc.bits)))
			p.classic("")
			data, mime := pdfFixtureFast(t, p.Bytes(), 1)
			img, _, err := image.Decode(bytes.NewReader(data))
			if err != nil || mime != "image/png" || img.Bounds().Dx() != 8 || color.GrayModel.Convert(img.At(0, 0)) != tc.want {
				t.Fatalf("CCITT result %v %q %v", img, mime, err)
			}
		})
	}
}

func TestPDFCrossReferenceStreamsAndRevisions(t *testing.T) {
	t.Parallel()
	for _, hybrid := range []bool{false, true} {
		t.Run(fmt.Sprintf("hybrid=%t", hybrid), func(t *testing.T) {
			p := newPDFFixture()
			objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] >>", "<< /Type /Page /Parent 2 0 R >>"}
			var header, content strings.Builder
			for i, object := range objects {
				fmt.Fprintf(&header, "%d %d ", i+1, content.Len())
				fmt.Fprintln(&content, object)
			}
			p.offsets = append(p.offsets, 0, 0, 0)
			p.add(pdfFixtureStream(fmt.Sprintf("/Type /ObjStm /N 3 /First %d /Filter /FlateDecode", header.Len()), pdfFixtureFlate(t, []byte(header.String()+content.String()))))
			xrefAt := p.Len()
			var xref []byte
			for i := range 6 {
				var row [8]byte // PNG predictor byte + 7 byte xref entry.
				switch i {
				case 0:
					binary.BigEndian.PutUint16(row[6:], 65535)
				case 1, 2, 3:
					row[1] = 2
					binary.BigEndian.PutUint32(row[2:], 4)
					binary.BigEndian.PutUint16(row[6:], uint16(i-1))
				case 4, 5:
					row[1] = 1
					at := xrefAt
					if i == 4 {
						at = p.offsets[4]
					}
					binary.BigEndian.PutUint32(row[2:], uint32(at))
				}
				xref = append(xref, row[:]...)
			}
			p.add(pdfFixtureStream("/Type /XRef /Size 6 /Root 1 0 R /W [1 4 2] /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 7 >>", pdfFixtureFlate(t, xref)))
			previous := xrefAt
			if hybrid {
				previous = p.classic(fmt.Sprintf("/XRefStm %d", xrefAt))
			} else {
				fmt.Fprintf(p, "startxref\n%d\n%%%%EOF\n", xrefAt)
			}
			data, _ := pdfFixtureFast(t, p.Bytes(), 1)
			if b, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || b.Width >= b.Height {
				t.Fatalf("initial blank size=%+v err=%v", b, err)
			}
			pageAt := p.Len()
			fmt.Fprint(p, "3 0 obj\n<< /Type /Page /Parent 2 0 R /Rotate -90 >>\nendobj\n")
			next := p.Len()
			fmt.Fprintf(p, "xref\n3 1\n%010d 00000 n \ntrailer\n<< /Size 6 /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", pageAt, previous, next)
			data, _ = pdfFixtureFast(t, p.Bytes(), 1)
			if b, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || b.Width <= b.Height {
				t.Fatalf("incremental blank size=%+v err=%v", b, err)
			}
			cyclic := p.Len()
			fmt.Fprintf(p, "xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 6 /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", cyclic, cyclic)
			if _, err := openPDF(pdfFixtureReader(t, p.Bytes())); !errors.Is(err, ErrInvalidPDF) {
				t.Fatalf("accepted cyclic cross-reference: %v", err)
			}
		})
	}
}

func TestPDFNestedFormsAndBlank(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{6, 12} {
		t.Run(fmt.Sprint(depth), func(t *testing.T) {
			jpg := pdfFixtureJPEG(t)
			p := newPDFFixture()
			p.add("<< /Type /Catalog /Pages 2 0 R >>")
			p.add("<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 200 300] /Resources << /XObject << /F 6 0 R >> >> >>")
			p.add("<< /Type /Page /Parent 2 0 R /Contents 5 0 R >>")
			p.add("<< /Type /Page /Parent 2 0 R >>")
			p.add(pdfFixtureStream("", []byte("q /F Do Q")))
			for i := range depth {
				body := "q /F Do Q"
				if i == depth-1 {
					body = "q 200 0 0 300 0 0 cm /F Do Q"
				}
				p.add(pdfFixtureStream(fmt.Sprintf("/Subtype /Form /BBox [0 0 200 300] /Resources << /XObject << /F %d 0 R >> >>", i+7), []byte(body)))
			}
			p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", jpg))
			p.classic("")
			if data, _ := pdfFixtureFast(t, p.Bytes(), 1); !bytes.Equal(data, jpg) {
				t.Fatal("nested image was not returned verbatim")
			}
			data, _ := pdfFixtureFast(t, p.Bytes(), 2)
			img, err := jpeg.Decode(bytes.NewReader(data))
			if err != nil || img.Bounds().Dx() != 766 || img.Bounds().Dy() != 1150 || color.GrayModel.Convert(img.At(0, 0)) != (color.Gray{255}) {
				t.Fatalf("blank result=%v err=%v", img, err)
			}
		})
	}
}

type pdfCountingReader struct {
	io.ReaderAt
	bytes  int
	ranges [][2]int64
}

func (r *pdfCountingReader) ReadAt(p []byte, off int64) (int, error) {
	r.bytes += len(p)
	r.ranges = append(r.ranges, [2]int64{off, off + int64(len(p))})
	return r.ReaderAt.ReadAt(p, off)
}

func TestPDFReadsOnlyTargetRanges(t *testing.T) {
	t.Parallel()
	jpg := pdfFixtureJPEG(t)
	p := newPDFFixture()
	p.add("<< /Type /Catalog /Pages 2 0 R >>")
	p.add("<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 200 300] >>")
	p.add("<< /Type /Page /Parent 2 0 R /Contents 5 0 R /Resources << /XObject << /Im 6 0 R >> >> >>")
	p.add("<< /Type /Page /Parent 2 0 R /Contents 7 0 R /Resources << /XObject << /Im 8 0 R >> >> >>")
	p.add(pdfFixtureStream("", []byte("200 0 0 300 0 0 cm /Im Do")))
	imageDict := "/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode"
	p.add(pdfFixtureStream(imageDict, jpg))
	p.add(pdfFixtureStream("", []byte("200 0 0 300 0 0 cm /Im Do")))
	p.Write(bytes.Repeat([]byte{'\n'}, 1<<20))
	p.add(pdfFixtureStream(imageDict, make([]byte, 8<<20)))
	unrelated := [2]int64{int64(p.offsets[8]), int64(p.Len())}
	p.Write(bytes.Repeat([]byte{'\n'}, 1<<20))
	p.classic("")
	store, service, book, file := comicInfoFixture(t, "")
	book = replaceComicInfoArchive(t, store, book, file, "large.pdf", p.Bytes())
	count := &pdfCountingReader{ReaderAt: bytes.NewReader(p.Bytes())}
	service.pdf.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
		return noopCloseReaderAt{count}, int64(p.Len()), nil
	}
	entries, err := service.ListPages(t.Context(), book)
	if err != nil || len(entries) != 2 || count.bytes > 16<<10 {
		t.Fatalf("index touched %d bytes, pages=%d, err=%v", count.bytes, len(entries), err)
	}
	page, err := service.ReadPage(t.Context(), book, 1)
	if err != nil || !bytes.Equal(page.Data, jpg) || count.bytes > 32<<10 {
		t.Fatalf("page touched %d bytes, err=%v", count.bytes, err)
	}
	for _, r := range count.ranges {
		if r[0] < unrelated[1] && r[1] > unrelated[0] {
			t.Fatalf("read %v touched unrelated image %v", r, unrelated)
		}
	}
}

const (
	pdfScatteredPages  = 8
	pdfScatteredWidth  = 400
	pdfScatteredHeight = 500
)

func pdfScatteredPixel(page, x, y int) byte {
	return byte(page*17 + x*3 + y*5)
}

func pdfFixtureScattered(t *testing.T, balanced bool, rootCount int) *pdfFixture {
	t.Helper()
	p := newPDFFixture()
	p.Reset()
	p.WriteString("%PDF-1.4\n")
	firstImage := 3
	if balanced {
		firstImage += 2
	}
	p.offsets = make([]int, firstImage+3*pdfScatteredPages)
	var kids, left, right strings.Builder
	pad := func(block int) {
		p.Write(bytes.Repeat([]byte{'\n'}, block*pdfIndexRangeBlockSize-p.Len()))
	}
	for i := range pdfScatteredPages {
		pad(2*i + 1)
		imageRef, contentRef, pageRef := firstImage+3*i, firstImage+3*i+1, firstImage+3*i+2
		raw := make([]byte, pdfScatteredWidth*pdfScatteredHeight)
		for y := range pdfScatteredHeight {
			for x := range pdfScatteredWidth {
				raw[y*pdfScatteredWidth+x] = pdfScatteredPixel(i+1, x, y)
			}
		}
		var compressed bytes.Buffer
		z, err := zlib.NewWriterLevel(&compressed, zlib.NoCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := z.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		dict := fmt.Sprintf("/Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /ColorSpace /DeviceGray /Filter /FlateDecode",
			pdfScatteredWidth, pdfScatteredHeight)
		p.set(imageRef, pdfFixtureStream(dict, compressed.Bytes()))
		content := "q 200 0 0 300 0 0 cm /Im Do Q"
		if i == 6 {
			content += " 1 0 0 rg 10 10 20 20 re f"
		}
		p.set(contentRef, pdfFixtureStream("", []byte(content)))
		parent := 2
		if balanced {
			if i < pdfScatteredPages/2 {
				parent = 3
				fmt.Fprintf(&left, "%d 0 R ", pageRef)
			} else {
				parent = 4
				fmt.Fprintf(&right, "%d 0 R ", pageRef)
			}
		}
		fmt.Fprintf(&kids, "%d 0 R ", pageRef)
		p.set(pageRef, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /Contents %d 0 R /Resources << /XObject << /Im %d 0 R >> >> >>",
			parent, contentRef, imageRef))
	}
	pad(2 * pdfScatteredPages)
	p.set(1, "<< /Type /Catalog /Pages 2 0 R >>")
	const inherited = "/CropBox [0 0 200 300] /Rotate 90"
	if balanced {
		p.set(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [3 0 R 4 0 R] /MediaBox [0 0 220 320] >>", rootCount))
		p.set(3, fmt.Sprintf("<< /Type /Pages /Parent 2 0 R /Count 4 /Kids [%s] %s >>", left.String(), inherited))
		p.set(4, fmt.Sprintf("<< /Type /Pages /Parent 2 0 R /Count 4 /Kids [%s] %s >>", right.String(), inherited))
	} else {
		p.set(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s] /MediaBox [0 0 220 320] %s >>", rootCount, kids.String(), inherited))
	}
	p.WriteString(strings.Repeat("\n", 2048)) // Keep the startxref search inside the tail block.
	p.classic("")
	return p
}

func TestPDFScatteredPagesReadOnlyTargetBlocks(t *testing.T) {
	t.Parallel()
	for _, topology := range []string{"flat", "balanced"} {
		t.Run(topology, func(t *testing.T) {
			p := pdfFixtureScattered(t, topology == "balanced", pdfScatteredPages)
			store, service, book, file := comicInfoFixture(t, "")
			book = replaceComicInfoArchive(t, store, book, file, "scattered.pdf", p.Bytes())
			count := &pdfCountingReader{ReaderAt: bytes.NewReader(p.Bytes())}
			service.pdf.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
				size := int64(p.Len())
				return &pdfRangeReader{ReaderAtCloser: noopCloseReaderAt{count}, size: size,
					blockSize: pdfIndexRangeBlockSize, remaining: 256 << 20}, size, nil
			}
			assertBlocks := func(page int) {
				t.Helper()
				tail := int64(p.offsets[1])
				target := int64(2*page-1) * pdfIndexRangeBlockSize
				seen := make(map[int64]bool)
				for _, r := range count.ranges {
					if r[0] != target && r[0] != tail {
						t.Fatalf("page %d: unexpected range %v, allowed starts %d and %d", page, r, target, tail)
					}
					seen[r[0]] = true
				}
				if !seen[target] || !seen[tail] {
					t.Fatalf("page %d: missing target or tail read: %v", page, count.ranges)
				}
				count.ranges = nil
			}
			entries, err := service.ListPages(t.Context(), book)
			if err != nil || len(entries) != pdfScatteredPages {
				t.Fatalf("index: pages=%d err=%v", len(entries), err)
			}
			first := entries[0].PDF
			if first.Object == 0 || first.Lazy || first.Rotate != 90 || first.Box != (pdfBox{0, 0, 200, 300}) {
				t.Fatalf("missing first leaf or inherited placement: %+v", first)
			}
			for i, entry := range entries[1:] {
				if !entry.PDF.Lazy || entry.PDF.Object != 0 || entry.Number != i+2 || entry.PDF.Version != 1 {
					t.Fatalf("page %d: unexpected lazy index %+v", i+2, entry.PDF)
				}
			}
			assertBlocks(1)

			const target = 6
			page, err := service.ReadPage(t.Context(), book, target)
			if err != nil || page.Entry.MimeType != "image/png" || service.pdf.renderer.pool != nil {
				t.Fatalf("direct read: MIME=%q err=%v", page.Entry.MimeType, err)
			}
			assertBlocks(target)
			img, format, err := image.Decode(bytes.NewReader(page.Data))
			if err != nil || format != "png" || img.Bounds().Size() != image.Pt(pdfScatteredHeight, pdfScatteredWidth) {
				t.Fatalf("rotated page: image=%v format=%q err=%v", img, format, err)
			}
			for y := range pdfScatteredWidth {
				for x := range pdfScatteredHeight {
					want := color.Gray{Y: pdfScatteredPixel(target, y, pdfScatteredHeight-1-x)}
					if got := color.GrayModel.Convert(img.At(x, y)); got != want {
						t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got, want)
					}
				}
			}
			if topology == "balanced" {
				page, err := service.ReadPage(t.Context(), book, 7)
				if err != nil || page.Entry.MimeType != "image/jpeg" || service.pdf.renderer.pool == nil {
					t.Fatalf("lazy PDFium fallback: MIME=%q err=%v", page.Entry.MimeType, err)
				}
				img, err := jpeg.Decode(bytes.NewReader(page.Data))
				if err != nil || img.Bounds().Dx() <= img.Bounds().Dy() {
					t.Fatalf("rotated render: image=%v err=%v", img, err)
				}
				r, g, b, _ := img.At(40, 40).RGBA()
				if r < 50_000 || g > 7_000 || b > 7_000 {
					t.Fatalf("fallback lost vector overlay: RGB=(%d,%d,%d)", r, g, b)
				}
			}
		})
	}
}

func TestPDFScatteredPagesInvalidCounts(t *testing.T) {
	t.Parallel()
	t.Run("invalid root count uses eager index", func(t *testing.T) {
		p := pdfFixtureScattered(t, false, 0)
		doc, err := openPDF(pdfFixtureReader(t, p.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		entries, err := doc.pageIndex()
		if err != nil || len(entries) != pdfScatteredPages {
			t.Fatalf("eager fallback: pages=%d err=%v", len(entries), err)
		}
		for _, entry := range entries {
			if entry.PDF.Lazy || entry.PDF.Object == 0 {
				t.Fatalf("page %d lacks an eager entry: %+v", entry.Number, entry.PDF)
			}
		}
	})
	t.Run("missing subtree count prevents lazy probe", func(t *testing.T) {
		p := pdfFixtureScattered(t, true, pdfScatteredPages)
		doc, err := openPDF(pdfFixtureReader(t, p.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		left, err := doc.dictionary(pdfRef{3, 0})
		if err != nil {
			t.Fatal(err)
		}
		delete(left, "Count")
		entries, err := doc.pageIndex()
		if err != nil || len(entries) != pdfScatteredPages || entries[1].PDF.Lazy {
			t.Fatalf("eager fallback: pages=%d err=%v", len(entries), err)
		}
	})
	t.Run("phantom page rejected", func(t *testing.T) {
		const phantom = pdfScatteredPages + 1
		p := pdfFixtureScattered(t, true, phantom)
		store, service, book, file := comicInfoFixture(t, "")
		book = replaceComicInfoArchive(t, store, book, file, "mismatched.pdf", p.Bytes())
		entries, err := service.ListPages(t.Context(), book)
		if err != nil || len(entries) != phantom || !entries[phantom-1].PDF.Lazy {
			t.Fatalf("index: pages=%d err=%v", len(entries), err)
		}
		if _, _, err := fastPDFPage(pdfFixtureReader(t, p.Bytes()), entries[phantom-1].PDF, phantom); !errors.Is(err, errPDFSyntax) {
			t.Fatalf("fast lookup accepted nonexistent page: %v", err)
		}
		if _, err := service.ReadPage(t.Context(), book, phantom); !errors.Is(err, ErrInvalidPDF) {
			t.Fatalf("service did not reject nonexistent page: %v", err)
		}
	})
}

func TestPDFScatteredPagesProbeReturnsRangeError(t *testing.T) {
	t.Parallel()
	p := pdfFixtureScattered(t, false, pdfScatteredPages)
	size := int64(p.Len())
	rangeReader := &pdfRangeReader{
		ReaderAtCloser: noopCloseReaderAt{bytes.NewReader(p.Bytes())},
		size:           size,
		blockSize:      pdfIndexRangeBlockSize,
		remaining:      size - int64(p.offsets[1]), // Allow only the tail block.
	}
	reader := &pdfReader{ctx: t.Context(), source: rangeReader, size: size, remaining: pdfParseBudget}
	doc, err := openPDF(reader)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := doc.pageIndex()
	if !errors.Is(err, ErrPageTooLarge) || len(entries) != 0 {
		t.Fatalf("page-one probe: pages=%d err=%v", len(entries), err)
	}
}

func TestPDFPageAtFallsThroughToSubtrees(t *testing.T) {
	t.Parallel()
	p := newPDFFixture()
	p.add("<< /Type /Catalog /Pages 2 0 R >>")
	p.add("<< /Type /Pages /Kids 7 0 R /Count 8 0 R /MediaBox [0 0 200 300] >>")
	p.add("<< /Type /Pages /Parent 2 0 R /Kids [] /Count 0 >>")
	p.add("<< /Type /Pages /Parent 2 0 R /Kids [5 0 R 6 0 R] /Count 2 /Rotate -90 >>")
	p.add("<< /Type /Page /Parent 4 0 R >>")
	p.add("<< /Type /Page /Parent 4 0 R >>")
	p.add("[3 0 R 4 0 R]")
	p.add("2")
	p.classic("")
	doc, err := openPDF(pdfFixtureReader(t, p.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		index, err := doc.pageAt(n)
		if err != nil || index.Object != n+4 || index.Rotate != 270 || index.Box != (pdfBox{0, 0, 200, 300}) {
			t.Fatalf("page %d: index=%+v err=%v", n, index, err)
		}
	}
	child, err := doc.dictionary(pdfRef{4, 0})
	if err != nil {
		t.Fatal(err)
	}
	child["Kids"] = pdfArray{pdfRef{2, 0}, pdfRef{6, 0}}
	if _, err := doc.pageAt(1); !errors.Is(err, errPDFSyntax) {
		t.Fatalf("cyclic path accepted: %v", err)
	}
}

func TestPDFRenderAndCache(t *testing.T) {
	t.Parallel()
	jpg := pdfFixtureJPEG(t)
	p := pdfFixtureBase("q 200 0 0 300 0 0 cm /Im Do Q BT /F 24 Tf 20 250 Td (PDF fixture) Tj ET 1 0 0 rg 10 10 20 20 re f",
		"/Resources << /XObject << /Im 5 0 R >> /Font << /F 6 0 R >> >>", "/Rotate 90")
	p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", jpg))
	p.add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	p.classic("")
	store, service, book, file := comicInfoFixture(t, "")
	book = replaceComicInfoArchive(t, store, book, file, "electronic.pdf", p.Bytes())
	if _, err := service.ListPages(t.Context(), book); err != nil || service.pdf.renderer.pool != nil {
		t.Fatalf("index warmed up PDFium, err=%v", err)
	}
	var wg sync.WaitGroup
	results := make([]PageData, 4)
	for i := range results {
		wg.Go(func() {
			page, err := service.ReadPage(t.Context(), book, 1)
			if err != nil {
				t.Errorf("render: %v", err)
			}
			results[i] = page
		})
	}
	wg.Wait()
	decoded, err := jpeg.Decode(bytes.NewReader(results[0].Data))
	if err != nil || decoded.Bounds().Dx() <= decoded.Bounds().Dy() || decoded.Bounds().Dx() > 2200 || bytes.Equal(results[0].Data, jpg) {
		t.Fatalf("rendered page is invalid: %v", err)
	}
	for _, page := range results[1:] {
		if !bytes.Equal(results[0].Data, page.Data) {
			t.Fatal("concurrent reads produced differing JPEGs")
		}
	}
	r, g, b, _ := decoded.At(40, 40).RGBA()
	if r < 50_000 || g > 7_000 || b > 7_000 {
		t.Fatalf("rendered page lost rotated red vector overlay: RGB=(%d,%d,%d)", r, g, b)
	}
	if service.pdf.renderer.pool == nil {
		t.Fatal("complex page did not initialize PDFium")
	}
	stats, err := service.pdf.cache.Stats(t.Context())
	if err != nil || stats[1].Files != 1 || stats[1].Bytes != int64(len(results[0].Data)) {
		t.Fatalf("PDF page not recorded in cache: %+v err=%v", stats, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	got, err := service.ReadPage(t.Context(), book, 1)
	if err != nil || !bytes.Equal(got.Data, results[0].Data) {
		t.Fatalf("cache hit opened original document or renderer, err=%v", err)
	}
	if err := service.pdf.cache.DeleteBookPages(t.Context(), []string{book.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = service.ReadPage(t.Context(), book, 1)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted book page cache is still serving the old render: %v", err)
	}
	stats, err = service.pdf.cache.Stats(t.Context())
	if err != nil || stats[1].Files != 0 || stats[1].Bytes != 0 {
		t.Fatalf("deleted render still recorded in cache: %+v err=%v", stats, err)
	}
	service.Close()
	if service.pdf.renderer.pool != nil {
		t.Fatal("archive Close retained PDFium pool")
	}
}

func TestPDFPasswordHandling(t *testing.T) {
	t.Parallel()
	renderer := newPDFRenderer()
	t.Cleanup(renderer.close)
	s := &pdfService{renderer: renderer}
	t.Run("owner-only", func(t *testing.T) {
		raw := pdffixture.Encrypted(t, "")
		pages, err := s.buildIndex(pdfFixtureReader(t, raw))
		if err != nil || len(pages) != 1 || pages[0].PDF.Object != 0 {
			t.Fatalf("owner-only PDF: pages=%v err=%v", pages, err)
		}
		data, err := renderer.render(pdfFixtureReader(t, raw), 1)
		if _, decodeErr := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil || decodeErr != nil {
			t.Fatalf("owner-only render=%v, decode=%v", err, decodeErr)
		}
	})
	t.Run("opening-password", func(t *testing.T) {
		_, err := s.buildIndex(pdfFixtureReader(t, pdffixture.Encrypted(t, "fixture reader")))
		if !errors.Is(err, ErrEncryptedPDF) || isArchivePasswordError(err) {
			t.Fatalf("encrypted PDF returned %v", err)
		}
	})
	t.Run("range-error", func(t *testing.T) {
		ctx := t.Context()
		_, err := s.buildIndex(&pdfReader{ctx: ctx, source: pdfErrorReader{}, size: 10000, remaining: pdfParseBudget})
		if !errors.Is(err, ErrRangeNotSupported) {
			t.Fatalf("remote server without Range returned %v", err)
		}
	})
}

type pdfErrorReader struct{}

func (pdfErrorReader) ReadAt([]byte, int64) (int, error) { return 0, ErrRangeNotSupported }

func TestPDFNeverFallsBackToZIP(t *testing.T) {
	t.Parallel()
	_, service, book, _ := comicInfoFixture(t, "")
	book.Name = "misnamed.pdf"
	if _, err := service.ListPages(t.Context(), book); !errors.Is(err, ErrInvalidPDF) {
		t.Fatalf("PDF extension fell back to ZIP: %v", err)
	}
}

func TestPDFSingleImageGraphicsState(t *testing.T) {
	t.Parallel()
	const fullPage = "200 0 0 300 0 0 cm /Im Do"
	const neutral = "/Type /ExtGState /ca 1 /CA 1 /BM /Normal /SMask /None /AIS false /SA true /LW 2 /LC 1 /LJ 2 /ML 4 /RI /RelativeColorimetric"
	original := pdfFixtureJPEG(t)
	store, service, book, file := comicInfoFixture(t, "")

	for _, tc := range []struct {
		name, state, content, group string
		fast                        bool
	}{
		{name: "neutral state", state: neutral, content: "/GS gs " + fullPage, fast: true},
		{name: "colors", content: "/DeviceGray cs 0.5 sc /DeviceRGB CS 0 0 0 SC /DeviceRGB cs 0 0 0 scn /DeviceGray CS 1 SCN " + fullPage, fast: true},
		{name: "rounded placement", content: "199.8 0 0 300.2 0 0 cm /Im Do", fast: true},
		{name: "fill opacity", state: "/ca 0.5", content: "/GS gs " + fullPage},
		{name: "stroke opacity", state: "/CA 0.5", content: "/GS gs " + fullPage},
		{name: "blend", state: "/BM /Multiply", content: "/GS gs " + fullPage},
		{name: "soft mask", state: "/SMask << /S /Alpha /G 8 0 R >>", content: "/GS gs " + fullPage},
		{name: "clipped", content: "10 10 180 280 re W n " + fullPage},
		{name: "rounded clipping", content: "0.2 0 199.8 300 re W n " + fullPage},
		{name: "letterbox", content: "180 0 0 280 10 10 cm /Im Do"},
		{name: "vector", content: "q " + fullPage + " Q 1 0 0 rg 10 10 20 20 re f"},
		{name: "visible text", content: "q " + fullPage + " Q BT /F 24 Tf 20 250 Td (PDF fixture) Tj ET"},
		{name: "page group", content: fullPage, group: "/Group << /S /Transparency /CS /DeviceRGB >>"},
		{name: "form group", content: "/Form Do"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPDFFixture()
			p.add("<< /Type /Catalog /Pages 2 0 R >>")
			p.add("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] >>")
			p.add("<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /XObject << /Im 5 0 R /Form 9 0 R >> /ExtGState << /GS 6 0 R >> /Font << /F 7 0 R >> >> " + tc.group + " >>")
			p.add(pdfFixtureStream("", []byte(tc.content)))
			p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", original))
			p.add("<< " + tc.state + " >>")
			p.add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
			p.add(pdfFixtureStream("/Subtype /Form /BBox [0 0 200 300] /Group << /S /Transparency /CS /DeviceGray >> /Resources << >>",
				[]byte("0.5 g 0 0 100 300 re f")))
			p.add(pdfFixtureStream("/Subtype /Form /BBox [0 0 200 300] /Group << /S /Transparency /CS /DeviceRGB >> /Resources << /XObject << /Im 5 0 R >> >>",
				[]byte(fullPage)))
			p.classic("")
			// Give every synthetic replacement its own archive and render version.
			fixture := replaceComicInfoArchive(t, store, book, file, "scan.pdf", p.Bytes())
			fixture.SHA1 = tc.name
			page, err := service.ReadPage(t.Context(), fixture, 1)
			if err != nil {
				t.Fatal(err)
			}
			if got := bytes.Equal(page.Data, original); got != tc.fast {
				t.Fatalf("direct JPEG=%v, want %v", got, tc.fast)
			}
			if tc.fast && service.pdf.renderer.pool != nil {
				t.Fatal("pure scan initialized PDFium")
			}
			if !tc.fast && service.pdf.renderer.pool == nil {
				t.Fatal("complex page did not use PDFium")
			}
		})
	}
}

func TestPDFGraphicsStateRejectsUnsafeEntries(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"TR", "TR2", "OP", "op", "FL", "Unknown"} {
		if safePDFGraphicsStateValue(key, pdfName("Default")) {
			t.Errorf("accepted ExtGState key %s", key)
		}
	}
}

func TestPDFSharedCompilationCacheAcrossIndependentRenderers(t *testing.T) {
	t.Parallel()
	if sharedPDFCompilationCache() != sharedPDFCompilationCache() {
		t.Fatal("sharedPDFCompilationCache did not return a process-wide singleton")
	}

	jpg := pdfFixtureJPEG(t)
	p := pdfFixtureBase("q 200 0 0 300 0 0 cm /Im Do Q 1 0 0 rg 10 10 20 20 re f",
		"/Resources << /XObject << /Im 5 0 R >> >>", "/Rotate 90")
	p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", jpg))
	p.classic("")
	rawPDF := p.Bytes()

	renderAndClose := func(t *testing.T, label string) []byte {
		t.Helper()
		s := &pdfService{renderer: newPDFRenderer()}
		if s.renderer == nil {
			t.Fatalf("%s: nil renderer", label)
		}
		data, err := s.renderer.render(pdfFixtureReader(t, rawPDF), 1)
		if err != nil {
			s.renderer.close()
			t.Fatalf("%s: render failed: %v", label, err)
		}
		if s.renderer.pool == nil {
			s.renderer.close()
			t.Fatalf("%s: expected PDFium pool initialized", label)
		}
		decoded, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil || decoded.Bounds().Dx() <= decoded.Bounds().Dy() {
			s.renderer.close()
			t.Fatalf("%s: invalid rendered JPEG (%v): %v", label, decoded, err)
		}
		r, g, b, _ := decoded.At(40, 40).RGBA()
		if r < 50_000 || g > 7_000 || b > 7_000 {
			s.renderer.close()
			t.Fatalf("%s: lost red vector overlay: RGB=(%d,%d,%d)", label, r, g, b)
		}
		s.renderer.close()
		if s.renderer.pool != nil {
			t.Fatalf("%s: close() did not release renderer pool", label)
		}
		return data
	}

	// Sequential create -> render -> close cycles must keep reusing the shared
	// compilation cache without any renderer.close() invalidating it.
	first := renderAndClose(t, "seq-1")
	second := renderAndClose(t, "seq-2")
	third := renderAndClose(t, "seq-3")
	if !bytes.Equal(first, second) || !bytes.Equal(first, third) {
		t.Fatal("independent pdfService instances produced differing rendered output")
	}

	// Concurrent independent renderers sharing the compilation cache must remain
	// race-free and closing them must not affect subsequent instances.
	var wg sync.WaitGroup
	outputs := make([][]byte, 2)
	for i := range outputs {
		idx := i
		wg.Go(func() {
			outputs[idx] = renderAndClose(t, fmt.Sprintf("concurrent-%d", idx))
		})
	}
	wg.Wait()
	for i, out := range outputs {
		if !bytes.Equal(first, out) {
			t.Fatalf("concurrent-%d output differed from sequential render", i)
		}
	}

	// Final fresh instance after concurrent closes confirms the shared cache stayed open.
	after := renderAndClose(t, "post-concurrent")
	if !bytes.Equal(first, after) {
		t.Fatal("post-concurrent render differed from initial render")
	}
}

func TestV451PDFDiagnosticErrorSanitizedAndSkipsCancel(t *testing.T) {
	prevRec := diagnostics.Default()
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics.SetDefault(rec)
	t.Cleanup(func() { diagnostics.SetDefault(prevRec) })

	store, err := database.OpenTestStore(t, t.TempDir()+"/pdfdiag.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	renderer := newPDFRenderer()
	t.Cleanup(renderer.close)

	corruptBook := database.Book{ID: "pdf-diag-corrupt", Name: "corrupt.pdf", Size: 32}

	// 1. Canceled open error must NOT emit diagnostic events.
	canceledSvc := &pdfService{
		store:    store,
		renderer: renderer,
		open: func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
			return nil, 0, context.Canceled
		},
	}
	if _, err := canceledSvc.listPages(t.Context(), corruptBook); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled open err=%v, want context.Canceled", err)
	}
	if events := rec.Recent(20); len(events) != 0 {
		t.Fatalf("canceled PDF open emitted unexpected events: %+v", events)
	}

	// 2. Non-canceled open error containing private path/secret is sanitized and throttled.
	openFailSvc := &pdfService{
		store:    store,
		renderer: renderer,
		open: func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
			return nil, 0, errors.New("open /home/alice/private/secret.pdf failed: token=superSecretToken123")
		},
	}
	for range 3 {
		if _, err := openFailSvc.listPages(t.Context(), corruptBook); err == nil {
			t.Fatal("expected open error")
		}
	}
	events := rec.Recent(20)
	if len(events) != 1 {
		t.Fatalf("expected 1 throttled PDF open error event, got %d: %+v", len(events), events)
	}
	if events[0].Component != "archive" || events[0].Stage != "archive_index" ||
		events[0].Meta["format"] != formatPDF || events[0].CorrelationID != corruptBook.ID {
		t.Fatalf("unexpected PDF diagnostic event: %+v", events[0])
	}
	exported := rec.ExportText(20)
	for _, secret := range []string{"/home/alice", "superSecretToken123"} {
		if strings.Contains(exported, secret) {
			t.Fatalf("PDF diagnostic leaked %q:\n%s", secret, exported)
		}
	}

	// 3. Corrupt PDF bytes fail indexing and emit sanitized LevelError with format="pdf".
	badBytesBook := database.Book{ID: "pdf-diag-badbytes", Name: "broken.pdf", Size: 16}
	badBytesSvc := &pdfService{
		store:    store,
		renderer: renderer,
		open: func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
			raw := []byte("not-a-valid-pdf!")
			return pdfDiagReaderAtCloser{bytes.NewReader(raw)}, int64(len(raw)), nil
		},
	}
	if _, err := badBytesSvc.listPages(t.Context(), badBytesBook); err == nil {
		t.Fatal("expected invalid PDF error")
	}
	var foundInvalid bool
	for _, ev := range rec.Recent(20) {
		if ev.CorrelationID == badBytesBook.ID && ev.Component == "archive" && ev.Meta["format"] == formatPDF {
			foundInvalid = true
		}
	}
	if !foundInvalid {
		t.Fatalf("expected archive/pdf diagnostic event for corrupt PDF, got %+v", rec.Recent(20))
	}
}

type pdfDiagReaderAtCloser struct {
	*bytes.Reader
}

func (pdfDiagReaderAtCloser) Close() error { return nil }

type trackingReturnedPDFReaderAt struct {
	r                *bytes.Reader
	returned         *atomic.Bool
	readsBefore      *atomic.Int64
	readsAfterReturn *atomic.Int64
}

func (tr *trackingReturnedPDFReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if tr.returned.Load() {
		tr.readsAfterReturn.Add(1)
	} else {
		tr.readsBefore.Add(1)
	}
	return tr.r.ReadAt(p, off)
}

//go:noinline
func renderTrackedPDFOnce(
	ctx context.Context,
	renderer *pdfRenderer,
	rawPDF []byte,
	returned *atomic.Bool,
	readsBefore *atomic.Int64,
	readsAfterReturn *atomic.Int64,
) ([]byte, weak.Pointer[trackingReturnedPDFReaderAt], <-chan struct{}, error) {
	tr := &trackingReturnedPDFReaderAt{
		r:                bytes.NewReader(rawPDF),
		returned:         returned,
		readsBefore:      readsBefore,
		readsAfterReturn: readsAfterReturn,
	}
	collected := make(chan struct{})
	runtime.AddCleanup(tr, func(ch chan struct{}) {
		close(ch)
	}, collected)
	wp := weak.Make(tr)

	reader := &pdfReader{
		ctx:       ctx,
		source:    tr,
		size:      int64(len(rawPDF)),
		remaining: pdfParseBudget,
	}
	imgBytes, err := renderer.render(reader, 1)
	returned.Store(true)
	return imgBytes, wp, collected, err
}

func TestPDFRenderReleasesRequestReaderAtBeforeReturn(t *testing.T) {
	t.Parallel()
	jpg := pdfFixtureJPEG(t)
	buildPDF := func(vectorCmd string) []byte {
		p := pdfFixtureBase("q 200 0 0 300 0 0 cm /Im Do Q "+vectorCmd,
			"/Resources << /XObject << /Im 5 0 R >> >>", "")
		p.add(pdfFixtureStream("/Subtype /Image /Width 2 /Height 3 /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", jpg))
		p.classic("")
		return p.Bytes()
	}
	pdfOne := buildPDF("1 0 0 rg 10 10 40 40 re f")
	pdfTwo := buildPDF("0 0 1 rg 10 10 40 40 re f")

	// Force a single pooled WASM worker so the follow-up render deterministically reuses the same worker instance.
	// Keep renderer open across the GC reachability assertion so any leaked FileReaders reference fails the test.
	renderer := newPDFRenderer()
	renderer.workers = 1
	defer renderer.close()

	var (
		returned         atomic.Bool
		readsBefore      atomic.Int64
		readsAfterReturn atomic.Int64
	)

	img1Bytes, tr1Weak, tr1Collected, err := renderTrackedPDFOnce(
		t.Context(), renderer, pdfOne, &returned, &readsBefore, &readsAfterReturn,
	)
	if err != nil {
		t.Fatalf("first PDF render failed: %v", err)
	}
	if readsBefore.Load() == 0 {
		t.Fatal("expected PDFium to read bytes from first ReaderAt during render")
	}
	decoded1, err := jpeg.Decode(bytes.NewReader(img1Bytes))
	if err != nil || decoded1.Bounds().Dx() <= 0 || decoded1.Bounds().Dy() <= 0 {
		t.Fatalf("first render did not return a valid JPEG: bounds=%v err=%v", decoded1, err)
	}

	// While renderer is still open and before any subsequent render, tr1 must become unreachable
	// and be reclaimed by GC (proving FPDF_CloseDocument released go-pdfium's FileReaders refs).
	deadline := time.Now().Add(3 * time.Second)
	weakCleared := false
	cleanupDone := false
	for time.Now().Before(deadline) {
		runtime.GC()
		runtime.Gosched()
		if !weakCleared && tr1Weak.Value() == nil {
			weakCleared = true
		}
		if !cleanupDone {
			select {
			case <-tr1Collected:
				cleanupDone = true
			default:
			}
		}
		if weakCleared && cleanupDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if renderer.pool == nil {
		t.Fatal("expected PDFium renderer pool to remain open during GC release assertion")
	}
	if !weakCleared || !cleanupDone {
		t.Fatalf("PDFium worker retained strong reference to request ReaderAt while renderer stayed open (weakCleared=%v, cleanupDone=%v)",
			weakCleared, cleanupDone)
	}

	// Render a second distinct PDF twice on the still-open reused WASM worker.
	for i := range 2 {
		reader2 := &pdfReader{
			ctx:       t.Context(),
			source:    bytes.NewReader(pdfTwo),
			size:      int64(len(pdfTwo)),
			remaining: pdfParseBudget,
		}
		img2Bytes, err := renderer.render(reader2, 1)
		if err != nil {
			t.Fatalf("follow-up render #%d failed: %v", i+1, err)
		}
		if _, err := jpeg.Decode(bytes.NewReader(img2Bytes)); err != nil {
			t.Fatalf("follow-up render #%d invalid JPEG: %v", i+1, err)
		}
	}

	if after := readsAfterReturn.Load(); after != 0 {
		t.Fatalf("PDFium worker retained request ReaderAt after return: readsAfterReturn=%d, want 0", after)
	}
	runtime.KeepAlive(renderer)
}
