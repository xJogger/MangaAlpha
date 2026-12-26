package thumbnail

import (
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func makeCalibrationPNG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 24; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func parseCalibrationRange(header string, size int64) (int64, int64, bool) {
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false
	}
	parts := strings.SplitN(strings.TrimPrefix(header, "bytes="), "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, err1 := strconv.ParseInt(parts[0], 10, 64)
	end, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start || start >= size {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

func TestColdCryptCBZFirstPageWithPrefetchAndCoverCalibration(t *testing.T) {
	ctx := t.Context()
	png1 := makeCalibrationPNG(t, color.RGBA{R: 210, G: 50, B: 50, A: 255})
	png2 := makeCalibrationPNG(t, color.RGBA{R: 50, G: 210, B: 80, A: 255})
	png3 := makeCalibrationPNG(t, color.RGBA{R: 50, G: 90, B: 220, A: 255})

	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	for i, imgBytes := range [][]byte{png1, png2, png3} {
		name := fmt.Sprintf("%03d.png", i+1)
		w, err := zw.CreateRaw(&zip.FileHeader{
			Name:               name,
			Method:             zip.Store,
			CRC32:              crc32.ChecksumIEEE(imgBytes),
			CompressedSize64:   uint64(len(imgBytes)),
			UncompressedSize64: uint64(len(imgBytes)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(imgBytes); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	plainCBZ := cbzBuf.Bytes()

	cryptCfg, err := cryptwrap.ValidateAndNormalizeConfig(cryptwrap.Config{
		Enabled:                 true,
		Password:                "cover-cal-pass",
		Password2:               "cover-cal-salt",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase64,
		EncryptedSuffix:         ".bin",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := cryptwrap.NewDecorator(cryptCfg)
	if err != nil {
		t.Fatal(err)
	}
	rc, err := dec.Cipher().EncryptData(bytes.NewReader(plainCBZ))
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	encRelPath := dec.Cipher().EncryptFileName("CalSeries/Vol01.cbz")

	var (
		statCalls  atomic.Int32
		rangeCalls atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			statCalls.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(ciphertext)))
			w.WriteHeader(http.StatusOK)
		case "PROPFIND":
			statCalls.Add(1)
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`,
				r.URL.EscapedPath(), len(ciphertext))
		case http.MethodGet:
			rangeCalls.Add(1)
			start, end, ok := parseCalibrationRange(r.Header.Get("Range"), int64(len(ciphertext)))
			if !ok {
				http.Error(w, "bad range", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(ciphertext)))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(ciphertext[start : end+1])
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "cal_cover.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	wdMgr := webdav.NewManager()
	defer wdMgr.Close()

	archSvc := archive.NewServiceWithWebDAV(store, nil, wdMgr, cm, logger)
	defer archSvc.Close()

	thumbSvc, err := NewWithDataDir(store, filepath.Join(dir, "thumbs"), dir, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer thumbSvc.Close()

	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID: "wd_cal", Name: "WDCal", BaseURL: srv.URL, RatePerSecond: 100,
		},
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_cal", Name: "CalLib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: "wd_cal", RootCID: "webdav:wd_cal:/", RootPath: "/", Enabled: true, CryptEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateLibraryCryptSecret(ctx, "lib_cal", database.LibraryCryptSecret{
		Enabled:                 cryptCfg.Enabled,
		Password:                cryptCfg.Password,
		Password2:               cryptCfg.Password2,
		FilenameEncryption:      cryptCfg.FilenameEncryption,
		DirectoryNameEncryption: cryptCfg.DirectoryNameEncryption,
		FilenameEncoding:        cryptCfg.FilenameEncoding,
		EncryptedSuffix:         cryptCfg.EncryptedSuffix,
	}, true); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_cal','lib_cal','c_cal','CalSeries','CalLib/CalSeries',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_cal','s_cal','lib_cal',?,'c_cal','Vol01.cbz',0,0,1,'',1,?,?,'scan')`,
		encRelPath, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	// Capture the STALE Size=0, NeedSizeCalibration=true book snapshot (like komga/opds/batch callers).
	staleBook, err := store.BookByID(ctx, "b_cal")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Cold first ReadPage calibrates size with Stat <= 1.
	p1, err := archSvc.ReadPage(archive.WithoutComicInfoCaching(ctx), staleBook, 1)
	if err != nil || !bytes.Equal(p1.Data, png1) {
		t.Fatalf("cold ReadPage(1): err=%v len=%d", err, len(p1.Data))
	}
	if got := statCalls.Load(); got != 1 {
		t.Fatalf("expected 1 StatFileSize on cold first read, got %d", got)
	}

	// 2. Cover generation with the STALE Size=0 book MUST NOT silently drop either series or book thumbnail!
	if err := thumbSvc.Generate(ctx, staleBook, p1.Data); err != nil {
		t.Fatalf("Generate(staleBook): %v", err)
	}
	if err := thumbSvc.GenerateBookThumbnail(ctx, staleBook, p1.Data); err != nil {
		t.Fatalf("GenerateBookThumbnail(staleBook): %v", err)
	}
	calibratedBook, err := store.BookByID(ctx, "b_cal")
	if err != nil {
		t.Fatal(err)
	}
	if calibratedBook.Size != int64(len(plainCBZ)) || calibratedBook.NeedSizeCalibration {
		t.Fatalf("unexpected calibrated book: %+v", calibratedBook)
	}
	if ok, err := thumbSvc.HasValid(ctx, "s_cal"); err != nil || !ok {
		t.Fatalf("expected persisted series thumbnail after calibration, ok=%v err=%v", ok, err)
	}
	if ok, err := thumbSvc.HasBookThumbnail(ctx, calibratedBook); err != nil || !ok {
		t.Fatalf("expected persisted book thumbnail after calibration, ok=%v err=%v", ok, err)
	}

	// 3. Prefetch pages 2..3 even when passed the STALE Size=0 book MUST reuse calibrated index with ZERO extra Stat calls!
	archSvc.Prefetch(staleBook, 1, 2)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		// Verify both pages 2 and 3 land in page cache cleanly.
		if _, ok2, _ := cm.Get(ctx, cache.TypePage, fmt.Sprintf("%s:%s:%d", calibratedBook.ID, archive.BookVersion(calibratedBook), 2)); ok2 {
			if _, ok3, _ := cm.Get(ctx, cache.TypePage, fmt.Sprintf("%s:%s:%d", calibratedBook.ID, archive.BookVersion(calibratedBook), 3)); ok3 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	archSvc.Close()

	if got := statCalls.Load(); got > 1 {
		t.Fatalf("Prefetch after first-read calibration issued extra StatFileSize calls: total=%d, budget <= 1", got)
	}
	if got := rangeCalls.Load(); got > 3 {
		t.Fatalf("cold Crypt CBZ + Prefetch exceeded Range budget: %d > 3", got)
	}
}
