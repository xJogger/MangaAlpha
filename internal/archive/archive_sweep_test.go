package archive

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

// [S03-F02] Non-crypt WebDAV book with Size==0 MUST preserve transport error when StatFileSize fails (never 422 ErrInvalidZIP).
func TestNonCryptZeroSizeRemoteStatFailurePreservesTransportError(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "stat-err.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name: "DavTest", BaseURL: srv.URL, Username: "u", RatePerSecond: 30,
		},
		Password: "p",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_dav", Name: "DavLib", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:" + acct.ID + ":/", RootPath: "/", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s1','lib_dav','s1','S1','S1',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b1','s1','lib_dav','S1/01.cbz','s1','01.cbz',0,'',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, "b1")
	if err != nil {
		t.Fatal(err)
	}

	cm, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()
	davMgr := webdav.NewManager()
	svc := NewServiceWithWebDAV(store, nil, davMgr, cm, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer svc.Close()

	_, err = svc.ListPages(ctx, book)
	if err == nil {
		t.Fatal("expected error when WebDAV StatFileSize returns 503 for Size=0 book")
	}
	if errors.Is(err, ErrInvalidZIP) {
		t.Fatalf("StatFileSize 503 was misclassified as ErrInvalidZIP: %v", err)
	}
}

// [S03-F03] pdfPredictor MUST reject int64 stride overflow before converting to int (zero panic on 32-bit or 64-bit).
func TestPDFPredictorRejectsStrideOverflowWithoutPanic(t *testing.T) {
	t.Parallel()
	// columns=64<<20, colors=32, bits=16 -> (columns*colors*bits + 7)/8 == 4 GiB (overflows 32-bit int).
	params := pdfDict{
		"Predictor":        int64(12),
		"Columns":          int64(pdfMaxStream),
		"Colors":           int64(32),
		"BitsPerComponent": int64(16),
	}
	if _, err := pdfPredictor(make([]byte, 4096), params); !errors.Is(err, errPDFSyntax) {
		t.Fatalf("pdfPredictor overflow err = %v, want errPDFSyntax", err)
	}
	// Also verify stride exceeding pdfMaxStream is rejected cleanly.
	params2 := pdfDict{
		"Predictor":        int64(2),
		"Columns":          int64(pdfMaxStream),
		"Colors":           int64(4),
		"BitsPerComponent": int64(8),
	}
	if _, err := pdfPredictor(make([]byte, 16), params2); !errors.Is(err, errPDFSyntax) {
		t.Fatalf("pdfPredictor oversized stride err = %v, want errPDFSyntax", err)
	}
}

// [S03-F04] loadZIPDirectory MUST reject oversized Central Directory (> 16 MiB) instead of falling back to unbuffered zip.NewReader.
func TestLoadZIPDirectoryRejectsOversizedCentralDirectory(t *testing.T) {
	t.Parallel()
	const fakeSize int64 = 64 << 20
	// Build a minimal valid EOCD at the very end claiming cdSize = 32 MiB (> epubMaxCDBytes 16 MiB).
	var eocd [22]byte
	binary.LittleEndian.PutUint32(eocd[0:4], 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[8:10], 10)
	binary.LittleEndian.PutUint16(eocd[10:12], 10)
	binary.LittleEndian.PutUint32(eocd[12:16], 32<<20) // cdSize = 32 MiB
	binary.LittleEndian.PutUint32(eocd[16:20], 0)      // cdOffset = 0

	var readCalls atomic.Int32
	src := readerAtFunc(func(p []byte, off int64) (int, error) {
		readCalls.Add(1)
		for i := range p {
			p[i] = 0
		}
		eocdStart := fakeSize - int64(len(eocd))
		if off+int64(len(p)) > eocdStart && off < fakeSize {
			srcStart := max(int64(0), off-eocdStart)
			dstStart := max(int64(0), eocdStart-off)
			copy(p[dstStart:], eocd[srcStart:])
		}
		return len(p), nil
	})

	_, err := loadZIPDirectory(comicInfoKey{"b", "v"}, src, fakeSize)
	if !errors.Is(err, ErrInvalidZIP) {
		t.Fatalf("loadZIPDirectory(32 MiB CD) err = %v, want ErrInvalidZIP", err)
	}
	if readCalls.Load() > 2 {
		t.Fatalf("loadZIPDirectory performed %d reads (expected <= 2 tail probes, no unbuffered fallback)", readCalls.Load())
	}
}

type readerAtFunc func(p []byte, off int64) (int, error)

func (f readerAtFunc) ReadAt(p []byte, off int64) (int, error) { return f(p, off) }

// buildMixedEncryptedZIP builds a ZIP where 01.png is ZipCrypto-encrypted while ComicInfo.xml is plaintext.
func buildMixedEncryptedZIP(t *testing.T, pageData, comicXML []byte, password string) []byte {
	t.Helper()
	var buf bytes.Buffer
	type cdRec struct {
		name             string
		flags, method    uint16
		crc              uint32
		compSize, uncomp uint32
		localOff         uint32
	}
	writeEntry := func(name string, plain []byte, encrypt bool) cdRec {
		localOff := uint32(buf.Len())
		origCRC := crc32.ChecksumIEEE(plain)
		flags := uint16(0)
		payload := plain
		if encrypt {
			flags = 1
			payload = encryptZipCryptoForTest(plain, password, byte(origCRC>>24))
		}
		var lh [30]byte
		binary.LittleEndian.PutUint32(lh[0:4], 0x04034b50)
		binary.LittleEndian.PutUint16(lh[4:6], 20)
		binary.LittleEndian.PutUint16(lh[6:8], flags)
		binary.LittleEndian.PutUint16(lh[8:10], zip.Store)
		binary.LittleEndian.PutUint32(lh[14:18], origCRC)
		binary.LittleEndian.PutUint32(lh[18:22], uint32(len(payload)))
		binary.LittleEndian.PutUint32(lh[22:26], uint32(len(plain)))
		binary.LittleEndian.PutUint16(lh[26:28], uint16(len(name)))
		buf.Write(lh[:])
		buf.WriteString(name)
		buf.Write(payload)
		return cdRec{
			name: name, flags: flags, method: zip.Store,
			crc: origCRC, compSize: uint32(len(payload)), uncomp: uint32(len(plain)), localOff: localOff,
		}
	}
	recs := []cdRec{
		writeEntry("01.png", pageData, true),
		writeEntry("ComicInfo.xml", comicXML, false),
	}
	cdStart := uint32(buf.Len())
	for _, r := range recs {
		var ch [46]byte
		binary.LittleEndian.PutUint32(ch[0:4], 0x02014b50)
		binary.LittleEndian.PutUint16(ch[4:6], 20)
		binary.LittleEndian.PutUint16(ch[6:8], 20)
		binary.LittleEndian.PutUint16(ch[8:10], r.flags)
		binary.LittleEndian.PutUint16(ch[10:12], r.method)
		binary.LittleEndian.PutUint32(ch[16:20], r.crc)
		binary.LittleEndian.PutUint32(ch[20:24], r.compSize)
		binary.LittleEndian.PutUint32(ch[24:28], r.uncomp)
		binary.LittleEndian.PutUint16(ch[28:30], uint16(len(r.name)))
		binary.LittleEndian.PutUint32(ch[42:46], r.localOff)
		buf.Write(ch[:])
		buf.WriteString(r.name)
	}
	cdSize := uint32(buf.Len()) - cdStart
	var eocd [22]byte
	binary.LittleEndian.PutUint32(eocd[0:4], 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[8:10], uint16(len(recs)))
	binary.LittleEndian.PutUint16(eocd[10:12], uint16(len(recs)))
	binary.LittleEndian.PutUint32(eocd[12:16], cdSize)
	binary.LittleEndian.PutUint32(eocd[16:20], cdStart)
	buf.Write(eocd[:])
	return buf.Bytes()
}

// [S03-F05] Plaintext ComicInfo.xml inside a mixed-encrypted ZIP must extract without password; malformed/oversized ComicInfo gets negative cooldown.
func TestZIPReadComicInfoMixedEncryptedAndNegativeCooldown(t *testing.T) {
	ctx := t.Context()
	store, service, book, file := comicInfoFixture(t, "")
	mixed := buildMixedEncryptedZIP(t, []byte("secret-image"), []byte("<ComicInfo><Title>Plaintext Meta</Title></ComicInfo>"), "never-stored-pw")
	book = replaceComicInfoArchive(t, store, book, file, book.Name, mixed)

	status, err := service.ExtractBookComicInfo(ctx, book)
	if err != nil || status != ComicInfoParsed {
		t.Fatalf("mixed ZIP plaintext ComicInfo extract = (%q, %v), want (parsed, nil)", status, err)
	}
	meta, found, err := store.BookMetadataByID(ctx, book.ID)
	if err != nil || !found || meta.Title != "Plaintext Meta" {
		t.Fatalf("mixed ZIP parsed metadata = (%+v, found=%v, err=%v)", meta, found, err)
	}

	// Oversized ComicInfo.xml triggers negative cache cooldown on background queue.
	store2, service2, book2, _ := comicInfoFixture(t, "<ComicInfo>"+strings.Repeat("Z", maxComicInfoSize)+"</ComicInfo>")
	var parseCalls atomic.Int32
	service2.SetComicInfoParser(func(r io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
		parseCalls.Add(1)
		return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, errors.New("malformed xml")
	})
	key := comicInfoKey{book2.ID, BookVersion(book2)}
	service2.comicInfo.recordFailureCooldown(key)
	service2.queueComicInfo(ctx, book2, book2, comicInfoHint{}, nil)
	service2.comicInfo.mu.Lock()
	_, queued := service2.comicInfo.pending[key]
	service2.comicInfo.mu.Unlock()
	if queued {
		t.Fatal("queueComicInfo enqueued a book that was under negative failure cooldown")
	}
	_ = store2
}

// [S03-F06] epubEntryExceedsBudget MUST cap accumulated CompressedSize64 even when UncompressedSize64==0.
func TestEPUBCoalescedBudgetRejectsCompressedSizeBomb(t *testing.T) {
	t.Parallel()
	const maxPerEntry int64 = 1 << 20
	const maxTotal int64 = 4 << 20
	maxTotalComp := uint64(maxTotal)*2 + 4096

	// Entry claims UncompressedSize64=0, CompressedSize64=1.5 MiB (valid individually).
	entry := &zip.File{
		FileHeader: zip.FileHeader{
			Name:               "chunk.xhtml",
			Method:             zip.Deflate,
			UncompressedSize64: 0,
			CompressedSize64:   1536 << 10,
		},
	}
	var totalUncomp, totalComp uint64
	accepted := 0
	for range 20 {
		if epubEntryExceedsBudget(entry, maxPerEntry, totalUncomp, totalComp, uint64(maxTotal), maxTotalComp) {
			break
		}
		totalUncomp += entry.UncompressedSize64
		totalComp += entry.CompressedSize64
		accepted++
	}
	if accepted >= 20 || totalComp > maxTotalComp {
		t.Fatalf("compressed size bomb bypassed cap: accepted=%d totalComp=%d maxTotalComp=%d", accepted, totalComp, maxTotalComp)
	}
}

// [S03-F07] Direct password binding exhaustion returns ErrArchivePasswordBindingInvalid, and crypt MAC errors are never misclassified as RAR password errors.
func TestPasswordExhaustionConsistencyAndCryptMACIsolation(t *testing.T) {
	t.Parallel()
	if err := archivePasswordExhaustedError(false, true); !errors.Is(err, ErrArchivePasswordBindingInvalid) {
		t.Fatalf("archivePasswordExhaustedError(false, true) = %v, want ErrArchivePasswordBindingInvalid", err)
	}
	if err := archivePasswordExhaustedError(true, true); errors.Is(err, ErrArchivePasswordBindingInvalid) || !errors.Is(err, ErrArchivePasswordInvalid) {
		t.Fatalf("archivePasswordExhaustedError(true, true) = %v, want ErrArchivePasswordInvalid (not binding)", err)
	}
	if err := archivePasswordExhaustedError(false, false); !errors.Is(err, ErrArchivePasswordRequired) {
		t.Fatalf("archivePasswordExhaustedError(false, false) = %v, want ErrArchivePasswordRequired", err)
	}

	// Upstream rclone crypt MAC auth failure MUST NOT be misclassified as ErrArchivePasswordInvalid!
	macErr := errors.New("failed to authenticate decrypted block - bad password?")
	mapped := mapRARErrorWithPassword(macErr, true)
	if isArchivePasswordError(mapped) {
		t.Fatalf("rclone crypt MAC error was misclassified as archive password error: %v", mapped)
	}
	wrappedCrypt := cryptDecryptionError{err: errors.New("bad password in crypt layer")}
	if got := mapRARErrorWithPassword(wrappedCrypt, true); isArchivePasswordError(got) || !isCryptDecryptionError(got) {
		t.Fatalf("cryptDecryptionError misclassified by mapRARErrorWithPassword: %v", got)
	}
}

// [A-P2-1] cryptDecryptionError is unified into isTransportOrContextError so PDF, ZIP, and EPUB
// parsers preserve decryption/MAC failures without wrapping them as ErrInvalidPDF/ZIP/EPUB.
func TestCryptDecryptionErrorNeverMisclassifiedAcrossPDFZIPEPUB(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cryptErr := cryptDecryptionError{err: errors.New("failed to authenticate decrypted block")}
	if !isTransportOrContextError(cryptErr) {
		t.Fatal("expected isTransportOrContextError(cryptDecryptionError) == true")
	}

	failSource := readerAtFunc(func([]byte, int64) (int, error) {
		return 0, cryptErr
	})

	// 1. PDF openPDF (xref read) MUST preserve cryptDecryptionError (never ErrInvalidPDF).
	pdfR := &pdfReader{ctx: ctx, source: failSource, size: 4096, remaining: pdfParseBudget}
	if _, err := openPDF(pdfR); !isCryptDecryptionError(err) || errors.Is(err, ErrInvalidPDF) {
		t.Fatalf("openPDF on cryptDecryptionError = %v, want cryptDecryptionError (not ErrInvalidPDF)", err)
	}

	// 2. ZIP loadZIPDirectory AND dataOffset readPage path MUST preserve cryptDecryptionError (never ErrInvalidZIP).
	if _, err := loadZIPDirectory(comicInfoKey{"b", "v"}, failSource, 4096); !isCryptDecryptionError(err) || errors.Is(err, ErrInvalidZIP) {
		t.Fatalf("loadZIPDirectory on cryptDecryptionError = %v, want cryptDecryptionError (not ErrInvalidZIP)", err)
	}
	var validZIP bytes.Buffer
	zw := zip.NewWriter(&validZIP)
	pw, _ := zw.Create("01.jpg")
	_, _ = pw.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("A", 32) + "\xff\xd9"))
	_ = zw.Close()
	validZIPBytes := validZIP.Bytes()
	bookZ := database.Book{ID: "bz", FileID: "bz.cbz", Name: "bz.cbz", Size: int64(len(validZIPBytes))}
	keyZ := comicInfoKey{bookZ.ID, bookVersion(bookZ)}
	dir, err := loadZIPDirectory(keyZ, bytes.NewReader(validZIPBytes), int64(len(validZIPBytes)))
	if err != nil {
		t.Fatalf("loadZIPDirectory(valid): %v", err)
	}
	dir.source.localOffsets = nil // force dataOffset to read local header via readerAt
	zs := NewZIPService(nil, nil, nil, nil)
	zs.rememberDirectory(dir)
	entry := PageEntry{
		Number: 1, Name: "01.jpg", ArchiveIndex: 1,
		Method:           dir.reader.File[0].Method,
		CompressedSize:   dir.reader.File[0].CompressedSize64,
		UncompressedSize: dir.reader.File[0].UncompressedSize64,
		CRC32:            dir.reader.File[0].CRC32,
	}
	if _, err := zs.readZIPEntry(ctx, bookZ, entry, 1<<20, "", noopCloseReaderAt{failSource}, int64(len(validZIPBytes))); !isCryptDecryptionError(err) || errors.Is(err, ErrInvalidZIP) {
		t.Fatalf("ZIP dataOffset on cryptDecryptionError = %v, want cryptDecryptionError (not ErrInvalidZIP)", err)
	}

	// 3. EPUB loadEPUBDirectory AND dataOffset fallback in readEntriesCoalescedOptional MUST preserve cryptDecryptionError.
	if _, err := loadEPUBDirectory(comicInfoKey{"be", "ve"}, failSource, 4096); !isCryptDecryptionError(err) || errors.Is(err, ErrInvalidEPUB) {
		t.Fatalf("loadEPUBDirectory on cryptDecryptionError = %v, want cryptDecryptionError (not ErrInvalidEPUB)", err)
	}
	epubDir, err := loadEPUBDirectory(comicInfoKey{"be2", "ve2"}, bytes.NewReader(validZIPBytes), int64(len(validZIPBytes)))
	if err != nil {
		t.Fatalf("loadEPUBDirectory(valid): %v", err)
	}
	epubDir.localHeaderOffsets = nil // force !canCoalesce -> dir.source.dataOffset
	epubDir.source.localOffsets = nil
	if _, _, err := readEntriesCoalescedOptional(epubDir, failSource, int64(len(validZIPBytes)), []int{0}, nil, 1<<20, 4<<20); !isCryptDecryptionError(err) || errors.Is(err, ErrInvalidEPUB) {
		t.Fatalf("EPUB dataOffset on cryptDecryptionError = %v, want cryptDecryptionError (not ErrInvalidEPUB)", err)
	}

	// 4. Non-transport dataOffset error in EPUB MUST wrap original error via %w (preserving errors.Is chain).
	nonTransportErr := errors.New("synthetic local header error")
	nonTransportSrc := readerAtFunc(func([]byte, int64) (int, error) {
		return 0, nonTransportErr
	})
	if _, _, err := readEntriesCoalescedOptional(epubDir, nonTransportSrc, int64(len(validZIPBytes)), []int{0}, nil, 1<<20, 4<<20); !errors.Is(err, ErrInvalidEPUB) || !errors.Is(err, nonTransportErr) {
		t.Fatalf("EPUB non-transport dataOffset err = %v, want both ErrInvalidEPUB and inner error via %%w", err)
	}
}

// [S03-F08] Union shortcut sync propagates physical.BgmIsNSFW and series-level Publisher/Language/Summary/ReadingDirection backfill.
func TestUnionShortcutComicInfoSyncPropagatesNSFWAndSeriesBackfill(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "union-sync-nsfw.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	libDir := filepath.Join(tmp, "phys")
	if err := os.MkdirAll(filepath.Join(libDir, "SeriesX"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_phys", Name: "Phys", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libDir, RootPath: libDir, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	p, _ := zw.Create("01.png")
	_, _ = p.Write([]byte("page"))
	ci, _ := zw.Create("ComicInfo.xml")
	_, _ = ci.Write([]byte(`<ComicInfo><Title>Vol 1</Title><Publisher>PubX</Publisher><LanguageISO>ja</LanguageISO><Summary>Series Summary X</Summary><Manga>YesAndRightToLeft</Manga></ComicInfo>`))
	_ = zw.Close()
	rel := filepath.Join("SeriesX", "01.cbz")
	if err := os.WriteFile(filepath.Join(libDir, rel), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_p','lib_phys','SeriesX','SeriesX','Phys/SeriesX',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_p','s_p','lib_phys',?,'SeriesX','01.cbz',?,'',1,?,?,'sc')`, rel, buf.Len(), now, now); err != nil {
		t.Fatal(err)
	}

	cm, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()
	svc := NewService(store, nil, cm, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.SetComicInfoParser(func(r io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
		m, err := extmeta.ParseComicInfoXML(r)
		if err != nil {
			return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, err
		}
		return database.BookScrapedMetadata{Title: m.Title, Summary: m.Summary},
			database.SeriesComicInfoBackfill{
				Publisher: m.Publisher, Language: m.LanguageISO, Summary: m.Summary, ReadingDirection: m.ReadingDirection,
			}, nil
	})
	defer svc.Close()

	physBook, err := store.BookByID(ctx, "b_p")
	if err != nil {
		t.Fatal(err)
	}
	if st, err := svc.ExtractBookComicInfo(ctx, physBook); err != nil || st != ComicInfoParsed {
		t.Fatalf("physical extract = (%q, %v)", st, err)
	}
	// Mark physical volume as BgmIsNSFW=true (raising physical series is_nsfw=1).
	if err := store.UpsertBookScrapedMetadata(ctx, "b_p", database.BookScrapedMetadata{
		BgmSubjectID: 881122, BgmIsNSFW: true,
	}); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionX", true, []string{"lib_phys"})
	if err != nil {
		t.Fatal(err)
	}
	adultCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
	})
	uSeriesList, _, err := store.SeriesPage(adultCtx, database.SeriesQuery{LibraryIDs: []string{unionLib.ID}, Size: 10})
	if err != nil || len(uSeriesList) != 1 {
		t.Fatalf("union series = %+v err=%v", uSeriesList, err)
	}
	uSeries := uSeriesList[0]
	uBooks, _, err := store.BooksPage(adultCtx, database.BookQuery{SeriesID: uSeries.ID, Unpaged: true})
	if err != nil || len(uBooks) != 1 {
		t.Fatalf("union books = %+v err=%v", uBooks, err)
	}

	// Reset union series & book metadata to blank unscraped state and remove physical archive from disk
	// to prove shortcut sync handles both BgmIsNSFW and series-level backfill without reopening the file.
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM book_metadata WHERE book_id=?`, uBooks[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM series_metadata WHERE series_id=?`, uSeries.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(libDir, rel)); err != nil {
		t.Fatal(err)
	}

	st, changed, err := svc.ExtractBookComicInfoWithOptions(adultCtx, uBooks[0], false)
	if err != nil || st != ComicInfoParsed || !changed {
		t.Fatalf("union shortcut sync = (%q, changed=%v, err=%v)", st, changed, err)
	}
	uBookMeta, found, err := store.BookMetadataByID(adultCtx, uBooks[0].ID)
	if err != nil || !found || !uBookMeta.BgmIsNSFW {
		t.Fatalf("union book did not inherit BgmIsNSFW: found=%v meta=%+v err=%v", found, uBookMeta, err)
	}
	uSeriesMeta, err := store.SeriesMetadataByID(adultCtx, uSeries)
	if err != nil || !uSeriesMeta.IsNSFW || uSeriesMeta.Publisher != "PubX" || uSeriesMeta.Language != "ja" || uSeriesMeta.Summary != "Series Summary X" {
		t.Fatalf("union series did not inherit NSFW/backfill: meta=%+v err=%v", uSeriesMeta, err)
	}
}

// Mutation Blind Spot #6: Rclone Crypt exact 32-byte header stub (rawSize == 32, NeedSizeCalibration == false) MUST trigger size calibration.
func TestEncryptedArchiveExact32ByteRawSizeTriggersCalibration(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "crypt-32b.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	obPw, err := cryptwrap.NormalizeObscuredPassword("test-crypt-pass", false)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := cryptwrap.NewDecorator(cryptwrap.Config{
		Enabled:                 true,
		Password:                obPw,
		FilenameEncryption:      "standard",
		DirectoryNameEncryption: true,
		FilenameEncoding:        "base32",
		EncryptedSuffix:         ".bin",
	})
	if err != nil {
		t.Fatal(err)
	}

	var plainZIP bytes.Buffer
	zw := zip.NewWriter(&plainZIP)
	w, _ := zw.Create("01.jpg")
	_, _ = w.Write([]byte("\xff\xd8\xff\xe0" + strings.Repeat("A", 64) + "\xff\xd9"))
	_ = zw.Close()

	encReader, err := dec.Cipher().EncryptData(bytes.NewReader(plainZIP.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	cipherBytes, err := io.ReadAll(encReader)
	if err != nil {
		t.Fatal(err)
	}

	libDir := filepath.Join(tmp, "cryptlib")
	encDir := dec.Cipher().EncryptDirName("Series32")
	encFile := dec.Cipher().EncryptFileName("01.cbz")
	if err := os.MkdirAll(filepath.Join(libDir, encDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, encDir, encFile), cipherBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibraryWithCryptSecret(ctx, database.Library{
		ID: "lib_c32", Name: "Crypt32", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libDir, RootPath: libDir, Enabled: true,
	}, &database.LibraryCryptSecret{
		Enabled: true, Password: obPw, FilenameEncryption: "standard",
		DirectoryNameEncryption: true, FilenameEncoding: "base32", EncryptedSuffix: ".bin",
	}); err != nil {
		t.Fatal(err)
	}

	// Store raw_size = EXACTLY 32 (cryptwrap.RcloneCryptHeaderBytes) and need_size_calibration = 0.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	relEnc := encDir + "/" + encFile
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_c32','lib_c32','s_c32','Series32','Series32',1,?,?,'sc')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,raw_size,need_size_calibration,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_c32','s_c32','lib_c32',?,'s_c32','01.cbz',0,32,0,'',1,?,?,'sc')`, relEnc, now, now); err != nil {
		t.Fatal(err)
	}

	book, err := store.BookByID(ctx, "b_c32")
	if err != nil {
		t.Fatal(err)
	}
	cm, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()
	svc := NewService(store, nil, cm, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer svc.Close()

	pages, err := svc.ListPages(ctx, book)
	if err != nil || len(pages) != 1 {
		t.Fatalf("ListPages on exact 32-byte raw_size crypt stub failed: pages=%d err=%v", len(pages), err)
	}
	calibrated, err := store.BookByID(ctx, "b_c32")
	if err != nil || calibrated.Size != int64(plainZIP.Len()) || calibrated.RawSize != int64(len(cipherBytes)) {
		t.Fatalf("calibrated book = (size=%d, raw=%d, err=%v), want (%d, %d)",
			calibrated.Size, calibrated.RawSize, err, plainZIP.Len(), len(cipherBytes))
	}
}
