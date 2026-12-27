package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

// =============================================================================
// Mini-VOPR Configuration & Helpers
// =============================================================================

func voprSeeds(t *testing.T, defaultSeeds int) []uint64 {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_SEED")); raw != "" {
		seed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatalf("invalid MA_VOPR_SEED=%q: %v", raw, err)
		}
		return []uint64{seed}
	}
	count := defaultSeeds
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_SEEDS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			t.Fatalf("invalid MA_VOPR_SEEDS=%q: %v", raw, err)
		}
		count = n
	}
	seeds := make([]uint64, count)
	for i := range count {
		seeds[i] = uint64(i + 1)
	}
	return seeds
}

func voprTicks(t *testing.T, defaultTicks int) int {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_TICKS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			t.Fatalf("invalid MA_VOPR_TICKS=%q: %v", raw, err)
		}
		return n
	}
	return defaultTicks
}

func voprSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type voprNetTimeoutError struct{}

func (voprNetTimeoutError) Error() string   { return "vopr synthetic net timeout" }
func (voprNetTimeoutError) Timeout() bool   { return true }
func (voprNetTimeoutError) Temporary() bool { return true }

var _ net.Error = voprNetTimeoutError{}

// =============================================================================
// Deterministic Golden Archive Fixtures (CBZ, Encrypted CBZ, PDF, Comic EPUB)
// =============================================================================

type voprGoldenPage struct {
	name   string
	data   []byte
	sha256 string
}

type voprGoldenArchive struct {
	id       string
	fileName string
	raw      []byte
	rawHash  string
	pages    []voprGoldenPage
	password string // non-empty for encrypted CBZ
}

func voprMakePNG(t *testing.T, w, h int, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{
				R: byte((x*17 + int(seed)*31) & 0xff),
				G: byte((y*23 + int(seed)*13) & 0xff),
				B: byte(((x ^ y) + int(seed)*7) & 0xff),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func voprMakeJPEG(t *testing.T, w, h int, seed byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{
				R: byte((x*9 + int(seed)*41) & 0xff),
				G: byte((y*11 + int(seed)*19) & 0xff),
				B: byte((x + y + int(seed)*29) & 0xff),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildVOPRGoldenCBZ(t *testing.T) voprGoldenArchive {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	pages := make([]voprGoldenPage, 0, 4)
	for i := 1; i <= 4; i++ {
		var (
			name   string
			data   []byte
			method uint16
		)
		if i%2 == 1 {
			name = fmt.Sprintf("chapter01/%02d.jpg", i)
			data = voprMakeJPEG(t, 28+i*4, 36+i*4, byte(i))
			method = zip.Store
		} else {
			name = fmt.Sprintf("chapter01/%02d.png", i)
			data = voprMakePNG(t, 24+i*4, 32+i*4, byte(i+10))
			method = zip.Deflate
		}
		hdr := &zip.FileHeader{Name: name, Method: method, Modified: time.Unix(1700000000, 0)}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		pages = append(pages, voprGoldenPage{name: name, data: data, sha256: voprSHA256(data)})
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	return voprGoldenArchive{
		id:       "book_vopr_cbz",
		fileName: "vopr_comic.cbz",
		raw:      raw,
		rawHash:  voprSHA256(raw),
		pages:    pages,
	}
}

func buildVOPRGoldenEncryptedCBZ(t *testing.T, encMode string) voprGoldenArchive {
	t.Helper()
	const pw = "vopr-enc-fixture-pass"
	entries := make(map[string][]byte, 2)
	pages := make([]voprGoldenPage, 0, 2)
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("%02d.png", i)
		data := voprMakePNG(t, 28+i*4, 32+i*4, byte(i+50))
		entries[name] = data
		pages = append(pages, voprGoldenPage{name: name, data: data, sha256: voprSHA256(data)})
	}
	raw := buildEncryptedTestZIP(t, entries, pw, encMode)
	return voprGoldenArchive{
		id:       "book_vopr_enc_cbz_" + encMode,
		fileName: "vopr_secret.cbz",
		raw:      raw,
		rawHash:  voprSHA256(raw),
		pages:    pages,
		password: pw,
	}
}

func buildVOPRGoldenPDF(t *testing.T) voprGoldenArchive {
	t.Helper()
	// Build a valid 3-page PDF where each page is a direct DCTDecode JPEG image
	// so fastPDFPage returns exact verbatim JPEG bytes without requiring WASM rendering.
	p := newPDFFixture()
	p.add("<< /Type /Catalog /Pages 2 0 R >>")
	// Placeholder for obj 2 (/Pages) updated once kids are allocated.
	p.offsets = append(p.offsets, 0)
	pages := make([]voprGoldenPage, 0, 3)
	var kidRefs []string
	for i := 1; i <= 3; i++ {
		w, h := 28+i*4, 36+i*4
		jpg := voprMakeJPEG(t, w, h, byte(i+100))
		pageObj := len(p.offsets)
		contentObj := pageObj + 1
		imgObj := pageObj + 2
		kidRefs = append(kidRefs, fmt.Sprintf("%d 0 R", pageObj))
		p.add(fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << /XObject << /Im %d 0 R >> >> /Contents %d 0 R >>",
			w, h, imgObj, contentObj,
		))
		p.add(pdfFixtureStream("", []byte(fmt.Sprintf("q %d 0 0 %d 0 0 cm /Im Do Q", w, h))))
		p.add(pdfFixtureStream(
			fmt.Sprintf("/Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /ColorSpace /DeviceRGB /Filter /DCTDecode", w, h),
			jpg,
		))
		pages = append(pages, voprGoldenPage{
			name:   fmt.Sprintf("page-%d.jpg", i),
			data:   jpg,
			sha256: voprSHA256(jpg),
		})
	}
	p.set(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kidRefs, " "), len(pages)))
	p.classic("")
	raw := p.Bytes()
	return voprGoldenArchive{
		id:       "book_vopr_pdf",
		fileName: "vopr_manga.pdf",
		raw:      raw,
		rawHash:  voprSHA256(raw),
		pages:    pages,
	}
}

func buildVOPRGoldenEPUB(t *testing.T) voprGoldenArchive {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addEntry := func(name string, method uint16, body []byte) {
		hdr := &zip.FileHeader{Name: name, Method: method, Modified: time.Unix(1700000000, 0)}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	addEntry("mimetype", zip.Store, []byte("application/epub+zip"))
	addEntry("META-INF/container.xml", zip.Deflate, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`))

	pages := make([]voprGoldenPage, 0, 2)
	var manifest, spine strings.Builder
	for i := 1; i <= 2; i++ {
		imgRel := fmt.Sprintf("images/p%02d.png", i)
		imgFull := "OEBPS/" + imgRel
		xhtmlRel := fmt.Sprintf("text/p%02d.xhtml", i)
		xhtmlFull := "OEBPS/" + xhtmlRel
		data := voprMakePNG(t, 28+i*4, 36+i*4, byte(i+150))
		addEntry(imgFull, zip.Deflate, data)
		addEntry(xhtmlFull, zip.Deflate, []byte(fmt.Sprintf(
			`<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><body><img src="../%s"/></body></html>`,
			imgRel,
		)))
		fmt.Fprintf(&manifest, `    <item id="img%d" href="%s" media-type="image/png"/>`+"\n", i, imgRel)
		fmt.Fprintf(&manifest, `    <item id="p%d" href="%s" media-type="application/xhtml+xml"/>`+"\n", i, xhtmlRel)
		fmt.Fprintf(&spine, `    <itemref idref="p%d" properties="rendition:layout-pre-paginated"/>`+"\n", i)
		pages = append(pages, voprGoldenPage{name: imgFull, data: data, sha256: voprSHA256(data)})
	}
	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>VOPR Comic</dc:title>
    <meta property="rendition:layout">pre-paginated</meta>
  </metadata>
  <manifest>
%s  </manifest>
  <spine page-progression-direction="rtl">
%s  </spine>
</package>`, manifest.String(), spine.String())
	addEntry("OEBPS/content.opf", zip.Deflate, []byte(opf))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	return voprGoldenArchive{
		id:       "book_vopr_epub",
		fileName: "vopr_comic.epub",
		raw:      raw,
		rawHash:  voprSHA256(raw),
		pages:    pages,
	}
}

// =============================================================================
// DeterministicFaultInjector: Layer 1 (HTTP RoundTripper)
// =============================================================================

type netFaultKind uint8

const (
	netFaultNone netFaultKind = iota
	netFaultHalfStreamEOF
	netFaultSilentTruncated206
	netFaultOversized206
	netFaultTimeoutDeadline
	netFaultTimeoutNetErr
	netFaultHTTP401Persistent
	netFaultHTTP401OnceThenOK
	netFaultHTTP429
	netFaultHTTP502
	netFaultHTTP200NoRange
)

func (k netFaultKind) String() string {
	switch k {
	case netFaultNone:
		return "none"
	case netFaultHalfStreamEOF:
		return "half_eof"
	case netFaultSilentTruncated206:
		return "silent_trunc_206"
	case netFaultOversized206:
		return "oversized_206"
	case netFaultTimeoutDeadline:
		return "deadline_exceeded"
	case netFaultTimeoutNetErr:
		return "net_timeout"
	case netFaultHTTP401Persistent:
		return "http_401"
	case netFaultHTTP401OnceThenOK:
		return "http_401_once"
	case netFaultHTTP429:
		return "http_429"
	case netFaultHTTP502:
		return "http_502"
	case netFaultHTTP200NoRange:
		return "http_200_no_range"
	default:
		return fmt.Sprintf("net(%d)", k)
	}
}

var allNetFaults = []netFaultKind{
	netFaultHalfStreamEOF,
	netFaultSilentTruncated206,
	netFaultOversized206,
	netFaultTimeoutDeadline,
	netFaultTimeoutNetErr,
	netFaultHTTP401Persistent,
	netFaultHTTP401OnceThenOK,
	netFaultHTTP429,
	netFaultHTTP502,
	netFaultHTTP200NoRange,
}

type trackedBody struct {
	data       []byte
	pos        int
	finalErr   error
	openBodies *atomic.Int64
	closeOnce  sync.Once
}

func newTrackedBody(data []byte, finalErr error, counter *atomic.Int64) *trackedBody {
	counter.Add(1)
	return &trackedBody{data: data, finalErr: finalErr, openBodies: counter}
}

func (b *trackedBody) Read(p []byte) (int, error) {
	if b.pos < len(b.data) {
		n := copy(p, b.data[b.pos:])
		b.pos += n
		if b.pos == len(b.data) && b.finalErr != nil {
			return n, b.finalErr
		}
		return n, nil
	}
	if b.finalErr != nil {
		return 0, b.finalErr
	}
	return 0, io.EOF
}

func (b *trackedBody) Close() error {
	b.closeOnce.Do(func() {
		b.openBodies.Add(-1)
	})
	return nil
}

type voprRoundTripper struct {
	mu           sync.Mutex
	rng          *rand.Rand
	payloadByID  map[string][]byte
	fault        netFaultKind
	targetReqIdx int // -1 => apply to all requests in tick; >=0 => trigger starting at reqIdx
	tickReqCount int
	faultFired   bool
	openBodies   atomic.Int64
	totalReqs    atomic.Int64
	injected     atomic.Int64
}

func newVOPRRoundTripper(seed uint64, payloads map[string][]byte) *voprRoundTripper {
	return &voprRoundTripper{
		rng:          rand.New(rand.NewPCG(seed, seed^0x3c6ef372fe94f82b)),
		payloadByID:  payloads,
		targetReqIdx: -1,
	}
}

func (rt *voprRoundTripper) ConfigureTick(fault netFaultKind, targetReqIdx int) {
	rt.mu.Lock()
	rt.fault = fault
	rt.targetReqIdx = targetReqIdx
	rt.tickReqCount = 0
	rt.faultFired = false
	rt.mu.Unlock()
}

func (rt *voprRoundTripper) OpenBodies() int64 {
	return rt.openBodies.Load()
}

func (rt *voprRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rt.totalReqs.Add(1)
	bookID := strings.TrimPrefix(req.URL.Path, "/file/")
	if idx := strings.IndexByte(bookID, '/'); idx >= 0 {
		bookID = bookID[:idx]
	}

	rt.mu.Lock()
	payload := rt.payloadByID[bookID]
	fault := rt.fault
	reqIdx := rt.tickReqCount
	rt.tickReqCount++
	shouldInject := fault != netFaultNone && (rt.targetReqIdx < 0 || reqIdx >= rt.targetReqIdx)
	if shouldInject && fault == netFaultHTTP401OnceThenOK {
		if rt.faultFired {
			shouldInject = false
		} else {
			rt.faultFired = true
		}
	}
	var cutFrac int
	if shouldInject {
		cutFrac = rt.rng.IntN(100)
	}
	rt.mu.Unlock()

	if payload == nil {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Header:     make(http.Header),
			Body:       newTrackedBody([]byte("not found"), nil, &rt.openBodies),
			Request:    req,
		}, nil
	}

	start, end, ok := parseRangeHeader(req.Header.Get("Range"), int64(len(payload)))
	if !ok {
		return &http.Response{
			StatusCode: http.StatusRequestedRangeNotSatisfiable,
			Header:     make(http.Header),
			Body:       newTrackedBody([]byte("bad range"), nil, &rt.openBodies),
			Request:    req,
		}, nil
	}
	slice := payload[start : end+1]

	if shouldInject {
		rt.injected.Add(1)
		switch fault {
		case netFaultTimeoutDeadline:
			return nil, context.DeadlineExceeded
		case netFaultTimeoutNetErr:
			return nil, voprNetTimeoutError{}
		case netFaultHTTP401Persistent, netFaultHTTP401OnceThenOK:
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     make(http.Header),
				Body:       newTrackedBody(bytes.Repeat([]byte("unauthorized-"), 32), nil, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultHTTP429:
			hdr := make(http.Header)
			hdr.Set("Retry-After", "1")
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     hdr,
				Body:       newTrackedBody([]byte("rate limited"), nil, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultHTTP502:
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     make(http.Header),
				Body:       newTrackedBody([]byte("<html>502 Bad Gateway</html>"), nil, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultHTTP200NoRange:
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       newTrackedBody(payload, nil, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultHalfStreamEOF:
			cut := 0
			if len(slice) > 1 {
				cut = (len(slice) * cutFrac) / 100
				if cut >= len(slice) {
					cut = len(slice) - 1
				}
			}
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       newTrackedBody(slice[:cut], io.ErrUnexpectedEOF, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultSilentTruncated206:
			cut := 0
			if len(slice) > 1 {
				cut = (len(slice) * cutFrac) / 100
				if cut >= len(slice) {
					cut = len(slice) - 1
				}
			}
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       newTrackedBody(slice[:cut], nil, &rt.openBodies),
				Request:    req,
			}, nil
		case netFaultOversized206:
			over := append(append([]byte(nil), slice...), bytes.Repeat([]byte("X"), 64)...)
			hdr := make(http.Header)
			hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			return &http.Response{
				StatusCode: http.StatusPartialContent,
				Header:     hdr,
				Body:       newTrackedBody(over, nil, &rt.openBodies),
				Request:    req,
			}, nil
		}
	}

	hdr := make(http.Header)
	hdr.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
	hdr.Set("Content-Length", strconv.Itoa(len(slice)))
	return &http.Response{
		StatusCode: http.StatusPartialContent,
		Header:     hdr,
		Body:       newTrackedBody(slice, nil, &rt.openBodies),
		Request:    req,
	}, nil
}

// =============================================================================
// DeterministicFaultInjector: Layer 2 (Local Cache Disk ENOSPC)
// =============================================================================

type voprDiskFault uint8

const (
	voprDiskNone voprDiskFault = iota
	voprDiskCreateTempENOSPC
	voprDiskWriteZeroENOSPC
	voprDiskWritePartialENOSPC
	voprDiskSyncENOSPC
	voprDiskCloseENOSPC
	voprDiskRenameENOSPC
)

func (f voprDiskFault) String() string {
	switch f {
	case voprDiskNone:
		return "disk_none"
	case voprDiskCreateTempENOSPC:
		return "disk_createtemp_enospc"
	case voprDiskWriteZeroENOSPC:
		return "disk_write0_enospc"
	case voprDiskWritePartialENOSPC:
		return "disk_write_partial_enospc"
	case voprDiskSyncENOSPC:
		return "disk_sync_enospc"
	case voprDiskCloseENOSPC:
		return "disk_close_enospc"
	case voprDiskRenameENOSPC:
		return "disk_rename_enospc"
	default:
		return fmt.Sprintf("disk(%d)", f)
	}
}

var allVOPRDiskFaults = []voprDiskFault{
	voprDiskCreateTempENOSPC,
	voprDiskWriteZeroENOSPC,
	voprDiskWritePartialENOSPC,
	voprDiskSyncENOSPC,
	voprDiskCloseENOSPC,
	voprDiskRenameENOSPC,
}

type voprDiskInjector struct {
	mu            sync.Mutex
	rng           *rand.Rand
	fault         voprDiskFault
	openTempFiles atomic.Int64
	injected      atomic.Int64
}

func newVOPRDiskInjector(seed uint64) *voprDiskInjector {
	return &voprDiskInjector{
		rng: rand.New(rand.NewPCG(seed^0x6a09e667f3bcc908, seed+19)),
	}
}

func (d *voprDiskInjector) SetFault(f voprDiskFault) {
	d.mu.Lock()
	d.fault = f
	d.mu.Unlock()
}

func (d *voprDiskInjector) currentFault() voprDiskFault {
	d.mu.Lock()
	f := d.fault
	d.mu.Unlock()
	return f
}

func (d *voprDiskInjector) partialLen(n int) int {
	if n <= 1 {
		return 0
	}
	d.mu.Lock()
	k := 1 + d.rng.IntN(n-1)
	d.mu.Unlock()
	return k
}

func (d *voprDiskInjector) OpenTempFiles() int64 {
	return d.openTempFiles.Load()
}

func (d *voprDiskInjector) Ops() *cache.DiskOpsForTest {
	return &cache.DiskOpsForTest{
		CreateTemp: func(dir, pattern string) (cache.TempFileForTest, error) {
			fault := d.currentFault()
			if fault == voprDiskCreateTempENOSPC {
				d.injected.Add(1)
				return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOSPC}
			}
			f, err := os.CreateTemp(dir, pattern)
			if err != nil {
				return nil, err
			}
			d.openTempFiles.Add(1)
			return &voprTempFile{file: f, fault: fault, inj: d}, nil
		},
		Rename: func(oldpath, newpath string) error {
			if d.currentFault() == voprDiskRenameENOSPC {
				d.injected.Add(1)
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.ENOSPC}
			}
			return os.Rename(oldpath, newpath)
		},
		Remove: os.Remove,
	}
}

type voprTempFile struct {
	file      *os.File
	fault     voprDiskFault
	inj       *voprDiskInjector
	closeOnce sync.Once
}

func (f *voprTempFile) Name() string              { return f.file.Name() }
func (f *voprTempFile) Chmod(m os.FileMode) error { return f.file.Chmod(m) }
func (f *voprTempFile) Write(p []byte) (int, error) {
	switch f.fault {
	case voprDiskWriteZeroENOSPC:
		f.inj.injected.Add(1)
		return 0, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
	case voprDiskWritePartialENOSPC:
		f.inj.injected.Add(1)
		prefix := f.inj.partialLen(len(p))
		if prefix > 0 {
			n, err := f.file.Write(p[:prefix])
			if err != nil {
				return n, err
			}
			return n, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
		}
		return 0, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
	default:
		return f.file.Write(p)
	}
}

func (f *voprTempFile) Sync() error {
	if f.fault == voprDiskSyncENOSPC {
		f.inj.injected.Add(1)
		return &os.PathError{Op: "sync", Path: f.file.Name(), Err: syscall.ENOSPC}
	}
	// Skip kernel fdatasync on healthy VOPR ticks (still tested on real *os.File in
	// TestMiniVOPR_DeterministicRegressionEdgeCases) so 64 seeds stay fast under -race.
	return nil
}

func (f *voprTempFile) Close() error {
	var closeErr error
	firstClose := false
	f.closeOnce.Do(func() {
		firstClose = true
		closeErr = f.file.Close()
		f.inj.openTempFiles.Add(-1)
	})
	if firstClose && f.fault == voprDiskCloseENOSPC {
		f.inj.injected.Add(1)
		return &os.PathError{Op: "close", Path: f.file.Name(), Err: syscall.ENOSPC}
	}
	return closeErr
}

// =============================================================================
// DeterministicFaultInjector: Layer 3 (Direct io.ReaderAt)
// =============================================================================

type readerAtFaultKind uint8

const (
	readerFaultNone readerAtFaultKind = iota
	readerFaultHalfEOF
	readerFaultSilentShort
	readerFaultDeadline
	readerFaultNetTimeout
	readerFaultHTTP401
	readerFaultHTTP429
	readerFaultHTTP502
	readerFaultENOSPC
	readerFaultEIO
	readerFaultTailEOFOK
)

func (k readerAtFaultKind) String() string {
	switch k {
	case readerFaultNone:
		return "none"
	case readerFaultHalfEOF:
		return "half_eof"
	case readerFaultSilentShort:
		return "silent_short"
	case readerFaultDeadline:
		return "deadline"
	case readerFaultNetTimeout:
		return "net_timeout"
	case readerFaultHTTP401:
		return "http_401"
	case readerFaultHTTP429:
		return "http_429"
	case readerFaultHTTP502:
		return "http_502"
	case readerFaultENOSPC:
		return "enospc"
	case readerFaultEIO:
		return "eio"
	case readerFaultTailEOFOK:
		return "tail_eof_ok"
	default:
		return fmt.Sprintf("reader(%d)", k)
	}
}

var allReaderAtFaults = []readerAtFaultKind{
	readerFaultHalfEOF,
	readerFaultSilentShort,
	readerFaultDeadline,
	readerFaultNetTimeout,
	readerFaultHTTP401,
	readerFaultHTTP429,
	readerFaultHTTP502,
	readerFaultENOSPC,
	readerFaultEIO,
	readerFaultTailEOFOK,
}

type voprReaderAtInjector struct {
	mu            sync.Mutex
	rng           *rand.Rand
	fault         readerAtFaultKind
	targetReadIdx int
	tickReads     int
	openReaders   atomic.Int64
	injected      atomic.Int64
}

func newVOPRReaderAtInjector(seed uint64) *voprReaderAtInjector {
	return &voprReaderAtInjector{
		rng:           rand.New(rand.NewPCG(seed^0xbb67ae8584caa73b, seed+31)),
		targetReadIdx: 0,
	}
}

func (r *voprReaderAtInjector) ConfigureTick(fault readerAtFaultKind, targetReadIdx int) {
	r.mu.Lock()
	r.fault = fault
	r.targetReadIdx = targetReadIdx
	r.tickReads = 0
	r.mu.Unlock()
}

func (r *voprReaderAtInjector) OpenReaders() int64 {
	return r.openReaders.Load()
}

func (r *voprReaderAtInjector) Open(raw []byte) ReaderAtCloser {
	r.openReaders.Add(1)
	return &voprTrackedReaderAt{raw: raw, inj: r}
}

type voprTrackedReaderAt struct {
	raw       []byte
	inj       *voprReaderAtInjector
	closeOnce sync.Once
}

func (r *voprTrackedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.raw)) {
		return 0, io.EOF
	}
	r.inj.mu.Lock()
	fault := r.inj.fault
	idx := r.inj.tickReads
	r.inj.tickReads++
	shouldInject := fault != readerFaultNone && idx >= r.inj.targetReadIdx
	cutFrac := 0
	if shouldInject {
		cutFrac = r.inj.rng.IntN(100)
	}
	r.inj.mu.Unlock()

	avail := r.raw[off:]
	need := len(p)
	atTail := int64(need) >= int64(len(avail))
	if atTail {
		need = len(avail)
	}

	if shouldInject {
		switch fault {
		case readerFaultTailEOFOK:
			// Legal io.ReaderAt behavior: return (len(p), io.EOF) when reading exact tail.
			n := copy(p, avail)
			if atTail {
				return n, io.EOF
			}
			return n, nil
		case readerFaultHalfEOF:
			r.inj.injected.Add(1)
			cut := 0
			if need > 1 {
				cut = (need * cutFrac) / 100
				if cut >= need {
					cut = need - 1
				}
			}
			n := copy(p[:cut], avail[:cut])
			return n, wrapRemoteIOError(io.ErrUnexpectedEOF)
		case readerFaultSilentShort:
			r.inj.injected.Add(1)
			// Return partial bytes with wrapped transport error on half of ticks or bare short read
			// with nil error (to prove readFullAt and pdfRangeReader reject zero-padded reads).
			cut := 0
			if need > 1 {
				cut = 1 + ((need - 1) * cutFrac / 100)
				if cut >= need {
					cut = need - 1
				}
			}
			n := copy(p[:cut], avail[:cut])
			return n, wrapRemoteIOError(fmt.Errorf("short streaming read (%d/%d): %w", n, need, io.ErrUnexpectedEOF))
		case readerFaultDeadline:
			r.inj.injected.Add(1)
			return 0, context.DeadlineExceeded
		case readerFaultNetTimeout:
			r.inj.injected.Add(1)
			return 0, voprNetTimeoutError{}
		case readerFaultHTTP401:
			r.inj.injected.Add(1)
			return 0, wrapRemoteIOError(errors.New("range request returned HTTP 401"))
		case readerFaultHTTP429:
			r.inj.injected.Add(1)
			return 0, wrapRemoteIOError(errors.New("range request returned HTTP 429"))
		case readerFaultHTTP502:
			r.inj.injected.Add(1)
			return 0, wrapRemoteIOError(errors.New("range request returned HTTP 502"))
		case readerFaultENOSPC:
			r.inj.injected.Add(1)
			return 0, &os.PathError{Op: "write", Path: "range-cache", Err: syscall.ENOSPC}
		case readerFaultEIO:
			r.inj.injected.Add(1)
			return 0, &os.PathError{Op: "read", Path: "archive", Err: syscall.EIO}
		}
	}

	n := copy(p, avail)
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (r *voprTrackedReaderAt) Close() error {
	r.closeOnce.Do(func() {
		r.inj.openReaders.Add(-1)
	})
	return nil
}

// =============================================================================
// 4 Ironclad VOPR Invariant Assertions
// =============================================================================

func assertNoCorruptOrPasswordMisclassification(t *testing.T, err error, repro string) {
	t.Helper()
	if err == nil {
		return
	}
	if errors.Is(err, ErrInvalidZIP) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault misclassified as ErrInvalidZIP: %v", repro, err)
	}
	if errors.Is(err, ErrInvalidRAR) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault misclassified as ErrInvalidRAR: %v", repro, err)
	}
	if errors.Is(err, ErrInvalidPDF) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault misclassified as ErrInvalidPDF: %v", repro, err)
	}
	if errors.Is(err, ErrInvalidEPUB) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault misclassified as ErrInvalidEPUB: %v", repro, err)
	}
	if errors.Is(err, ErrArchivePasswordInvalid) || errors.Is(err, ErrArchivePasswordRequired) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault misclassified as archive password error: %v", repro, err)
	}
	if isPermanentVolumePrefetchError(err) {
		t.Fatalf("%s: INVARIANT-1 VIOLATION: transient fault marked as permanent volume prefetch error: %v", repro, err)
	}
}

func assertArchiveIndexClean(t *testing.T, ctx context.Context, store *database.Store, book database.Book, golden voprGoldenArchive, repro string) {
	t.Helper()
	raw, ok, err := store.ArchiveIndexRawForVersion(ctx, book.ID, bookVersion(book))
	if err != nil {
		t.Fatalf("%s: query zip_indexes: %v", repro, err)
	}
	if !ok {
		return
	}
	if IsEPUB(book.Name) {
		var rec epubIndexRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			t.Fatalf("%s: poisoned EPUB zip_indexes JSON: %v", repro, err)
		}
		if rec.Layout != database.EPUBLayoutComic || len(rec.Pages) != len(golden.pages) {
			t.Fatalf("%s: poisoned EPUB zip_indexes: layout=%q pages=%d want=%d",
				repro, rec.Layout, len(rec.Pages), len(golden.pages))
		}
		return
	}
	var pages []PageEntry
	if err := json.Unmarshal([]byte(raw), &pages); err != nil {
		t.Fatalf("%s: poisoned zip_indexes JSON: %v", repro, err)
	}
	if len(pages) != len(golden.pages) {
		t.Fatalf("%s: poisoned zip_indexes page count=%d want=%d", repro, len(pages), len(golden.pages))
	}
}

func assertCacheDirZeroDirtyBytesAndNoTempOrphans(
	t *testing.T,
	ctx context.Context,
	store *database.Store,
	cm *cache.Manager,
	cacheRoot string,
	validRangeHashes map[string]struct{},
	validPageHashes map[string]struct{},
	repro string,
) {
	t.Helper()
	var diskFiles, diskBytes int64
	if err := filepath.WalkDir(cacheRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".cache-") || strings.HasSuffix(name, ".tmp") {
			t.Fatalf("%s: INVARIANT-2 VIOLATION: orphan temp file leaked in cache dir: %s", repro, p)
		}
		rel, err := filepath.Rel(cacheRoot, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		h := voprSHA256(raw)
		switch {
		case strings.HasPrefix(relSlash, cache.TypeRange+"/"):
			if _, ok := validRangeHashes[h]; !ok {
				t.Fatalf("%s: INVARIANT-2 VIOLATION: dirty/truncated range block persisted (%s len=%d sha=%s)",
					repro, relSlash, len(raw), h)
			}
		case strings.HasPrefix(relSlash, cache.TypePage+"/"), strings.HasPrefix(relSlash, cache.TypePDFPage+"/"):
			if _, ok := validPageHashes[h]; !ok {
				t.Fatalf("%s: INVARIANT-2 VIOLATION: dirty/truncated page persisted (%s len=%d sha=%s)",
					repro, relSlash, len(raw), h)
			}
		default:
			t.Fatalf("%s: unexpected file in cache dir: %s", repro, relSlash)
		}
		diskFiles++
		diskBytes += int64(len(raw))
		return nil
	}); err != nil {
		t.Fatalf("%s: walk cache root: %v", repro, err)
	}

	stats, err := cm.Stats(ctx)
	if err != nil {
		t.Fatalf("%s: cache Stats: %v", repro, err)
	}
	var statFiles, statBytes int64
	for _, st := range stats {
		statFiles += st.Files
		statBytes += st.Bytes
	}
	if statFiles != diskFiles || statBytes != diskBytes {
		t.Fatalf("%s: INVARIANT-2 VIOLATION: cache_stats_rollup drift: stats=(%d,%d) disk=(%d,%d)",
			repro, statFiles, statBytes, diskFiles, diskBytes)
	}
}

func assertFullByteExactRecovery(
	t *testing.T,
	ctx context.Context,
	svc *Service,
	book database.Book,
	golden voprGoldenArchive,
	repro string,
) {
	t.Helper()
	pages, err := svc.ListPages(WithoutComicInfoCaching(ctx), book)
	if err != nil {
		t.Fatalf("%s: INVARIANT-3 VIOLATION: recovery ListPages(%s) failed: %v", repro, book.Name, err)
	}
	if len(pages) != len(golden.pages) {
		t.Fatalf("%s: INVARIANT-3 VIOLATION: recovery ListPages(%s) count=%d want=%d",
			repro, book.Name, len(pages), len(golden.pages))
	}
	for i, want := range golden.pages {
		pageNum := i + 1
		got, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, pageNum)
		if err != nil {
			t.Fatalf("%s: INVARIANT-3 VIOLATION: recovery ReadPage(%s, %d) failed: %v", repro, book.Name, pageNum, err)
		}
		if got.TotalPages != len(golden.pages) {
			t.Fatalf("%s: recovery TotalPages=%d want=%d", repro, got.TotalPages, len(golden.pages))
		}
		gotHash := voprSHA256(got.Data)
		if gotHash != want.sha256 {
			t.Fatalf("%s: INVARIANT-3 VIOLATION: recovery page %d SHA-256 mismatch: got=%s want=%s (len=%d/%d)",
				repro, pageNum, gotHash, want.sha256, len(got.Data), len(want.data))
		}
		// Second read verifies warm cache also returns identical golden bytes.
		warm, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, pageNum)
		if err != nil || voprSHA256(warm.Data) != want.sha256 {
			t.Fatalf("%s: INVARIANT-3 VIOLATION: warm ReadPage(%s, %d) mismatch err=%v", repro, book.Name, pageNum, err)
		}
	}
}

func waitArchiveGoroutineBaseline(t *testing.T, baseline int, label string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		cur := runtime.NumGoroutine()
		if cur <= baseline+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: INVARIANT-4 VIOLATION: goroutine leak: baseline=%d current=%d", label, baseline, cur)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// =============================================================================
// Fixture DB Setup
// =============================================================================

func setupVOPRStoreAndBooks(
	t *testing.T,
	archives []voprGoldenArchive,
	blockSize int64,
) (*database.Store, map[string]database.Book) {
	t.Helper()
	ctx := t.Context()
	store, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "vopr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	_, _ = store.DB().ExecContext(ctx, `PRAGMA synchronous=OFF`)

	if err := store.SetSetting(ctx, "range_block_size", strconv.FormatInt(blockSize, 10)); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_vopr", Name: "VOPR115", ProviderType: database.Provider115, RootCID: "root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_vopr','lib_vopr','cid_vopr','VOPR','VOPR',?,?,?,'scan')`, len(archives), now, now); err != nil {
		t.Fatal(err)
	}
	books := make(map[string]database.Book, len(archives))
	for i, a := range archives {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id
) VALUES(?,'ser_vopr','lib_vopr',?,'cid_vopr',?,?,?,'sha_vopr',?,?,?,?,?,'scan')`,
			a.id, a.id, a.fileName, len(a.raw), "pick_"+a.id, now, now, i+1, now, now); err != nil {
			t.Fatal(err)
		}
		book, err := store.BookByID(ctx, a.id)
		if err != nil {
			t.Fatal(err)
		}
		if a.password != "" {
			if err := store.SaveArchivePasswordBinding(ctx, book, a.password); err != nil {
				t.Fatal(err)
			}
		}
		books[a.id] = book
	}
	return store, books
}

func precomputeValidHashes(archives []voprGoldenArchive, blockSize int64) (rangeHashes, pageHashes map[string]struct{}) {
	rangeHashes = make(map[string]struct{}, 128)
	pageHashes = make(map[string]struct{}, 32)
	for _, a := range archives {
		for off := int64(0); off < int64(len(a.raw)); off += blockSize {
			end := min(off+blockSize, int64(len(a.raw)))
			rangeHashes[voprSHA256(a.raw[off:end])] = struct{}{}
		}
		for _, p := range a.pages {
			pageHashes[p.sha256] = struct{}{}
		}
	}
	return rangeHashes, pageHashes
}

// =============================================================================
// Test 1: Full-Stack RemoteRange (RoundTripper) + Cache Disk (ENOSPC) Mini-VOPR
// =============================================================================

func TestMiniVOPR_RemoteRangeAndDiskFaultMatrix(t *testing.T) {
	started := time.Now()
	seeds := voprSeeds(t, 64)
	ticksPerSeed := voprTicks(t, 16)
	const blockSize int64 = 1536
	ctx := t.Context()

	archives := []voprGoldenArchive{
		buildVOPRGoldenCBZ(t),
		buildVOPRGoldenEncryptedCBZ(t, "zipcrypto-deflate"),
		buildVOPRGoldenPDF(t),
		buildVOPRGoldenEPUB(t),
	}
	payloads := make(map[string][]byte, len(archives))
	for _, a := range archives {
		payloads[a.id] = a.raw
	}
	validRangeHashes, validPageHashes := precomputeValidHashes(archives, blockSize)

	store, books := setupVOPRStoreAndBooks(t, archives, blockSize)
	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	cacheRoot := filepath.Join(t.TempDir(), "cache")
	diskInj := newVOPRDiskInjector(1)
	cm, err := cache.NewWithDiskOpsForTest(store, cacheRoot, diskInj.Ops())
	if err != nil {
		t.Fatal(err)
	}
	rt := newVOPRRoundTripper(1, payloads)
	logger := testLogger()

	var (
		coordMu sync.Mutex
		coord   = newDownURLCoordinator()
		urlSeq  atomic.Int64
	)

	svc := NewService(store, nil, cm, logger)
	openRemote := func(openCtx context.Context, b database.Book) (ReaderAtCloser, int64, error) {
		coordMu.Lock()
		c := coord
		coordMu.Unlock()
		rr := NewRemoteReaderAtWithBlockSize(openCtx, b, store, nil, cm, logger, blockSize)
		rr.http = &http.Client{Timeout: 5 * time.Second, Transport: rt}
		rr.coord = c
		rr.fetchDownURL = func(_ context.Context, fileID, _, ua string) (oneonefive.Download, error) {
			seq := urlSeq.Add(1)
			return oneonefive.Download{
				URL:       fmt.Sprintf("http://vopr-upstream.invalid/file/%s/v%d", fileID, seq),
				UserAgent: ua,
			}, nil
		}
		if IsPDF(b.Name) {
			return &pdfRangeReader{
				ReaderAtCloser: noopCloseReaderAt{rr},
				blockSize:      blockSize,
				size:           b.Size,
				remaining:      256 << 20,
			}, b.Size, nil
		}
		return noopCloseReaderAt{rr}, b.Size, nil
	}
	svc.zip.open = openRemote
	svc.pdf.open = openRemote
	svc.epub.open = openRemote

	var totalTicks int

	for _, seed := range seeds {
		// Reset deterministic state cleanly between seeds.
		rt.ConfigureTick(netFaultNone, -1)
		diskInj.SetFault(voprDiskNone)
		if err := cm.Clear(ctx, "all"); err != nil {
			t.Fatalf("MA_VOPR_SEED=%d: clear cache: %v", seed, err)
		}
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM zip_indexes; DELETE FROM downurl_cache;`); err != nil {
			t.Fatalf("MA_VOPR_SEED=%d: reset db tables: %v", seed, err)
		}
		svc.zip.directoriesMu.Lock()
		svc.zip.directories = nil
		svc.zip.directoriesMu.Unlock()
		svc.epub.directoriesMu.Lock()
		svc.epub.directories = nil
		svc.epub.directoriesMu.Unlock()
		coordMu.Lock()
		coord = newDownURLCoordinator()
		coordMu.Unlock()

		rng := rand.New(rand.NewPCG(seed, seed^0x510e527fade682d1))
		var trace []string
		repro := func() string {
			return fmt.Sprintf("MA_VOPR_SEED=%d trace=[%s]", seed, strings.Join(trace, "; "))
		}

		for tick := range ticksPerSeed {
			totalTicks++
			arch := archives[rng.IntN(len(archives))]
			book := books[arch.id]
			pageNum := 1 + rng.IntN(len(arch.pages))
			wantPage := arch.pages[pageNum-1]

			var (
				nFault netFaultKind
				dFault voprDiskFault
			)
			switch {
			case tick < len(allNetFaults):
				// Guarantee every seed exercises every HTTP/streaming fault class.
				nFault = allNetFaults[tick]
				if tick%3 == 0 {
					dFault = allVOPRDiskFaults[tick%len(allVOPRDiskFaults)]
				}
			case tick < len(allNetFaults)+4:
				// Exercise pure disk ENOSPC with healthy HTTP Range stream.
				nFault = netFaultNone
				dFault = allVOPRDiskFaults[rng.IntN(len(allVOPRDiskFaults))]
			default:
				if rng.IntN(3) == 0 {
					nFault = netFaultNone
				} else {
					nFault = allNetFaults[rng.IntN(len(allNetFaults))]
				}
				if rng.IntN(2) == 0 {
					dFault = allVOPRDiskFaults[rng.IntN(len(allVOPRDiskFaults))]
				}
			}

			// targetReqIdx in {0, 1, 2} hits EOCD/XRef, CD/PageTree, and PagePayload stages.
			targetReqIdx := rng.IntN(3)
			if nFault == netFaultHTTP401OnceThenOK {
				targetReqIdx = 0
			}
			rt.ConfigureTick(nFault, targetReqIdx)
			diskInj.SetFault(dFault)

			useOptional := rng.IntN(2) == 0
			opMode := rng.IntN(3) // 0=ListPages, 1=ReadPage, 2=ConcurrentBurst
			trace = append(trace, fmt.Sprintf("t%d:%s:net=%s@%d:disk=%s:opt=%t:op=%d",
				tick, arch.fileName, nFault, targetReqIdx, dFault, useOptional, opMode))

			reqCtx := WithoutComicInfoCaching(ctx)
			if useOptional {
				reqCtx = database.WithOptionalCacheWrites(reqCtx, logger)
			}

			switch opMode {
			case 0:
				pages, err := svc.ListPages(reqCtx, book)
				assertNoCorruptOrPasswordMisclassification(t, err, repro())
				if err == nil && len(pages) != len(arch.pages) {
					t.Fatalf("%s: ListPages returned %d pages, want %d", repro(), len(pages), len(arch.pages))
				}
			case 1:
				pd, err := svc.ReadPage(reqCtx, book, pageNum)
				assertNoCorruptOrPasswordMisclassification(t, err, repro())
				if err == nil && voprSHA256(pd.Data) != wantPage.sha256 {
					t.Fatalf("%s: ReadPage(%d) returned corrupt bytes: got=%s want=%s",
						repro(), pageNum, voprSHA256(pd.Data), wantPage.sha256)
				}
			case 2:
				var wg sync.WaitGroup
				errCh := make(chan error, 3)
				for w := range 3 {
					wg.Add(1)
					go func(worker int) {
						defer wg.Done()
						wCtx := WithoutComicInfoCaching(ctx)
						if worker%2 == 0 {
							wCtx = database.WithOptionalCacheWrites(wCtx, logger)
						}
						if worker == 0 {
							pages, lErr := svc.ListPages(wCtx, book)
							if lErr != nil {
								errCh <- lErr
								return
							}
							if len(pages) != len(arch.pages) {
								errCh <- fmt.Errorf("concurrent ListPages count=%d want=%d", len(pages), len(arch.pages))
							}
							return
						}
						pIdx := 1 + (pageNum+worker-1)%len(arch.pages)
						pd, rErr := svc.ReadPage(wCtx, book, pIdx)
						if rErr != nil {
							errCh <- rErr
							return
						}
						if voprSHA256(pd.Data) != arch.pages[pIdx-1].sha256 {
							errCh <- fmt.Errorf("concurrent ReadPage(%d) dirty bytes", pIdx)
						}
					}(w)
				}
				wg.Wait()
				close(errCh)
				for rErr := range errCh {
					assertNoCorruptOrPasswordMisclassification(t, rErr, repro())
				}
			}

			// Per-tick invariant checks: 0 handle leaks, 0 corrupt index, 0 dirty/tmp cache files.
			if bodies := rt.OpenBodies(); bodies != 0 {
				t.Fatalf("%s: INVARIANT-4 VIOLATION: leaked HTTP response bodies=%d", repro(), bodies)
			}
			if openTmp := diskInj.OpenTempFiles(); openTmp != 0 {
				t.Fatalf("%s: INVARIANT-4 VIOLATION: leaked cache temp FDs=%d", repro(), openTmp)
			}
			assertArchiveIndexClean(t, ctx, store, book, arch, repro())
			assertCacheDirZeroDirtyBytesAndNoTempOrphans(t, ctx, store, cm, cacheRoot, validRangeHashes, validPageHashes, repro())
		}

		// End-of-seed full recovery: clear all faults and verify every archive & every page matches golden SHA-256 100%.
		rt.ConfigureTick(netFaultNone, -1)
		diskInj.SetFault(voprDiskNone)
		if len(seeds) == 1 || seed%4 == 1 {
			for _, arch := range archives {
				assertFullByteExactRecovery(t, ctx, svc, books[arch.id], arch, repro()+" recovery("+arch.fileName+")")
			}
		} else {
			// On intermediate seeds, recover the primary rotating archive + a deterministic second archive.
			primary := archives[int(seed)%len(archives)]
			secondary := archives[int(seed+1)%len(archives)]
			assertFullByteExactRecovery(t, ctx, svc, books[primary.id], primary, repro()+" recovery("+primary.fileName+")")
			assertFullByteExactRecovery(t, ctx, svc, books[secondary.id], secondary, repro()+" recovery("+secondary.fileName+")")
		}
		if bodies := rt.OpenBodies(); bodies != 0 {
			t.Fatalf("%s: leaked HTTP bodies after recovery: %d", repro(), bodies)
		}
		if openTmp := diskInj.OpenTempFiles(); openTmp != 0 {
			t.Fatalf("%s: leaked temp FDs after recovery: %d", repro(), openTmp)
		}
		assertCacheDirZeroDirtyBytesAndNoTempOrphans(t, ctx, store, cm, cacheRoot, validRangeHashes, validPageHashes, repro()+" recovery")
	}

	svc.Close()
	if err := cm.Close(); err != nil {
		t.Fatalf("cache.Close: %v", err)
	}
	waitArchiveGoroutineBaseline(t, baselineGoroutines, "TestMiniVOPR_RemoteRangeAndDiskFaultMatrix")
	t.Logf("Mini-VOPR remote range+disk matrix PASS: seeds=%d ticks=%d http_reqs=%d net_faults=%d disk_faults=%d elapsed=%s",
		len(seeds), totalTicks, rt.totalReqs.Load(), rt.injected.Load(), diskInj.injected.Load(), time.Since(started).Round(time.Millisecond))
}

// =============================================================================
// Test 2: Direct io.ReaderAt Streaming Fault Matrix (CBZ, Encrypted CBZ, PDF, EPUB)
// =============================================================================

func TestMiniVOPR_DirectReaderAtFaultMatrix(t *testing.T) {
	started := time.Now()
	seeds := voprSeeds(t, 64)
	ticksPerSeed := voprTicks(t, 12)
	const blockSize int64 = 1536
	ctx := t.Context()

	archives := []voprGoldenArchive{
		buildVOPRGoldenCBZ(t),
		buildVOPRGoldenEncryptedCBZ(t, "zipcrypto-deflate"),
		buildVOPRGoldenPDF(t),
		buildVOPRGoldenEPUB(t),
	}
	payloads := make(map[string][]byte, len(archives))
	for _, a := range archives {
		payloads[a.id] = a.raw
	}
	validRangeHashes, validPageHashes := precomputeValidHashes(archives, blockSize)

	store, books := setupVOPRStoreAndBooks(t, archives, blockSize)
	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	cacheRoot := filepath.Join(t.TempDir(), "cache")
	diskNoSync := newVOPRDiskInjector(2)
	cm, err := cache.NewWithDiskOpsForTest(store, cacheRoot, diskNoSync.Ops())
	if err != nil {
		t.Fatal(err)
	}
	readerInj := newVOPRReaderAtInjector(1)
	svc := NewService(store, nil, cm, testLogger())

	openDirect := func(_ context.Context, b database.Book) (ReaderAtCloser, int64, error) {
		raw := payloads[b.ID]
		r := readerInj.Open(raw)
		if IsPDF(b.Name) {
			return &pdfRangeReader{
				ReaderAtCloser: r,
				blockSize:      blockSize,
				size:           int64(len(raw)),
				remaining:      256 << 20,
			}, int64(len(raw)), nil
		}
		return r, int64(len(raw)), nil
	}
	svc.zip.open = openDirect
	svc.pdf.open = openDirect
	svc.epub.open = openDirect

	var totalTicks int

	for _, seed := range seeds {
		readerInj.ConfigureTick(readerFaultNone, 0)
		if err := cm.Clear(ctx, "all"); err != nil {
			t.Fatalf("MA_VOPR_SEED=%d: clear cache: %v", seed, err)
		}
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM zip_indexes;`); err != nil {
			t.Fatalf("MA_VOPR_SEED=%d: reset zip_indexes: %v", seed, err)
		}
		svc.zip.directoriesMu.Lock()
		svc.zip.directories = nil
		svc.zip.directoriesMu.Unlock()
		svc.epub.directoriesMu.Lock()
		svc.epub.directories = nil
		svc.epub.directoriesMu.Unlock()

		rng := rand.New(rand.NewPCG(seed^0x9b05688c2b3e6c1f, seed+101))
		var trace []string
		repro := func() string {
			return fmt.Sprintf("MA_VOPR_SEED=%d trace=[%s]", seed, strings.Join(trace, "; "))
		}

		for tick := range ticksPerSeed {
			totalTicks++
			arch := archives[rng.IntN(len(archives))]
			book := books[arch.id]
			pageNum := 1 + rng.IntN(len(arch.pages))
			wantPage := arch.pages[pageNum-1]

			var fault readerAtFaultKind
			if tick < len(allReaderAtFaults) {
				fault = allReaderAtFaults[tick]
			} else if rng.IntN(4) == 0 {
				fault = readerFaultNone
			} else {
				fault = allReaderAtFaults[rng.IntN(len(allReaderAtFaults))]
			}
			targetRead := rng.IntN(3)
			readerInj.ConfigureTick(fault, targetRead)

			op := rng.IntN(2)
			trace = append(trace, fmt.Sprintf("t%d:%s:fault=%s@%d:op=%d", tick, arch.fileName, fault, targetRead, op))

			if op == 0 {
				pages, err := svc.ListPages(WithoutComicInfoCaching(ctx), book)
				assertNoCorruptOrPasswordMisclassification(t, err, repro())
				if err == nil && len(pages) != len(arch.pages) {
					t.Fatalf("%s: ListPages count=%d want=%d", repro(), len(pages), len(arch.pages))
				}
			} else {
				pd, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, pageNum)
				assertNoCorruptOrPasswordMisclassification(t, err, repro())
				if err == nil && voprSHA256(pd.Data) != wantPage.sha256 {
					t.Fatalf("%s: ReadPage(%d) dirty bytes", repro(), pageNum)
				}
			}

			if open := readerInj.OpenReaders(); open != 0 {
				t.Fatalf("%s: INVARIANT-4 VIOLATION: leaked ReaderAt handles=%d", repro(), open)
			}
			assertArchiveIndexClean(t, ctx, store, book, arch, repro())
			assertCacheDirZeroDirtyBytesAndNoTempOrphans(t, ctx, store, cm, cacheRoot, validRangeHashes, validPageHashes, repro())
		}

		readerInj.ConfigureTick(readerFaultNone, 0)
		if len(seeds) == 1 || seed%4 == 1 {
			for _, arch := range archives {
				assertFullByteExactRecovery(t, ctx, svc, books[arch.id], arch, repro()+" recovery("+arch.fileName+")")
			}
		} else {
			primary := archives[int(seed)%len(archives)]
			secondary := archives[int(seed+1)%len(archives)]
			assertFullByteExactRecovery(t, ctx, svc, books[primary.id], primary, repro()+" recovery("+primary.fileName+")")
			assertFullByteExactRecovery(t, ctx, svc, books[secondary.id], secondary, repro()+" recovery("+secondary.fileName+")")
		}
		if open := readerInj.OpenReaders(); open != 0 {
			t.Fatalf("%s: leaked ReaderAt handles after recovery: %d", repro(), open)
		}
	}

	svc.Close()
	if err := cm.Close(); err != nil {
		t.Fatalf("cache.Close: %v", err)
	}
	waitArchiveGoroutineBaseline(t, baselineGoroutines, "TestMiniVOPR_DirectReaderAtFaultMatrix")
	t.Logf("Mini-VOPR direct ReaderAt matrix PASS: seeds=%d ticks=%d reader_faults=%d elapsed=%s",
		len(seeds), totalTicks, readerInj.injected.Load(), time.Since(started).Round(time.Millisecond))
}

// =============================================================================
// Test 3: Deterministic Targeted Regression Guards for Root-Caused Defects
// =============================================================================

type bareShortReaderAt struct {
	raw     []byte
	maxRead int
}

func (b bareShortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(b.raw)) {
		return 0, io.EOF
	}
	avail := b.raw[off:]
	limit := len(p)
	if b.maxRead > 0 && limit > b.maxRead {
		limit = b.maxRead
	}
	if limit > len(avail) {
		limit = len(avail)
	}
	return copy(p[:limit], avail[:limit]), nil
}

func (bareShortReaderAt) Close() error { return nil }

type tailEOFReaderAt struct {
	raw []byte
}

func (r tailEOFReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.raw)) {
		return 0, io.EOF
	}
	n := copy(p, r.raw[off:])
	if off+int64(n) == int64(len(r.raw)) {
		return n, io.EOF
	}
	return n, nil
}

func (tailEOFReaderAt) Close() error { return nil }

func TestMiniVOPR_DeterministicRegressionEdgeCases(t *testing.T) {
	ctx := t.Context()

	t.Run("ENOSPC in range cache never maps to ErrInvalidZIP/ErrInvalidPDF/ErrInvalidEPUB", func(t *testing.T) {
		archives := []voprGoldenArchive{
			buildVOPRGoldenCBZ(t),
			buildVOPRGoldenEncryptedCBZ(t, "aes256-ae2"),
			buildVOPRGoldenPDF(t),
			buildVOPRGoldenEPUB(t),
		}
		payloads := make(map[string][]byte, len(archives))
		for _, a := range archives {
			payloads[a.id] = a.raw
		}
		store, books := setupVOPRStoreAndBooks(t, archives, 1024)
		cacheRoot := filepath.Join(t.TempDir(), "cache")
		diskInj := newVOPRDiskInjector(99)
		cm, err := cache.NewWithDiskOpsForTest(store, cacheRoot, diskInj.Ops())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cm.Close() }()

		rt := newVOPRRoundTripper(99, payloads)
		coord := newDownURLCoordinator()
		svc := NewService(store, nil, cm, testLogger())
		defer svc.Close()

		openRemote := func(openCtx context.Context, b database.Book) (ReaderAtCloser, int64, error) {
			rr := NewRemoteReaderAtWithBlockSize(openCtx, b, store, nil, cm, testLogger(), 1024)
			rr.http = &http.Client{Timeout: 5 * time.Second, Transport: rt}
			rr.coord = coord
			rr.fetchDownURL = func(_ context.Context, fileID, _, ua string) (oneonefive.Download, error) {
				return oneonefive.Download{URL: "http://vopr-upstream.invalid/file/" + fileID, UserAgent: ua}, nil
			}
			if IsPDF(b.Name) {
				return &pdfRangeReader{ReaderAtCloser: noopCloseReaderAt{rr}, blockSize: 1024, size: b.Size, remaining: 256 << 20}, b.Size, nil
			}
			return noopCloseReaderAt{rr}, b.Size, nil
		}
		svc.zip.open = openRemote
		svc.pdf.open = openRemote
		svc.epub.open = openRemote

		for _, dFault := range allVOPRDiskFaults {
			diskInj.SetFault(dFault)
			for _, arch := range archives {
				_, err := svc.ListPages(WithoutComicInfoCaching(ctx), books[arch.id])
				if !errors.Is(err, syscall.ENOSPC) {
					t.Fatalf("%s under %s: err=%v, want syscall.ENOSPC", arch.fileName, dFault, err)
				}
				assertNoCorruptOrPasswordMisclassification(t, err, arch.fileName+"/"+dFault.String())
			}
			if open := diskInj.OpenTempFiles(); open != 0 {
				t.Fatalf("%s: leaked temp FDs=%d", dFault, open)
			}
		}

		diskInj.SetFault(voprDiskNone)
		for _, arch := range archives {
			assertFullByteExactRecovery(t, ctx, svc, books[arch.id], arch, "enospc-recovery-"+arch.fileName)
		}
	})

	t.Run("SQLITE_BUSY in range cache never maps to ErrInvalidZIP", func(t *testing.T) {
		cbz := buildVOPRGoldenCBZ(t)
		dbPath := filepath.Join(t.TempDir(), "busy_vopr.db")
		store, err := database.OpenTestStore(t, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		store.DB().SetMaxOpenConns(1)
		if _, err := store.DB().ExecContext(ctx, `PRAGMA busy_timeout=0`); err != nil {
			t.Fatal(err)
		}
		if err := store.UpsertLibrary(ctx, database.Library{
			ID: "lib1", Name: "L", ProviderType: database.Provider115, RootCID: "0", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','c1','S','S',1,?,?,'scan')`, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s1','lib1',?,'c1',?,?,'pick1','sha1',1,?,?,'scan')`,
			cbz.id, cbz.id, cbz.fileName, len(cbz.raw), now, now); err != nil {
			t.Fatal(err)
		}
		book, err := store.BookByID(ctx, cbz.id)
		if err != nil {
			t.Fatal(err)
		}
		cm, err := cache.New(store, filepath.Join(t.TempDir(), "cache"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cm.Close() }()

		rt := newVOPRRoundTripper(77, map[string][]byte{cbz.id: cbz.raw})
		coord := newDownURLCoordinator()
		rr := NewRemoteReaderAtWithBlockSize(ctx, book, store, nil, cm, testLogger(), 1024)
		rr.http = &http.Client{Timeout: 5 * time.Second, Transport: rt}
		rr.coord = coord
		rr.fetchDownURL = func(_ context.Context, fileID, _, ua string) (oneonefive.Download, error) {
			return oneonefive.Download{URL: "http://vopr-upstream.invalid/file/" + fileID, UserAgent: ua}, nil
		}

		// Hold an exclusive SQLite write lock so cache.Manager.put fails with SQLITE_BUSY.
		locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
		if err != nil {
			t.Fatal(err)
		}
		defer locker.Close()
		lockTx, err := locker.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lockTx.Rollback() }()

		_, err = loadZIPDirectory(comicInfoKey{book.ID, bookVersion(book)}, rr, book.Size)
		if err == nil {
			t.Fatal("expected SQLITE_BUSY error under exclusive lock")
		}
		assertNoCorruptOrPasswordMisclassification(t, err, "sqlite-busy-zip")
		if !database.IsBusyError(err) {
			t.Fatalf("expected SQLITE_BUSY error preserved, got %v", err)
		}
	})

	t.Run("pdfRangeReader rejects silent short ReadAt and accepts legal tail io.EOF", func(t *testing.T) {
		pdf := buildVOPRGoldenPDF(t)
		shortPR := &pdfRangeReader{
			ReaderAtCloser: bareShortReaderAt{raw: pdf.raw, maxRead: 32},
			blockSize:      1024,
			size:           int64(len(pdf.raw)),
			remaining:      1 << 20,
		}
		buf := make([]byte, 128)
		if _, err := shortPR.ReadAt(buf, 0); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("pdfRangeReader accepted silent short read: err=%v, want io.ErrUnexpectedEOF", err)
		}

		tailPR := &pdfRangeReader{
			ReaderAtCloser: tailEOFReaderAt{raw: pdf.raw},
			blockSize:      1024,
			size:           int64(len(pdf.raw)),
			remaining:      1 << 20,
		}
		reader := &pdfReader{ctx: ctx, source: tailPR, size: int64(len(pdf.raw)), remaining: pdfParseBudget}
		doc, err := openPDF(reader)
		if err != nil {
			t.Fatalf("openPDF with legal tail io.EOF failed: %v", err)
		}
		entries, err := doc.pageIndex()
		if err != nil || len(entries) != len(pdf.pages) {
			t.Fatalf("pageIndex with legal tail io.EOF: len=%d err=%v", len(entries), err)
		}
	})

	t.Run("ZIP readZIPEntry rejects silent short ReadAt without ErrInvalidZIP checksum false positive", func(t *testing.T) {
		cbz := buildVOPRGoldenCBZ(t)
		store, books := setupVOPRStoreAndBooks(t, []voprGoldenArchive{cbz}, 1024)
		cm, err := cache.New(store, filepath.Join(t.TempDir(), "cache"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cm.Close() }()
		svc := NewService(store, nil, cm, testLogger())
		defer svc.Close()

		// Build valid index first, then inject a silent short ReadAt on entry data read.
		svc.zip.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
			return noopCloseReaderAt{bytes.NewReader(cbz.raw)}, int64(len(cbz.raw)), nil
		}
		pages, err := svc.zip.ListPages(ctx, books[cbz.id])
		if err != nil || len(pages) == 0 {
			t.Fatalf("ListPages: len=%d err=%v", len(pages), err)
		}
		// Warm dataOffset cache cleanly via ReadPage(1), then inject silent short ReadAt
		// on the compressed payload read to prove readFullAt rejects it without ErrInvalidZIP.
		if _, err := svc.zip.ReadPage(ctx, books[cbz.id], 1); err != nil {
			t.Fatalf("warm ReadPage(1): %v", err)
		}
		entry := pages[0]
		_, err = svc.zip.readZIPEntry(ctx, books[cbz.id], entry, 1<<20, "", bareShortReaderAt{raw: cbz.raw, maxRead: 8}, int64(len(cbz.raw)))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("readZIPEntry under silent short read: err=%v, want io.ErrUnexpectedEOF", err)
		}
		if errors.Is(err, ErrInvalidZIP) {
			t.Fatalf("readZIPEntry misclassified short read as ErrInvalidZIP: %v", err)
		}
	})
}
