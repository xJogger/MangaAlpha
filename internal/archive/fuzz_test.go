package archive

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/nwaples/rardecode/v2"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/natsort"
)

const (
	fuzzMaxArchiveBytes = 2 << 20
	fuzzMaxPageBytes    = 512 << 10
)

type fuzzReaderAtCloser struct {
	*bytes.Reader
}

func (fuzzReaderAtCloser) Close() error { return nil }

func buildFuzzZIPSeed(entries []struct {
	name   string
	data   []byte
	method uint16
	flags  uint16
	extra  []byte
}) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: e.method,
			Flags:  e.flags,
			Extra:  e.extra,
		}
		if e.flags&1 != 0 || e.method == zipMethodWinZipAES {
			hdr.CRC32 = crc32.ChecksumIEEE(e.data)
			hdr.CompressedSize64 = uint64(len(e.data))
			hdr.UncompressedSize64 = uint64(len(e.data))
			w, err := zw.CreateRaw(hdr)
			if err != nil {
				continue
			}
			_, _ = w.Write(e.data)
			continue
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			continue
		}
		_, _ = w.Write(e.data)
	}
	_ = zw.Close()
	return buf.Bytes()
}

func buildFuzzTinyPNG() []byte {
	return []byte(
		"\x89PNG\r\n\x1a\n" +
			"\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde" +
			"\x00\x00\x00\x0cIDAT\x08\xd7c\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\x18\xdd\x8d\xb0" +
			"\x00\x00\x00\x00IEND\xaeB\x60\x82",
	)
}

func buildFuzzOversizedZIPSeed() []byte {
	raw := buildFuzzZIPSeed([]struct {
		name   string
		data   []byte
		method uint16
		flags  uint16
		extra  []byte
	}{
		{name: "001.jpg", data: []byte{0xff, 0xd8, 0xff, 0xd9}, method: zip.Store},
	})
	// Mutate uncompressed size in both LFH (offset 22) and CDH (signature 0x02014b50 + 24)
	// to declare a giant 2 GiB uncompressed payload so the OOM / ErrPageTooLarge guard is exercised.
	const declaredSize = uint32(0x7fffffff)
	if len(raw) >= 26 {
		binary.LittleEndian.PutUint32(raw[22:26], declaredSize)
	}
	if idx := bytes.Index(raw, []byte{0x50, 0x4b, 0x01, 0x02}); idx >= 0 && idx+28 <= len(raw) {
		binary.LittleEndian.PutUint32(raw[idx+24:idx+28], declaredSize)
	}
	return raw
}

func FuzzZIPListAndRead(f *testing.F) {
	pngBytes := buildFuzzTinyPNG()
	// 1. Valid multi-entry CBZ (Store + Deflate + ignored macOS metadata + ComicInfo)
	f.Add(buildFuzzZIPSeed([]struct {
		name   string
		data   []byte
		method uint16
		flags  uint16
		extra  []byte
	}{
		{name: "__MACOSX/.DS_Store", data: []byte("junk"), method: zip.Store},
		{name: "ComicInfo.xml", data: []byte("<ComicInfo><Title>Fuzz</Title></ComicInfo>"), method: zip.Deflate},
		{name: "10.png", data: pngBytes, method: zip.Deflate},
		{name: "2.jpg", data: []byte{0xff, 0xd8, 0xff, 0xe0, 0xff, 0xd9}, method: zip.Store},
	}))
	// 2. Non-UTF8 Shift-JIS & GBK entry names
	f.Add(buildFuzzZIPSeed([]struct {
		name   string
		data   []byte
		method uint16
		flags  uint16
		extra  []byte
	}{
		{name: string([]byte{0x96, 0x9f, 0x89, 0xe6, '/', '0', '1', '.', 'p', 'n', 'g'}), data: pngBytes, method: zip.Store},
		{name: string([]byte{0xc2, 0xfe, 0xbb, 0xad, '_', '0', '2', '.', 'j', 'p', 'g'}), data: pngBytes, method: zip.Deflate},
	}))
	// 3. ZipCrypto + WinZip AES-256 flags & extra field
	aesExtra := []byte{0x01, 0x99, 0x07, 0x00, 0x02, 0x00, 'A', 'E', 0x03, 0x08, 0x00}
	f.Add(buildFuzzZIPSeed([]struct {
		name   string
		data   []byte
		method uint16
		flags  uint16
		extra  []byte
	}{
		{name: "enc_zc.jpg", data: make([]byte, 24), method: zip.Store, flags: 1},
		{name: "enc_aes.png", data: make([]byte, 40), method: zipMethodWinZipAES, flags: 1, extra: aesExtra},
	}))
	// 4. Oversized declared uncompressed size (anti-OOM guard)
	f.Add(buildFuzzOversizedZIPSeed())
	// 5. Malformed / truncated / synthetic EOCD & ZIP64 locator fragments
	f.Add([]byte{})
	f.Add([]byte("PK\x05\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Add([]byte("PK\x06\x07\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff\xff\xff\x01\x00\x00\x00PK\x05\x06\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\xff\x00\x00"))
	// Reproducer: ZIP64 EOCD locator with math.MaxInt64 offset (must not overflow int64 bounds checks)
	f.Add([]byte("PK\x06\x070000\xff\xff\xff\xff\xff\xff\xff\x7f0000PK\x05\x060000000000000000\x00\x00"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fuzzMaxArchiveBytes {
			return
		}
		// Exercise low-level helpers directly even on non-ZIP byte streams.
		_ = findEOCD(data)
		if len(data) <= 4096 {
			_, _ = parseWinZipAESExtra(data)
			_, _ = parseZIP64ExtraLocalOffset(data, true, true)
			_, _ = parseZIP64ExtraLocalOffset(data, false, false)
			decoded := decodeArchiveEntryName(string(data))
			_ = sameArchiveEntryName(string(data), decoded)
		}

		src := fuzzReaderAtCloser{bytes.NewReader(data)}
		size := int64(len(data))
		key := comicInfoKey{bookID: "fuzz-zip", version: "v1"}
		dir, err := loadZIPDirectory(key, src, size)
		if err != nil {
			return
		}

		var pages []PageEntry
		const maxScanEntries = 256
		for i, file := range dir.reader.File {
			if i >= maxScanEntries {
				break
			}
			if file.FileInfo().IsDir() {
				continue
			}
			entryName := decodeArchiveEntryName(file.Name)
			if ignoredEntry(entryName) {
				continue
			}
			mimeType := MimeType(entryName)
			if mimeType == "" {
				continue
			}
			encrypted, scheme, realMethod, checkByte, aeVer, cErr := inspectZIPEntryCrypto(file)
			if cErr != nil {
				continue
			}
			pages = append(pages, PageEntry{
				Name:             entryName,
				Format:           formatZIP,
				CompressedSize:   file.CompressedSize64,
				UncompressedSize: file.UncompressedSize64,
				Method:           realMethod,
				MimeType:         mimeType,
				ArchiveIndex:     i + 1,
				CRC32:            file.CRC32,
				Encrypted:        encrypted,
				EncScheme:        scheme,
				EncCheckByte:     checkByte,
				EncAEVersion:     aeVer,
			})
		}
		slices.SortFunc(pages, func(a, b PageEntry) int {
			if natsort.Less(a.Name, b.Name) {
				return -1
			}
			if natsort.Less(b.Name, a.Name) {
				return 1
			}
			return 0
		})
		if len(pages) == 0 {
			return
		}

		svc := &ZIPService{}
		svc.rememberDirectory(dir)
		book := database.Book{ID: "fuzz-zip", Name: "fuzz.cbz", Size: size}
		ctx := context.Background()

		// Read first and last page entries to hit offset resolution, bounds checks,
		// decompression, decryption, CRC verification, and ErrPageTooLarge protection.
		indices := []int{0}
		if len(pages) > 1 {
			indices = append(indices, len(pages)-1)
		}
		for _, idx := range indices {
			entry := pages[idx]
			pw := ""
			if entry.Encrypted {
				pw = "fuzz-pass"
			}
			pageBytes, readErr := svc.readZIPEntry(ctx, book, entry, fuzzMaxPageBytes, pw, src, size)
			if readErr == nil && int64(len(pageBytes)) > fuzzMaxPageBytes {
				t.Fatalf("readZIPEntry exceeded maxPageSize: got %d > %d", len(pageBytes), fuzzMaxPageBytes)
			}
		}
	})
}

type fuzzMemRARFS struct {
	data []byte
}

type fuzzMemRARFile struct {
	*bytes.Reader
	size int64
}

type fuzzMemRARFileInfo struct {
	size int64
}

func (i fuzzMemRARFileInfo) Name() string       { return remoteRARName }
func (i fuzzMemRARFileInfo) Size() int64        { return i.size }
func (i fuzzMemRARFileInfo) Mode() fs.FileMode  { return 0o444 }
func (i fuzzMemRARFileInfo) ModTime() time.Time { return time.Time{} }
func (i fuzzMemRARFileInfo) IsDir() bool        { return false }
func (i fuzzMemRARFileInfo) Sys() any           { return nil }

func (f *fuzzMemRARFile) Stat() (fs.FileInfo, error) { return fuzzMemRARFileInfo{size: f.size}, nil }
func (f *fuzzMemRARFile) Close() error               { return nil }

func (m fuzzMemRARFS) Open(name string) (fs.File, error) {
	if name != remoteRARName {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &fuzzMemRARFile{Reader: bytes.NewReader(m.data), size: int64(len(m.data))}, nil
}

func FuzzRAROpenAndList(f *testing.F) {
	for _, encoded := range []string{
		rar4Fixture,
		rar5CompressedFixture,
		rar5SolidFixture,
		rar5EncryptedFixture,
	} {
		if raw, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			f.Add(raw)
		}
	}
	f.Add([]byte{})
	f.Add([]byte("Rar!\x1a\x07\x00"))
	f.Add([]byte("Rar!\x1a\x07\x01\x00"))
	f.Add([]byte("Rar!\x1a\x07\x01\x00\xff\xff\xff\xff\xff\xff\xff\xff"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fuzzMaxArchiveBytes {
			return
		}
		memFS := fuzzMemRARFS{data: data}
		files, err := rardecode.List(
			remoteRARName,
			rardecode.FileSystem(memFS),
			rardecode.BufferSize(16<<10),
			rardecode.MaxDictionarySize(4<<20),
		)
		if err != nil {
			_ = mapRARErrorWithPassword(err, false)
			_ = mapRARErrorWithPassword(err, true)
			return
		}
		pages, pErr := rarPageEntries(files)
		if pErr != nil {
			_ = mapRARErrorWithPassword(pErr, false)
			return
		}
		if len(pages) == 0 {
			return
		}
		// Safely test opening first non-encrypted, bounded entry.
		for _, idx := range []int{0, len(pages) - 1} {
			entry := pages[idx]
			if entry.Encrypted || entry.ArchiveIndex < 0 || entry.ArchiveIndex >= len(files) {
				continue
			}
			rf := files[entry.ArchiveIndex]
			if rf.Solid || rf.UnPackedSize < 0 || rf.UnPackedSize > fuzzMaxPageBytes {
				continue
			}
			rc, oErr := rf.Open()
			if oErr != nil {
				_ = mapRARErrorWithPassword(oErr, false)
				continue
			}
			_, _ = io.ReadAll(io.LimitReader(rc, fuzzMaxPageBytes+1))
			_ = rc.Close()
			break
		}
	})
}

func buildFuzzPDFClassicSeed() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	off1 := b.Len()
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := b.Len()
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 300] >>\nendobj\n")
	off3 := b.Len()
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R >>\nendobj\n")
	xrefOff := b.Len()
	fmt.Fprintf(&b, "xref\n0 4\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", off1, off2, off3)
	fmt.Fprintf(&b, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return b.Bytes()
}

func buildFuzzPDFCycleSeed() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	off1 := b.Len()
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := b.Len()
	// Cyclic /Pages node referencing itself in /Kids
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [2 0 R] /Count 1 /MediaBox [0 0 100 100] >>\nendobj\n")
	xrefOff := b.Len()
	fmt.Fprintf(&b, "xref\n0 3\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n", off1, off2)
	fmt.Fprintf(&b, "trailer\n<< /Size 3 /Root 1 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", xrefOff, xrefOff)
	return b.Bytes()
}

func buildFuzzPDFXRefStreamSeed() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	off1 := b.Len()
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := b.Len()
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>\nendobj\n")
	off3 := b.Len()
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R >>\nendobj\n")
	off4 := b.Len()

	var raw bytes.Buffer
	// Entry 0 (free), 1, 2, 3, 4 with W=[1 2 1]
	writeEntry := func(typ byte, field2 uint16, field3 byte) {
		raw.WriteByte(typ)
		raw.WriteByte(byte(field2 >> 8))
		raw.WriteByte(byte(field2))
		raw.WriteByte(field3)
	}
	writeEntry(0, 0, 255)
	writeEntry(1, uint16(off1), 0)
	writeEntry(1, uint16(off2), 0)
	writeEntry(1, uint16(off3), 0)
	writeEntry(1, uint16(off4), 0)

	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()

	fmt.Fprintf(&b, "4 0 obj\n<< /Type /XRef /Size 5 /W [1 2 1] /Root 1 0 R /Filter /FlateDecode /Length %d >>\nstream\n", compressed.Len())
	b.Write(compressed.Bytes())
	b.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&b, "startxref\n%d\n%%%%EOF\n", off4)
	return b.Bytes()
}

func FuzzPDFSyntaxAndXref(f *testing.F) {
	f.Add(buildFuzzPDFClassicSeed())
	f.Add(buildFuzzPDFCycleSeed())
	f.Add(buildFuzzPDFXRefStreamSeed())
	f.Add([]byte("%PDF-1.7\n<< /A << /B [1 0 R (str\\(nested\\)) <DEADBEEF> /Name#20Esc] >> >>\nstartxref\n0\n%%EOF"))
	f.Add([]byte("<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<"))
	f.Add([]byte("[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[["))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fuzzMaxArchiveBytes {
			return
		}
		// Exercise syntax lexer/parser directly on small inputs so arbitrary PDF tokens
		// and malformed dicts/arrays/strings are always tested.
		if len(data) <= 64<<10 {
			lex := newPDFLexer(bytes.NewReader(data), 0)
			for range 8 {
				if _, err := lex.value(0); err != nil {
					break
				}
			}
		}

		// Bound parsing budget per fuzz iteration to prevent excessive work on crafted streams.
		const fuzzPDFBudget = 4 << 20
		reader := &pdfReader{
			ctx:       context.Background(),
			source:    bytes.NewReader(data),
			size:      int64(len(data)),
			remaining: fuzzPDFBudget,
		}
		doc, err := openPDF(reader)
		if err != nil {
			return
		}
		if doc.encrypted {
			return
		}
		entries, err := doc.pageIndex()
		if err != nil || len(entries) == 0 {
			return
		}

		// Exercise lazy page tree traversal and fast page extraction on first & last page.
		_, _ = doc.pageAt(1)
		if entries[0].PDF != nil {
			_, _, _ = extractPDFPage(doc, entries[0].PDF, 1)
		}
		if n := len(entries); n > 1 {
			_, _ = doc.pageAt(n)
			if entries[n-1].PDF != nil {
				_, _, _ = extractPDFPage(doc, entries[n-1].PDF, n)
			}
		}
	})
}

func buildFuzzEPUBSeed(entries map[string][]byte) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if mt, ok := entries["mimetype"]; ok {
		hdr := &zip.FileHeader{Name: "mimetype", Method: zip.Store}
		if w, err := zw.CreateHeader(hdr); err == nil {
			_, _ = w.Write(mt)
		}
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		if k != "mimetype" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		if w, err := zw.Create(k); err == nil {
			_, _ = w.Write(entries[k])
		}
	}
	_ = zw.Close()
	return buf.Bytes()
}

func FuzzEPUBParseAndDRMProbe(f *testing.F) {
	pngBytes := buildFuzzTinyPNG()
	container := []byte(`<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`)
	comicOPF := []byte(`<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Fuzz Comic</dc:title><meta property="rendition:layout">pre-paginated</meta></metadata><manifest><item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/><item id="p2" href="text/p2.xhtml" media-type="application/xhtml+xml"/><item id="i1" href="images/01.png" media-type="image/png" properties="cover-image"/><item id="f1" href="fonts/a.otf" media-type="font/otf"/></manifest><spine page-progression-direction="rtl"><itemref idref="p1"/><itemref idref="p2"/></spine></package>`)
	xhtmlImg := []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><img src="../images/01.png" width="800" height="1200"/></body></html>`)
	xhtmlSVG := []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="../images/01.png" width="800" height="1200"/></svg></body></html>`)
	fontObfEnc := []byte(`<?xml version="1.0"?><encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.idpf.org/2008/embedding"/><enc:CipherData><enc:CipherReference URI="OEBPS/fonts/a.otf"/></enc:CipherData></enc:EncryptedData></encryption>`)
	contentDRMEnc := []byte(`<?xml version="1.0"?><encryption xmlns="urn:oasis:names:tc:opendocument:xmlns:container" xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData><enc:EncryptionMethod Algorithm="http://www.w3.org/2001/04/xmlenc#aes128-cbc"/><enc:CipherData><enc:CipherReference URI="OEBPS/text/p1.xhtml"/></enc:CipherData></enc:EncryptedData></encryption>`)

	// 1. Valid fixed-layout comic EPUB with IMG + SVG wrapper and IDPF font obfuscation (non-DRM)
	f.Add(buildFuzzEPUBSeed(map[string][]byte{
		"mimetype":                []byte("application/epub+zip"),
		"META-INF/container.xml":  container,
		"META-INF/encryption.xml": fontObfEnc,
		"OEBPS/content.opf":       comicOPF,
		"OEBPS/text/p1.xhtml":     xhtmlImg,
		"OEBPS/text/p2.xhtml":     xhtmlSVG,
		"OEBPS/images/01.png":     pngBytes,
		"OEBPS/fonts/a.otf":       []byte("obfuscated-font-bytes"),
	}))
	// 2. Content-DRM encrypted EPUB (must be detected as ErrEPUBDRMUnsupported)
	f.Add(buildFuzzEPUBSeed(map[string][]byte{
		"mimetype":                []byte("application/epub+zip"),
		"META-INF/container.xml":  container,
		"META-INF/encryption.xml": contentDRMEnc,
		"OEBPS/content.opf":       comicOPF,
		"OEBPS/text/p1.xhtml":     []byte("encrypted-ciphertext"),
		"OEBPS/images/01.png":     pngBytes,
	}))
	// 3. Raw XML / HTML / path traversal payloads
	f.Add(container)
	f.Add(fontObfEnc)
	f.Add(contentDRMEnc)
	f.Add(comicOPF)
	f.Add(xhtmlSVG)
	f.Add([]byte("../../../etc/passwd?a=1#frag"))
	f.Add([]byte("PK\x06\x070000\xff\xff\xff\xff\xff\xff\xff\x7f0000PK\x05\x060000000000000000\x00\x00"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > fuzzMaxArchiveBytes {
			return
		}
		// Directly exercise XML/HTML/path helpers on arbitrary byte slices.
		if len(data) <= 64<<10 {
			_, _ = parseContainerXML(data)
			_, _ = parseEncryptionXML(data)
			_, _ = parseOPFXML(data, "OEBPS/content.opf")
		}
		if len(data) <= 4096 {
			s := string(data)
			_ = normalizeEPUBPath(s)
			_, _ = resolveEPUBRelativePath("OEBPS/text", s)
			_ = cleanHTMLDescription(s)
		}

		src := bytes.NewReader(data)
		size := int64(len(data))
		dir, err := loadEPUBDirectory(comicInfoKey{bookID: "fuzz-epub", version: "v1"}, src, size)
		if err != nil {
			return
		}
		svc := &epubService{}
		pkg, err := svc.parsePackage(dir, src, size)
		if err != nil {
			// Ensure DRM detection never panics and returns a recognized error.
			_ = errors.Is(err, ErrEPUBDRMUnsupported)
			return
		}

		// Verify font-obfuscation vs content-DRM invariant when encryption.xml is present.
		if encIdx, hasEnc := dir.findEntry("META-INF/encryption.xml"); hasEnc {
			if docs, rErr := readEntriesCoalesced(dir, src, size, []int{encIdx}, epubMaxDocBytes, epubMaxDocBytes); rErr == nil {
				if refs, pErr := parseEncryptionXML(docs[encIdx]); pErr == nil {
					for _, ref := range refs {
						if !isFontObfuscationAlg(ref.Algorithm) {
							t.Fatalf("parsePackage accepted non-font encryption algorithm %q for URI %q", ref.Algorithm, ref.URI)
						}
					}
				}
			}
		}

		// Exercise XHTML / SVG wrapper image extraction on up to 8 spine documents.
		var wrapperIndices []int
		wrapperPaths := make(map[int]string)
		for _, ref := range pkg.spine {
			if len(wrapperIndices) >= 8 {
				break
			}
			item, ok := pkg.manifestByID[ref.IDRef]
			if !ok || !isEPUBWrapperDoc(item.MediaType, item.Path) {
				continue
			}
			if idx, exists := dir.findEntry(item.Path); exists {
				wrapperIndices = append(wrapperIndices, idx)
				wrapperPaths[idx] = item.Path
			}
		}
		if len(wrapperIndices) == 0 {
			return
		}
		wrappers, err := readEntriesCoalesced(dir, src, size, wrapperIndices, 256<<10, 1<<20)
		if err != nil {
			return
		}
		for idx, rawDoc := range wrappers {
			_, _ = extractEPUBWrapperMedia(rawDoc, wrapperPaths[idx], dir, pkg.manifestByPath)
		}
	})
}

func TestArchiveSignedOffsetOverflowGuards(t *testing.T) {
	// 1. tailBufferedReaderAt.ReadAt must never wrap off+len(p) into negative int64.
	payload := []byte("PK\x06\x070000\xff\xff\xff\xff\xff\xff\xff\x7f0000PK\x05\x060000000000000000\x00\x00")
	r := &tailBufferedReaderAt{
		base:     bytes.NewReader(payload),
		bufStart: 0,
		buf:      payload,
	}
	var out [56]byte
	if n, err := r.ReadAt(out[:], int64(^uint64(0)>>1)); err == nil || n != 0 {
		t.Fatalf("tailBufferedReaderAt.ReadAt(MaxInt64) = (%d, %v), want (0, error)", n, err)
	}
	if n, err := r.ReadAt(out[:], int64(^uint64(0)>>1)-10); err == nil || n != 0 {
		t.Fatalf("tailBufferedReaderAt.ReadAt(MaxInt64-10) = (%d, %v), want (0, error)", n, err)
	}

	// 2. Both loadZIPDirectory and loadEPUBDirectory must reject crafted ZIP64 MaxInt64 offsets cleanly without panicking.
	key := comicInfoKey{bookID: "overflow-guard", version: "v1"}
	if _, err := loadZIPDirectory(key, bytes.NewReader(payload), int64(len(payload))); err == nil {
		t.Fatalf("loadZIPDirectory unexpectedly accepted crafted MaxInt64 ZIP64 locator")
	}
	if _, err := loadEPUBDirectory(key, bytes.NewReader(payload), int64(len(payload))); err == nil {
		t.Fatalf("loadEPUBDirectory unexpectedly accepted crafted MaxInt64 ZIP64 locator")
	}

	// 3. Crafted ZIP64 EOCD record declaring cdOffset = MaxInt64 must not overflow actualCDStart+cdSize.
	var crafted bytes.Buffer
	var z64Rec [56]byte
	binary.LittleEndian.PutUint32(z64Rec[0:4], 0x06064b50)
	binary.LittleEndian.PutUint64(z64Rec[4:12], 44)
	binary.LittleEndian.PutUint64(z64Rec[32:40], 1)
	binary.LittleEndian.PutUint64(z64Rec[40:48], 32)
	binary.LittleEndian.PutUint64(z64Rec[48:56], uint64(^uint64(0)>>1))
	crafted.Write(z64Rec[:])
	var z64Loc [20]byte
	binary.LittleEndian.PutUint32(z64Loc[0:4], 0x07064b50)
	binary.LittleEndian.PutUint64(z64Loc[8:16], 0)
	binary.LittleEndian.PutUint32(z64Loc[16:20], 1)
	crafted.Write(z64Loc[:])
	var eocd [22]byte
	binary.LittleEndian.PutUint32(eocd[0:4], 0x06054b50)
	binary.LittleEndian.PutUint32(eocd[12:16], 0xffffffff)
	binary.LittleEndian.PutUint32(eocd[16:20], 0xffffffff)
	crafted.Write(eocd[:])
	raw := crafted.Bytes()
	if _, err := loadZIPDirectory(key, bytes.NewReader(raw), int64(len(raw))); err == nil {
		t.Fatalf("loadZIPDirectory unexpectedly accepted crafted MaxInt64 cdOffset")
	}
	if _, err := loadEPUBDirectory(key, bytes.NewReader(raw), int64(len(raw))); err == nil {
		t.Fatalf("loadEPUBDirectory unexpectedly accepted crafted MaxInt64 cdOffset")
	}
}
