package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func archiveRaceDetectorEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func makeBudgetGatePNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

// buildLargeStoredCBZ builds a ~24 MiB multi-block CBZ with real PNGs for pages 1 and 2
// at offset 0 (inside ciphertext block 0) followed by 24 x 1 MiB stored entries so the
// ZIP Central Directory / EOCD lies past 24 MiB.
func buildLargeStoredCBZ(t *testing.T) (cbz []byte, png1 []byte, png2 []byte) {
	t.Helper()
	png1 = makeBudgetGatePNG(t, 32, 32, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	png2 = makeBudgetGatePNG(t, 32, 32, color.RGBA{R: 40, G: 200, B: 80, A: 255})

	filler := bytes.Repeat([]byte{0x5A, 0xA5, 0x33, 0xCC}, (1<<20)/4) // 1 MiB stored entry
	copy(filler, png1)

	var buf bytes.Buffer
	buf.Grow(25 << 20)
	zw := zip.NewWriter(&buf)

	writeRaw := func(name string, data []byte) {
		hdr := &zip.FileHeader{
			Name:               name,
			Method:             zip.Store,
			CRC32:              crc32.ChecksumIEEE(data),
			CompressedSize64:   uint64(len(data)),
			UncompressedSize64: uint64(len(data)),
		}
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			t.Fatalf("CreateRaw(%s): %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", name, err)
		}
	}

	writeRaw("001.png", png1)
	writeRaw("002.png", png2)
	for i := 3; i <= 26; i++ {
		writeRaw(fmt.Sprintf("%03d.png", i), filler)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	if buf.Len() < 24<<20 {
		t.Fatalf("expected >= 24 MiB CBZ, got %d bytes", buf.Len())
	}
	return buf.Bytes(), png1, png2
}

// buildBlockAlignedCBZ builds an N-page stored CBZ where each entry p (1..pages) occupies
// exactly one blockSize-byte Range block [ (p-1)*blockSize, p*blockSize - 1 ].
func buildBlockAlignedCBZ(t *testing.T, pages int, blockSize int) (cbz []byte, payloads [][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	payloads = make([][]byte, pages)
	for i := 1; i <= pages; i++ {
		name := fmt.Sprintf("%03d.png", i)
		headerLen := 30 + len(name)
		dataLen := blockSize - headerLen
		if dataLen <= 64 {
			t.Fatalf("blockSize %d too small for entry %s", blockSize, name)
		}
		basePNG := makeBudgetGatePNG(t, 8, 8, color.RGBA{R: uint8(i * 3), G: uint8(255 - i*2), B: 120, A: 255})
		data := make([]byte, dataLen)
		copy(data, basePNG)
		// Embed page tag in trailing padding so payload identity is unambiguous.
		tag := fmt.Sprintf("PAGE-%03d", i)
		copy(data[len(data)-len(tag):], tag)

		hdr := &zip.FileHeader{
			Name:               name,
			Method:             zip.Store,
			CRC32:              crc32.ChecksumIEEE(data),
			CompressedSize64:   uint64(len(data)),
			UncompressedSize64: uint64(len(data)),
		}
		w, err := zw.CreateRaw(hdr)
		if err != nil {
			t.Fatalf("CreateRaw(%s): %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", name, err)
		}
		if buf.Len() != i*blockSize {
			t.Fatalf("entry %d ended at offset %d, want exact block alignment %d", i, buf.Len(), i*blockSize)
		}
		payloads[i-1] = data
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	return buf.Bytes(), payloads
}

func encryptCBZWithCrypt(t *testing.T, dec *cryptwrap.Decorator, plain []byte) []byte {
	t.Helper()
	rc, err := dec.Cipher().EncryptData(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("EncryptData: %v", err)
	}
	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll ciphertext: %v", err)
	}
	return out
}

func TestColdCryptCBZFirstPageRangeBudgetGate(t *testing.T) {
	ctx := context.Background()
	plainCBZ, png1, png2 := buildLargeStoredCBZ(t)

	cryptCfg, err := cryptwrap.ValidateAndNormalizeConfig(cryptwrap.Config{
		Enabled:                 true,
		Password:                "budget-gate-password",
		Password2:               "budget-gate-salt",
		FilenameEncryption:      cryptwrap.FilenameEncryptionStandard,
		DirectoryNameEncryption: true,
		FilenameEncoding:        cryptwrap.FilenameEncodingBase64,
		EncryptedSuffix:         ".bin",
	}, false)
	if err != nil {
		t.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	dec, err := cryptwrap.NewDecorator(cryptCfg)
	if err != nil {
		t.Fatalf("NewDecorator: %v", err)
	}
	ciphertext := encryptCBZWithCrypt(t, dec, plainCBZ)
	encRelPath := dec.Cipher().EncryptFileName("SeriesA/Vol01.cbz")

	var (
		rangeCalls atomic.Int32
		statCalls  atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			statCalls.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(ciphertext)))
			w.WriteHeader(http.StatusOK)
			return
		case "PROPFIND":
			statCalls.Add(1)
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:getcontentlength>%d</d:getcontentlength></d:prop></d:propstat></d:response></d:multistatus>`,
				r.URL.EscapedPath(), len(ciphertext))
			return
		case http.MethodGet:
			rangeCalls.Add(1)
			start, end, ok := parseRangeHeader(r.Header.Get("Range"), int64(len(ciphertext)))
			if !ok {
				http.Error(w, "range required", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(ciphertext)))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(ciphertext[start : end+1])
			return
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	runCase := func(t *testing.T, name string, zeroRawSize bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			rangeCalls.Store(0)
			statCalls.Store(0)

			dir := t.TempDir()
			store, err := database.Open(filepath.Join(dir, "gate_a.db"))
			if err != nil {
				t.Fatalf("database.Open: %v", err)
			}
			t.Cleanup(func() { _ = store.Close() })

			cacheDir := filepath.Join(dir, "cache")
			cm, err := cache.New(store, cacheDir)
			if err != nil {
				t.Fatalf("cache.New: %v", err)
			}
			t.Cleanup(func() { _ = cm.Close() })

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			wdMgr := webdav.NewManager()
			t.Cleanup(wdMgr.Close)
			svc := NewServiceWithWebDAV(store, nil, wdMgr, cm, logger)
			t.Cleanup(svc.Close)

			if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
				WebDAVAccount: database.WebDAVAccount{
					ID:            "wd_crypt",
					Name:          "WD Crypt",
					BaseURL:       srv.URL,
					RatePerSecond: 100,
				},
			}, false); err != nil {
				t.Fatalf("UpsertWebDAVAccount: %v", err)
			}
			if err := store.UpsertLibrary(ctx, database.Library{
				ID:              "lib_crypt",
				Name:            "CryptLib",
				ProviderType:    database.ProviderWebDAV,
				WebDAVAccountID: "wd_crypt",
				RootCID:         "webdav:wd_crypt:/",
				RootPath:        "/",
				Enabled:         true,
				CryptEnabled:    true,
			}); err != nil {
				t.Fatalf("UpsertLibrary: %v", err)
			}
			if err := store.UpdateLibraryCryptSecret(ctx, "lib_crypt", database.LibraryCryptSecret{
				Enabled:                 cryptCfg.Enabled,
				Password:                cryptCfg.Password,
				Password2:               cryptCfg.Password2,
				FilenameEncryption:      cryptCfg.FilenameEncryption,
				DirectoryNameEncryption: cryptCfg.DirectoryNameEncryption,
				FilenameEncoding:        cryptCfg.FilenameEncoding,
				EncryptedSuffix:         cryptCfg.EncryptedSuffix,
			}, true); err != nil {
				t.Fatalf("UpdateLibraryCryptSecret: %v", err)
			}

			nowStr := time.Now().UTC().Format(time.RFC3339Nano)
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_crypt','lib_crypt','c_crypt','SeriesA','CryptLib/SeriesA',1,?,?,'scan')`, nowStr, nowStr); err != nil {
				t.Fatalf("insert series: %v", err)
			}
			bookSize := int64(len(plainCBZ))
			bookRawSize := int64(len(ciphertext))
			needCal := 0
			if zeroRawSize {
				bookSize = 0
				bookRawSize = 0
				needCal = 1
			}
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_crypt','s_crypt','lib_crypt',?,'c_crypt','Vol01.cbz',?,?,?,'',1,?,?,'scan')`,
				encRelPath, bookSize, bookRawSize, needCal, nowStr, nowStr); err != nil {
				t.Fatalf("insert book: %v", err)
			}

			book, err := store.BookByID(ctx, "b_crypt")
			if err != nil {
				t.Fatalf("BookByID: %v", err)
			}

			// Cold ReadPage(1): must render PNG1 within <= 3 remote Range requests (and <= 1 Stat when rawSize==0).
			p1, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, 1)
			if err != nil {
				t.Fatalf("cold ReadPage(1) failed: %v", err)
			}
			if !bytes.Equal(p1.Data, png1) {
				t.Fatalf("page 1 bytes mismatch: got %d bytes, want %d", len(p1.Data), len(png1))
			}
			p1Ranges := rangeCalls.Load()
			p1Stats := statCalls.Load()
			t.Logf("[%s] cold 24MiB Rclone Crypt CBZ page 1: rangeCalls=%d statCalls=%d", name, p1Ranges, p1Stats)

			if p1Ranges > 3 {
				t.Fatalf("cold 24MiB Crypt CBZ ReadPage(1) used %d Range requests, budget <= 3", p1Ranges)
			}
			if zeroRawSize {
				if p1Stats > 1 {
					t.Fatalf("rawSize==0 calibration used %d Stat calls, budget <= 1", p1Stats)
				}
			} else if p1Stats != 0 {
				t.Fatalf("known rawSize unexpectedly made %d Stat calls, want 0", p1Stats)
			}

			// Reload book from DB so calibrated size is reflected (just like the next HTTP page request).
			bookAfter, err := store.BookByID(ctx, "b_crypt")
			if err != nil {
				t.Fatalf("BookByID after calibration: %v", err)
			}
			if bookAfter.Size != int64(len(plainCBZ)) || bookAfter.RawSize != int64(len(ciphertext)) || bookAfter.NeedSizeCalibration {
				t.Fatalf("unexpected calibrated book metadata: size=%d raw=%d needCal=%v",
					bookAfter.Size, bookAfter.RawSize, bookAfter.NeedSizeCalibration)
			}

			// ReadPage(2) resides in already-cached ciphertext block 0 -> MUST issue 0 network requests!
			rangeCalls.Store(0)
			statCalls.Store(0)
			p2, err := svc.ReadPage(WithoutComicInfoCaching(ctx), bookAfter, 2)
			if err != nil {
				t.Fatalf("ReadPage(2) failed: %v", err)
			}
			if !bytes.Equal(p2.Data, png2) {
				t.Fatalf("page 2 bytes mismatch: got %d bytes, want %d", len(p2.Data), len(png2))
			}
			if gotR, gotS := rangeCalls.Load(), statCalls.Load(); gotR != 0 || gotS != 0 {
				t.Fatalf("ReadPage(2) inside cached block 0 triggered network requests: range=%d stat=%d, want 0/0", gotR, gotS)
			}

			// Verify ciphertext-only disk range cache (no plaintext PNG/ZIP magic written to range/).
			entries, err := os.ReadDir(filepath.Join(cacheDir, cache.TypeRange))
			if err != nil {
				t.Fatalf("readdir range cache: %v", err)
			}
			if len(entries) == 0 {
				t.Fatal("expected cached ciphertext range blocks on disk")
			}
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(cacheDir, cache.TypeRange, ent.Name()))
				if err != nil {
					t.Fatalf("read range block %s: %v", ent.Name(), err)
				}
				if bytes.Contains(raw, []byte("\x89PNG\r\n\x1a\n")) || bytes.Contains(raw, []byte("PK\x03\x04")) {
					t.Fatalf("range cache file %s leaked plaintext PNG/ZIP magic", ent.Name())
				}
			}
		})
	}

	runCase(t, "known_raw_size", false)
	runCase(t, "zero_raw_size_calibration", true)
}

func TestBurstOneJumpPreemptionAndPriorityGate(t *testing.T) {
	ctx := context.Background()
	const (
		totalPages = 85
		blockSize  = 16384
		reqLatency = 120 * time.Millisecond
	)
	cbz, payloads := buildBlockAlignedCBZ(t, totalPages, blockSize)

	var (
		delayEnabled atomic.Bool
		mu           sync.Mutex
		pageReqs     = make(map[int]int)
		arrivalOrder []int
		page2Started = make(chan struct{}, 1)
		page2CancelT = make(chan time.Time, 1)
		page2Cancel  atomic.Bool
		page81Arriv  = make(chan struct{}, 1)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), int64(len(cbz)))
		if !ok {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		pageNum := 0
		if start < int64(totalPages*blockSize) && start%blockSize == 0 {
			pageNum = int(start/blockSize) + 1
		}
		if pageNum > 0 {
			mu.Lock()
			pageReqs[pageNum]++
			if delayEnabled.Load() {
				arrivalOrder = append(arrivalOrder, pageNum)
			}
			mu.Unlock()
		}
		if delayEnabled.Load() {
			if pageNum == 2 {
				select {
				case page2Started <- struct{}{}:
				default:
				}
			}
			if pageNum == 81 {
				select {
				case page81Arriv <- struct{}{}:
				default:
				}
			}
			timer := time.NewTimer(reqLatency)
			select {
			case <-r.Context().Done():
				timer.Stop()
				if pageNum == 2 && page2Cancel.CompareAndSwap(false, true) {
					page2CancelT <- time.Now()
				}
				return
			case <-timer.C:
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(cbz)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(cbz[start : end+1])
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "gate_b.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetSetting(ctx, "range_block_size", strconv.Itoa(blockSize)); err != nil {
		t.Fatalf("SetSetting range_block_size: %v", err)
	}

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	t.Cleanup(func() { _ = cm.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	wdMgr := webdav.NewManager()
	t.Cleanup(wdMgr.Close)
	svc := NewServiceWithWebDAV(store, nil, wdMgr, cm, logger)
	t.Cleanup(svc.Close)

	// Start with high rate only to build the ZIP central directory index cleanly.
	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_jump",
			Name:          "WD Jump",
			BaseURL:       srv.URL,
			RatePerSecond: 100,
		},
	}, false); err != nil {
		t.Fatalf("UpsertWebDAVAccount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID:              "lib_jump",
		Name:            "JumpLib",
		ProviderType:    database.ProviderWebDAV,
		WebDAVAccountID: "wd_jump",
		RootCID:         "webdav:wd_jump:/",
		RootPath:        "/",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_jump','lib_jump','c_jump','S','JumpLib/S',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatalf("insert series: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_jump','s_jump','lib_jump','S/vol.cbz','c_jump','vol.cbz',?,'',1,?,?,'scan')`,
		len(cbz), nowStr, nowStr); err != nil {
		t.Fatalf("insert book: %v", err)
	}
	book, err := store.BookByID(ctx, "b_jump")
	if err != nil {
		t.Fatalf("BookByID: %v", err)
	}

	// Pre-build ZIP page index so jump test measures pure page Range traffic & dual-channel token preemption.
	pages, err := svc.ListPages(WithoutComicInfoCaching(ctx), book)
	if err != nil || len(pages) != totalPages {
		t.Fatalf("ListPages: len=%d err=%v", len(pages), err)
	}
	if err := cm.Clear(ctx, cache.TypeRange); err != nil {
		t.Fatalf("Clear range cache: %v", err)
	}

	// Switch account to burst=1 (int(1.8)==1 => burst=1, refill every ~556ms) and enable 120ms latency.
	wdMgr.RemoveAccount("wd_jump")
	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID:            "wd_jump",
			Name:          "WD Jump",
			BaseURL:       srv.URL,
			RatePerSecond: 1.8, // max(1, int(1.8)) == 1 => strict burst=1
		},
	}, false); err != nil {
		t.Fatalf("Update WebDAV account to burst=1: %v", err)
	}
	mu.Lock()
	pageReqs = make(map[int]int)
	arrivalOrder = nil
	mu.Unlock()
	delayEnabled.Store(true)

	// 1. Open page 1 (consumes initial burst=1 token + 120ms).
	p1, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, 1)
	if err != nil || !bytes.Equal(p1.Data, payloads[0]) {
		t.Fatalf("ReadPage(1): err=%v len=%d", err, len(p1.Data))
	}

	// 2. Trigger background prefetch for pages 2..5 and wait until page 2 is in-flight on the server.
	svc.Prefetch(book, 1, 4)
	select {
	case <-page2Started:
	case <-time.After(2 * time.Second):
		t.Fatal("page 2 prefetch did not reach mock server")
	}

	// Wait 20ms into page 2's 120ms HTTP Range fetch, then jump to page 80.
	time.Sleep(20 * time.Millisecond)

	jumpAt := time.Now()
	// Start page 80's prefetch window (canceling 2..5 and queuing page 81 on WaitLow),
	// then immediately issue foreground ReadPage(80) on WaitHigh while bucket is empty.
	svc.Prefetch(book, 80, 4)

	var cancelElapsed time.Duration
	select {
	case canceledAt := <-page2CancelT:
		cancelElapsed = canceledAt.Sub(jumpAt)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("page 2 in-flight prefetch was not canceled promptly on jump to page 80")
	}

	// Give page 81's low-priority goroutine a few ms to enter WaitLow before page 80 enters WaitHigh,
	// proving high-priority WaitHigh preempts an already-queued WaitLow caller.
	time.Sleep(5 * time.Millisecond)

	p80, err := svc.ReadPage(WithoutComicInfoCaching(ctx), book, 80)
	if err != nil || !bytes.Equal(p80.Data, payloads[79]) {
		t.Fatalf("ReadPage(80): err=%v len=%d", err, len(p80.Data))
	}

	// Wait briefly for queued low-priority page 81 to arrive AFTER page 80 so we confirm
	// both pages genuinely competed on the burst=1 DualChannelLimiter and page 80 won.
	select {
	case <-page81Arriv:
	case <-time.After(2 * time.Second):
		t.Fatal("queued low-priority page 81 never arrived after page 80 completed")
	}

	// Stop further background prefetches cleanly before inspecting counters.
	svc.Close()

	mu.Lock()
	reqsCopy := make(map[int]int, len(pageReqs))
	for k, v := range pageReqs {
		reqsCopy[k] = v
	}
	orderCopy := append([]int(nil), arrivalOrder...)
	mu.Unlock()

	t.Logf("burst=1 jump preemption: cancelElapsed=%v arrivalOrder=%v pageReqs(3..5)=[%d,%d,%d]",
		cancelElapsed, orderCopy, reqsCopy[3], reqsCopy[4], reqsCopy[5])

	cancelLimit := 20 * time.Millisecond
	if archiveRaceDetectorEnabled() {
		cancelLimit = 100 * time.Millisecond
	}
	if cancelElapsed >= cancelLimit {
		t.Fatalf("stale page 2 prefetch cancel took %v, want < %v (race=%v)", cancelElapsed, cancelLimit, archiveRaceDetectorEnabled())
	}
	for _, p := range []int{3, 4, 5} {
		if reqsCopy[p] != 0 {
			t.Fatalf("canceled window page %d made %d network requests, want 0", p, reqsCopy[p])
		}
	}

	idx80, idx81 := -1, -1
	for i, p := range orderCopy {
		if p == 80 && idx80 < 0 {
			idx80 = i
		}
		if p == 81 && idx81 < 0 {
			idx81 = i
		}
	}
	if idx80 < 0 || idx81 < 0 {
		t.Fatalf("expected both page 80 and page 81 in arrivalOrder, got %v", orderCopy)
	}
	if idx81 < idx80 {
		t.Fatalf("low-priority page 81 preempted high-priority page 80: arrivalOrder=%v", orderCopy)
	}

	// Sanity check: verify sequential sliding window extends without canceling in-flight reads.
	t.Run("sequential_window_zero_waste", func(t *testing.T) {
		var seqCanceled atomic.Int32
		seqDone := make(chan int, 16)
		pf := newPagePrefetcher(func(ctx context.Context, _ database.Book, page int) (PageData, error) {
			timer := time.NewTimer(15 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				seqCanceled.Add(1)
				return PageData{}, ctx.Err()
			case <-timer.C:
				seqDone <- page
				return PageData{TotalPages: totalPages}, nil
			}
		})
		defer pf.close()

		pf.start(book, 10, 2) // starts prefetching 11, 12
		time.Sleep(5 * time.Millisecond)
		pf.start(book, 11, 2) // user turns to page 11 while 11 is in-flight -> extends window to 13 without canceling
		// Wait for page 11 to finish, then turn to page 12 -> extends window to 14 without canceling.
		got := make(map[int]bool)
		deadline := time.After(time.Second)
		for !got[11] {
			select {
			case p := <-seqDone:
				got[p] = true
			case <-deadline:
				t.Fatalf("timed out waiting for page 11: got=%v", got)
			}
		}
		pf.start(book, 12, 2)
		for len(got) < 4 {
			select {
			case p := <-seqDone:
				got[p] = true
			case <-deadline:
				t.Fatalf("sequential window only completed %v, want pages 11..14", got)
			}
		}
		if seqCanceled.Load() != 0 {
			t.Fatalf("sequential reading caused %d canceled prefetches, want 0", seqCanceled.Load())
		}
		for _, want := range []int{11, 12, 13, 14} {
			if !got[want] {
				t.Fatalf("sequential window missed page %d: got=%v", want, got)
			}
		}
	})
}

// TestColdZeroSizeCBZFirstReadPersistsComicInfo is a regression gate verifying that
// when a cold archive initially stored with Size=0 (e.g. virtual/crypt mount before calibration)
// is first read via ReadPage or ListPages, queueComicInfo receives the post-calibration book
// rather than the stale Size=0 candidate so ComicInfo.xml persists instead of failing version check.
func TestColdZeroSizeCBZFirstReadPersistsComicInfo(t *testing.T) {
	ctx := context.Background()
	png1 := makeBudgetGatePNG(t, 16, 16, color.RGBA{R: 180, G: 90, B: 40, A: 255})
	comicXML := []byte(`<ComicInfo><Title>Calibrated Cold Title</Title><Summary>Persisted after size calibration</Summary></ComicInfo>`)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, ent := range []struct {
		name string
		data []byte
	}{
		{"001.png", png1},
		{"ComicInfo.xml", comicXML},
	} {
		w, err := zw.Create(ent.name)
		if err != nil {
			t.Fatalf("zip.Create(%s): %v", ent.name, err)
		}
		if _, err := w.Write(ent.data); err != nil {
			t.Fatalf("zip.Write(%s): %v", ent.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	cbzBytes := buf.Bytes()

	dir := t.TempDir()
	libRoot := filepath.Join(dir, "comics")
	if err := os.MkdirAll(filepath.Join(libRoot, "ColdSeries"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libRoot, "ColdSeries", "Vol01.cbz"), cbzBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := database.OpenTestStore(t, filepath.Join(dir, "cold_ci.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cm.Close() })

	svc := NewService(store, nil, cm, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(svc.Close)
	svc.SetComicInfoParser(func(r io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
		raw, rErr := io.ReadAll(r)
		if rErr != nil {
			return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, rErr
		}
		if !bytes.Contains(raw, []byte("Calibrated Cold Title")) {
			return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, fmt.Errorf("unexpected xml: %s", string(raw))
		}
		return database.BookScrapedMetadata{
			Title:   "Calibrated Cold Title",
			Summary: "Persisted after size calibration",
		}, database.SeriesComicInfoBackfill{}, nil
	})

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_cold_ci", Name: "ColdCILib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_cold_ci','lib_cold_ci','ColdSeries','ColdSeries','ColdCILib/ColdSeries',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	// Seed book with Size=0 & need_size_calibration=1 to trigger first-read calibration.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_cold_ci','s_cold_ci','lib_cold_ci','ColdSeries/Vol01.cbz','ColdSeries','Vol01.cbz',0,0,1,'',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}

	book, err := store.BookByID(ctx, "b_cold_ci")
	if err != nil {
		t.Fatal(err)
	}
	if book.Size != 0 {
		t.Fatalf("expected initial book size 0, got %d", book.Size)
	}

	// First ReadPage (WITHOUT WithoutComicInfoCaching) calibrates size and queues async ComicInfo extraction.
	p1, err := svc.ReadPage(ctx, book, 1)
	if err != nil || !bytes.Equal(p1.Data, png1) {
		t.Fatalf("first ReadPage on cold size=0 CBZ: err=%v len=%d", err, len(p1.Data))
	}

	// Wait for background ComicInfo extraction to persist parsed metadata.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		meta, ok, mErr := store.BookMetadataByID(ctx, "b_cold_ci")
		if mErr == nil && ok && meta.ComicInfoStatus == ComicInfoParsed && meta.Title == "Calibrated Cold Title" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	meta, ok, mErr := store.BookMetadataByID(ctx, "b_cold_ci")
	t.Fatalf("cold size=0 CBZ ComicInfo was not persisted (dropped by stale version?): ok=%v err=%v status=%q title=%q",
		ok, mErr, meta.ComicInfoStatus, meta.Title)
}

func TestArchiveSharedFlightForegroundPromotesLowPriority(t *testing.T) {
	ctx := context.Background()
	cbz, _ := buildBlockAlignedCBZ(t, 3, 16384)

	var (
		mu      sync.Mutex
		arrived []string
	)
	record := func(path string) {
		mu.Lock()
		arrived = append(arrived, path)
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "blocker.cbz") {
			record("blocker")
		} else if strings.Contains(r.URL.Path, "target.cbz") {
			record("target")
		}
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), int64(len(cbz)))
		if !ok {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(cbz)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(cbz[start : end+1])
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "arch_promote.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetSetting(ctx, "range_block_size", strconv.Itoa(len(cbz))); err != nil {
		t.Fatal(err)
	}

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cm.Close() })

	wdMgr := webdav.NewManager()
	t.Cleanup(wdMgr.Close)
	svc := NewServiceWithWebDAV(store, nil, wdMgr, cm, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(svc.Close)

	// burst=1, rps=4 (250ms/token).
	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID: "wd_prom", Name: "WDProm", BaseURL: srv.URL, RatePerSecond: 1.8, // int(1.8)==1 => burst=1
		},
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_prom", Name: "PromLib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: "wd_prom", RootCID: "webdav:wd_prom:/", RootPath: "/", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_prom','lib_prom','c_prom','S','PromLib/S',3,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct{ id, file string }{
		{"b_drain", "S/drain.cbz"},
		{"b_blocker", "S/blocker.cbz"},
		{"b_target", "S/target.cbz"},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s_prom','lib_prom',?,'c_prom',?,?,'',1,?,?,'scan')`,
			b.id, b.file, filepath.Base(b.file), len(cbz), nowStr, nowStr); err != nil {
			t.Fatal(err)
		}
	}
	drainBook, _ := store.BookByID(ctx, "b_drain")
	blockerBook, _ := store.BookByID(ctx, "b_blocker")
	targetBook, _ := store.BookByID(ctx, "b_target")

	// Consume the single burst=1 token with drainBook.
	if _, err := svc.ListPages(WithoutComicInfoCaching(ctx), drainBook); err != nil {
		t.Fatalf("drain ListPages: %v", err)
	}
	mu.Lock()
	arrived = nil
	mu.Unlock()

	var wg sync.WaitGroup
	// Enqueue low-priority blockerBook FIRST.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, lErr := svc.ListPages(WithoutComicInfoCaching(netlimit.WithLowPriority(ctx)), blockerBook); lErr != nil {
			t.Errorf("blocker ListPages: %v", lErr)
		}
	}()
	time.Sleep(25 * time.Millisecond)

	// Enqueue low-priority targetBook SECOND behind blockerBook in lowQueue.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, lErr := svc.ListPages(WithoutComicInfoCaching(netlimit.WithLowPriority(ctx)), targetBook); lErr != nil {
			t.Errorf("low target ListPages: %v", lErr)
		}
	}()
	time.Sleep(25 * time.Millisecond)

	// Foreground high-priority caller joins targetBook's in-flight shared index build -> MUST promote
	// targetBook ahead of blockerBook in WebDAV DualChannelLimiter!
	pages, err := svc.ListPages(WithoutComicInfoCaching(ctx), targetBook)
	if err != nil || len(pages) != 3 {
		t.Fatalf("foreground target ListPages: len=%d err=%v", len(pages), err)
	}
	wg.Wait()

	mu.Lock()
	order := append([]string(nil), arrived...)
	mu.Unlock()
	if len(order) < 2 || order[0] != "target" {
		t.Fatalf("expected foreground join to promote target.cbz ahead of blocker.cbz, got arrival order=%v", order)
	}
}

func TestSequentialReadPageWithOptionalCacheWritesCoalescesAndPromotesPrefetch(t *testing.T) {
	ctx := t.Context()
	const (
		totalPages = 6
		blockSize  = 16384
	)
	cbz, payloads := buildBlockAlignedCBZ(t, totalPages, blockSize)

	var (
		mu       sync.Mutex
		arrived  []string
		page2Req atomic.Int32
	)
	record := func(tag string) {
		mu.Lock()
		arrived = append(arrived, tag)
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), int64(len(cbz)))
		if !ok {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.URL.Path, "blocker.cbz") {
			record("blocker")
		} else if strings.Contains(r.URL.Path, "main.cbz") && start == blockSize {
			page2Req.Add(1)
			record("page2")
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(cbz)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(cbz[start : end+1])
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "seq_coalesce.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSetting(ctx, "range_block_size", strconv.Itoa(blockSize)); err != nil {
		t.Fatal(err)
	}
	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	wdMgr := webdav.NewManager()
	defer wdMgr.Close()
	svc := NewServiceWithWebDAV(store, nil, wdMgr, cm, logger)
	defer svc.Close()

	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID: "wd_seq", Name: "WDSeq", BaseURL: srv.URL, RatePerSecond: 100,
		},
	}, false); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_seq", Name: "SeqLib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: "wd_seq", RootCID: "webdav:wd_seq:/", RootPath: "/", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_seq','lib_seq','c_seq','S','SeqLib/S',2,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct{ id, file string }{
		{"b_main", "S/main.cbz"},
		{"b_blocker", "S/blocker.cbz"},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s_seq','lib_seq',?,'c_seq',?,?,'',1,?,?,'scan')`,
			b.id, b.file, filepath.Base(b.file), len(cbz), nowStr, nowStr); err != nil {
			t.Fatal(err)
		}
	}
	mainBook, _ := store.BookByID(ctx, "b_main")
	blockerBook, _ := store.BookByID(ctx, "b_blocker")

	// Pre-build both ZIP indexes and clear range cache so only page block fetches compete on burst=1.
	if _, err := svc.ListPages(WithoutComicInfoCaching(ctx), mainBook); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ListPages(WithoutComicInfoCaching(ctx), blockerBook); err != nil {
		t.Fatal(err)
	}
	if err := cm.Clear(ctx, cache.TypeRange); err != nil {
		t.Fatal(err)
	}

	// Switch WebDAV account to burst=1 (1.8 rps => 1 token every ~556ms).
	wdMgr.RemoveAccount("wd_seq")
	if _, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			ID: "wd_seq", Name: "WDSeq", BaseURL: srv.URL, RatePerSecond: 1.8,
		},
	}, false); err != nil {
		t.Fatal(err)
	}

	// Consume the single burst=1 token with page 1 using real HTTP-path WithOptionalCacheWrites.
	fgCtx := database.WithOptionalCacheWrites(WithoutComicInfoCaching(ctx), logger)
	if p1, err := svc.ReadPage(fgCtx, mainBook, 1); err != nil || !bytes.Equal(p1.Data, payloads[0]) {
		t.Fatalf("ReadPage(1): err=%v len=%d", err, len(p1.Data))
	}
	mu.Lock()
	arrived = nil
	mu.Unlock()
	page2Req.Store(0)

	// 1. Enqueue low-priority blocker FIRST into lowQueue.
	var blockerWG sync.WaitGroup
	blockerWG.Add(1)
	go func() {
		defer blockerWG.Done()
		lowCtx := database.WithOptionalCacheWrites(netlimit.WithLowPriority(WithoutComicInfoCaching(ctx)), logger)
		_, _ = svc.ReadPage(lowCtx, blockerBook, 1)
	}()
	time.Sleep(25 * time.Millisecond)

	// 2. Start pagePrefetcher for page 2 (queued SECOND behind blocker in lowQueue, with WithOptionalCacheWrites).
	svc.Prefetch(mainBook, 1, 1)
	time.Sleep(35 * time.Millisecond)

	// 3. Foreground sequential ReadPage(2) with WithOptionalCacheWrites MUST coalesce onto
	// pagePrefetcher's in-flight cache slot (exactly 1 remote Range fetch) AND promote it ahead of blocker!
	p2, err := svc.ReadPage(fgCtx, mainBook, 2)
	if err != nil || !bytes.Equal(p2.Data, payloads[1]) {
		t.Fatalf("foreground ReadPage(2): err=%v len=%d", err, len(p2.Data))
	}
	blockerWG.Wait()

	if gotReqs := page2Req.Load(); gotReqs != 1 {
		t.Fatalf("expected exactly 1 remote Range request for coalesced page 2, got %d", gotReqs)
	}
	mu.Lock()
	order := append([]string(nil), arrived...)
	mu.Unlock()
	if len(order) < 2 || order[0] != "page2" {
		t.Fatalf("expected coalesced foreground ReadPage(2) to promote ahead of blocker, got order=%v", order)
	}
}
