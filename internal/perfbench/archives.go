package perfbench

import (
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

const (
	cbzName         = "synthetic-50p.cbz"
	pdfName         = "synthetic-dual.pdf"
	encName         = "synthetic-enc.cbz"
	cbzPages        = 50
	shortPages      = 12
	archivePassword = "perfzippassword"
)

var fixtureTime = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func writeArchives(dir string, seed int64) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	pages, err := drawPages(seed, cbzPages, 1600, 2200)
	if err != nil {
		return err
	}
	if err := writeArchive(filepath.Join(dir, cbzName), func(w io.Writer) error {
		return writeCBZ(w, pages, nil)
	}); err != nil {
		return err
	}
	pages, err = drawPages(seed+1, shortPages, 640, 880)
	if err != nil {
		return err
	}
	if err := writeArchive(filepath.Join(dir, pdfName), func(w io.Writer) error {
		return writePDF(w, pages)
	}); err != nil {
		return err
	}
	rng := rand.New(rand.NewPCG(uint64(seed), 17))
	return writeArchive(filepath.Join(dir, encName), func(w io.Writer) error {
		return writeCBZ(w, pages, rng)
	})
}

func writeArchive(path string, write func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	writeErr := write(f)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func drawPages(seed int64, count, width, height int) ([][]byte, error) {
	pages := make([][]byte, count)
	pageErrors := make([]error, count)
	var workers sync.WaitGroup
	jobs := make(chan int)
	for range min(count, runtime.GOMAXPROCS(0), 12) {
		workers.Go(func() {
			for page := range jobs {
				pages[page], pageErrors[page] = drawPage(seed, page, width, height)
			}
		})
	}
	for page := range count {
		jobs <- page
	}
	close(jobs)
	workers.Wait()
	for _, err := range pageErrors {
		if err != nil {
			return nil, err
		}
	}
	return pages, nil
}

// Draw a panel grid with gradients, halftone texture and a disc in each panel.
// The JPEG encoder accepts planar YCbCr directly.
func drawPage(seed int64, page, width, height int) ([]byte, error) {
	img := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio420)
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(page)))
	for i := range img.Cb {
		img.Cb[i] = 128
		img.Cr[i] = 128
	}
	panelWidth, panelHeight := width/2, height/3
	for row := range 3 {
		for col := range 2 {
			base := rng.IntN(70)
			cx := panelWidth * (30 + rng.IntN(40)) / 100
			cy := panelHeight * (30 + rng.IntN(40)) / 100
			radius := panelWidth/5 + rng.IntN(panelWidth/10)
			cb, cr := byte(98+rng.IntN(60)), byte(98+rng.IntN(60))
			for y := row*panelHeight + 12; y < (row+1)*panelHeight-12; y += 2 {
				from := img.COffset(col*panelWidth+12, y)
				to := img.COffset((col+1)*panelWidth-12, y)
				for i := from; i < to; i++ {
					img.Cb[i], img.Cr[i] = cb, cr
				}
			}
			for y := range panelHeight {
				dy := y - cy
				pixelRow := img.Y[(row*panelHeight+y)*img.YStride+col*panelWidth:]
				for x := range panelWidth {
					shade := 244
					if x >= 12 && y >= 12 && x < panelWidth-12 && y < panelHeight-12 {
						dx := x - cx
						shade = 48 + base + ((x+y)/9)%90
						if dx*dx+dy*dy < radius*radius {
							shade += 35
							if y%4 == 0 && (x+page)%4 == 0 {
								shade -= 24
							}
						}
					}
					pixelRow[x] = byte(shade)
				}
			}
		}
	}
	// Integer panel divisions can leave a strip at the foot of the page.
	for i := 3 * panelHeight * img.YStride; i < len(img.Y); i++ {
		img.Y[i] = 244
	}
	var out bytes.Buffer
	err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 91})
	return out.Bytes(), err
}

func writeCBZ(w io.Writer, pages [][]byte, rng *rand.Rand) error {
	zw := zip.NewWriter(w)
	for i, page := range pages {
		head := &zip.FileHeader{
			Name: fmt.Sprintf("%03d.jpg", i+1), Method: zip.Store,
			CRC32:            crc32.ChecksumIEEE(page),
			CompressedSize64: uint64(len(page)), UncompressedSize64: uint64(len(page)),
			ReaderVersion: 20, CreatorVersion: 20, Modified: fixtureTime,
		}
		payload := page
		if rng != nil {
			head.Flags = 1
			payload = zipCrypto(page, byte(head.CRC32>>24), rng)
			head.CompressedSize64 = uint64(len(payload))
		}
		entry, err := zw.CreateRaw(head)
		if err != nil {
			return err
		}
		if _, err := entry.Write(payload); err != nil {
			return err
		}
	}
	if rng == nil {
		entry, err := zw.Create("ComicInfo.xml")
		if err != nil {
			return err
		}
		if _, err := io.WriteString(entry, `<?xml version="1.0" encoding="UTF-8"?><ComicInfo><Title>Perf Synthetic Panels</Title><Series>Perf Synthetic CBZ</Series><Number>1</Number><PageCount>50</PageCount><Writer>Perf Studio</Writer></ComicInfo>`); err != nil {
			return err
		}
	}
	return zw.Close()
}

// Traditional PKWARE ZipCrypto, used only to generate a reproducible lab fixture.
func zipCrypto(page []byte, check byte, rng *rand.Rand) []byte {
	k0, k1, k2 := uint32(0x12345678), uint32(0x23456789), uint32(0x34567890)
	crcByte := func(crc uint32, b byte) uint32 {
		return crc32.IEEETable[byte(crc)^b] ^ (crc >> 8)
	}
	update := func(b byte) {
		k0 = crcByte(k0, b)
		k1 = (k1+uint32(byte(k0)))*134775813 + 1
		k2 = crcByte(k2, byte(k1>>24))
	}
	for i := range len(archivePassword) {
		update(archivePassword[i])
	}
	out := make([]byte, len(page)+12)
	for i := range 11 {
		out[i] = byte(rng.Uint32())
	}
	out[11] = check
	copy(out[12:], page)
	for i, b := range out {
		t := (k2 & 0xffff) | 2
		out[i] = b ^ byte(t*(t^1)>>8)
		update(b)
	}
	return out
}

func writePDF(w io.Writer, pages [][]byte) error {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := []int{0}
	object := func() {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n", len(offsets)-1)
	}
	stream := func(dict string, data []byte) {
		object()
		fmt.Fprintf(&buf, "<< %s /Length %d >>\nstream\n", dict, len(data))
		buf.Write(data)
		buf.WriteString("\nendstream\nendobj\n")
	}
	object()
	buf.WriteString("<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	object()
	fmt.Fprintf(&buf, "<< /Type /Pages /Count %d /Kids [", len(pages))
	for i := range pages {
		fmt.Fprintf(&buf, " %d 0 R", 4+3*i)
	}
	buf.WriteString(" ] >>\nendobj\n")
	object()
	buf.WriteString("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
	for i, page := range pages {
		object()
		fmt.Fprintf(&buf, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 320 440] /Resources << /XObject << /Im0 %d 0 R >> /Font << /F1 3 0 R >> >> /Contents %d 0 R >>\nendobj\n", 5+3*i, 6+3*i)
		stream("/Type /XObject /Subtype /Image /Width 640 /Height 880 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", page)
		content := "q 320 0 0 440 0 0 cm /Im0 Do Q\n"
		// Alternate full-bleed scan pages and pages with a vector/text overlay.
		if i%2 == 1 {
			content += fmt.Sprintf("1 1 1 rg 15 15 290 26 re f\n0 0 0 rg BT /F1 12 Tf 22 23 Td (Synthetic reading plate %02d) Tj ET\n", i+1)
		}
		stream("", []byte(content))
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	_, err := buf.WriteTo(w)
	return err
}
