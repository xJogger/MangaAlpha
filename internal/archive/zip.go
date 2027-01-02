// Streaming ZIP/CBZ reader enforcing transport/context error isolation so network
// or cancellation failures never map to 422 ErrInvalidZIP / ErrArchivePasswordInvalid.
// INVARIANT(§5.3)
package archive

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/natsort"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type ZIPService struct {
	store         *database.Store
	client        *oneonefive.Client
	webdav        *webdav.Manager
	gdrive        *gdrive.Manager
	cache         *cache.Manager
	logger        *slog.Logger
	open          func(context.Context, database.Book) (ReaderAtCloser, int64, error)
	directoriesMu sync.Mutex
	directories   []zipDirectory
}

type zipDirectory struct {
	key    comicInfoKey
	reader *zip.Reader
	source *comicInfoZIPReader
}

func (z *ZIPService) rememberDirectory(directory zipDirectory) {
	z.directoriesMu.Lock()
	defer z.directoriesMu.Unlock()
	for i, existing := range z.directories {
		if existing.key == directory.key {
			z.directories = slices.Delete(z.directories, i, i+1)
			break
		}
	}
	const maxDirectories = 8
	if len(z.directories) == maxDirectories {
		z.directories = slices.Delete(z.directories, 0, 1)
	}
	z.directories = append(z.directories, directory)
}

func (z *ZIPService) findDirectory(key comicInfoKey) (zipDirectory, bool) {
	z.directoriesMu.Lock()
	defer z.directoriesMu.Unlock()
	for _, directory := range z.directories {
		if directory.key == key {
			return directory, true
		}
	}
	return zipDirectory{}, false
}

const zipMaxCDEntries uint64 = 100_000

func loadZIPTail(tracker *trackingReaderAt, size int64) ([]byte, int64, int, error) {
	const (
		zipInitialTailProbe int64 = 4 << 10
		zipMaxEOCDTailProbe int64 = 65535 + 22 + 20 // max 64 KiB ZIP comment + EOCD + ZIP64 locator
	)
	tailLen := min(zipInitialTailProbe, size)
	tailStart := size - tailLen
	tailBuf := make([]byte, tailLen)
	if err := readFullAt(tracker, tailBuf, tailStart); err != nil {
		return nil, 0, -1, wrapZIPReadErr(tracker, err)
	}
	eocdRel := findEOCD(tailBuf)
	if eocdRel >= 0 || tailLen >= min(zipMaxEOCDTailProbe, size) {
		return tailBuf, tailStart, eocdRel, nil
	}
	expandedLen := min(zipMaxEOCDTailProbe, size)
	missing := expandedLen - tailLen
	expandedStart := size - expandedLen
	combined := make([]byte, expandedLen)
	if err := readFullAt(tracker, combined[:missing], expandedStart); err != nil {
		return nil, 0, -1, wrapZIPReadErr(tracker, err)
	}
	copy(combined[missing:], tailBuf)
	return combined, expandedStart, findEOCD(combined), nil
}

func wrapZIPReadErr(tracker *trackingReaderAt, err error) error {
	if isTransportOrContextError(err) {
		return err
	}
	if tErr := tracker.transportErr(); tErr != nil {
		return tErr
	}
	return fmt.Errorf("%w: %v", ErrInvalidZIP, err)
}

func readZIP64EOCD(bufReader *tailBufferedReaderAt, tracker *trackingReaderAt, tailBuf []byte, eocdRel int, size int64) (records, cdSize, cdOffset uint64, eocdAbs int64, ok bool, err error) {
	if eocdRel < 20 || binary.LittleEndian.Uint32(tailBuf[eocdRel-20:eocdRel-16]) != 0x07064b50 {
		return 0, 0, 0, 0, false, nil
	}
	z64OffU := binary.LittleEndian.Uint64(tailBuf[eocdRel-12 : eocdRel-4])
	if z64OffU > uint64(size) || size-int64(z64OffU) < 56 {
		return 0, 0, 0, 0, false, nil
	}
	z64Off := int64(z64OffU)
	var z64 [56]byte
	if rErr := readFullAt(bufReader, z64[:], z64Off); rErr != nil {
		if isTransportOrContextError(rErr) {
			return 0, 0, 0, 0, false, rErr
		}
		if tErr := tracker.transportErr(); tErr != nil {
			return 0, 0, 0, 0, false, tErr
		}
		return 0, 0, 0, 0, false, nil
	}
	if binary.LittleEndian.Uint32(z64[0:4]) != 0x06064b50 {
		return 0, 0, 0, 0, false, nil
	}
	return binary.LittleEndian.Uint64(z64[32:40]),
		binary.LittleEndian.Uint64(z64[40:48]),
		binary.LittleEndian.Uint64(z64[48:56]),
		z64Off, true, nil
}

func loadZIPDirectory(key comicInfoKey, source io.ReaderAt, size int64) (zipDirectory, error) {
	if size < 22 {
		return zipDirectory{}, ErrInvalidZIP
	}
	tracker := &trackingReaderAt{base: source}
	tailBuf, tailStart, eocdRel, err := loadZIPTail(tracker, size)
	if err != nil {
		return zipDirectory{}, err
	}
	if eocdRel < 0 {
		return zipDirectory{}, fmt.Errorf("%w: missing ZIP end-of-central-directory", ErrInvalidZIP)
	}
	bufReader := &tailBufferedReaderAt{base: tracker, bufStart: tailStart, buf: tailBuf}
	eocdAbs := tailStart + int64(eocdRel)
	eocd := tailBuf[eocdRel:]
	cdRecords := uint64(binary.LittleEndian.Uint16(eocd[10:12]))
	cdSize := uint64(binary.LittleEndian.Uint32(eocd[12:16]))
	cdOffset := uint64(binary.LittleEndian.Uint32(eocd[16:20]))
	if z64Recs, z64Size, z64Off, z64Abs, ok, zErr := readZIP64EOCD(bufReader, tracker, tailBuf, eocdRel, size); zErr != nil {
		return zipDirectory{}, zErr
	} else if ok {
		cdRecords, cdSize, cdOffset, eocdAbs = z64Recs, z64Size, z64Off, z64Abs
	}

	if cdSize > uint64(epubMaxCDBytes) || int64(cdSize) > size {
		return zipDirectory{}, fmt.Errorf("%w: central directory too large", ErrInvalidZIP)
	}
	if cdRecords > zipMaxCDEntries {
		return zipDirectory{}, fmt.Errorf("%w: too many archive entries", ErrInvalidZIP)
	}
	if cdOffset > uint64(size) {
		return zipDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidZIP)
	}

	cdSizeI := int64(cdSize)
	actualCDStart := int64(cdOffset)
	var baseOffset int64
	if eocdAbs >= cdSizeI && eocdAbs-cdSizeI > actualCDStart {
		baseOffset = (eocdAbs - cdSizeI) - actualCDStart
		actualCDStart = eocdAbs - cdSizeI
	}
	if actualCDStart < 0 || actualCDStart > size-cdSizeI {
		return zipDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidZIP)
	}
	if actualCDStart < bufReader.bufStart {
		missing := bufReader.bufStart - actualCDStart
		if missing > epubMaxCDBytes {
			return zipDirectory{}, fmt.Errorf("%w: central directory span too large", ErrInvalidZIP)
		}
		combined := make([]byte, missing+int64(len(bufReader.buf)))
		if err := readFullAt(tracker, combined[:missing], actualCDStart); err != nil {
			return zipDirectory{}, wrapZIPReadErr(tracker, err)
		}
		copy(combined[missing:], bufReader.buf)
		bufReader.bufStart = actualCDStart
		bufReader.buf = combined
	}
	cdRel := actualCDStart - bufReader.bufStart
	if cdRel < 0 || cdSizeI > int64(len(bufReader.buf))-cdRel {
		return zipDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidZIP)
	}
	cdBytes := bufReader.buf[cdRel : cdRel+cdSizeI]

	wrapped := &comicInfoZIPReader{ReaderAt: bufReader}
	reader, err := zip.NewReader(wrapped, size)
	wrapped.ReaderAt = nil
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return zipDirectory{}, wrapZIPReadErr(tracker, err)
	}
	if len(cdBytes) > 0 && len(reader.File) > 0 {
		if offsets, _ := parseCDLocalOffsets(cdBytes, len(reader.File), cdRecords, baseOffset); len(offsets) == len(reader.File) {
			localOffsets := make(map[*zip.File]int64, len(reader.File))
			for i, f := range reader.File {
				if offsets[i] >= 0 {
					localOffsets[f] = offsets[i]
				}
			}
			wrapped.localOffsets = localOffsets
		}
	}
	return zipDirectory{key, reader, wrapped}, nil
}

func NewZIPService(
	store *database.Store,
	client *oneonefive.Client,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *ZIPService {
	return NewZIPServiceWithWebDAV(store, client, webdav.NewManager(), cacheManager, logger)
}

func NewZIPServiceWithWebDAV(
	store *database.Store,
	client *oneonefive.Client,
	webdavManager *webdav.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *ZIPService {
	z := &ZIPService{
		store: store, client: client, webdav: webdavManager, cache: cacheManager, logger: logger,
	}
	z.open = func(ctx context.Context, book database.Book) (ReaderAtCloser, int64, error) {
		blockSize := store.Int64Setting(ctx, "range_block_size", 1<<20)
		return openBookReaderAtWithSize(ctx, book, store, client, webdavManager, z.gdrive, cacheManager, logger, blockSize)
	}
	return z
}

func (z *ZIPService) ListPages(ctx context.Context, book database.Book) ([]PageEntry, error) {
	version := bookVersion(book)
	if raw, ok, err := z.store.ArchiveIndexRawForVersion(ctx, book.ID, version); err != nil {
		return nil, err
	} else if ok {
		var pages []PageEntry
		if json.Unmarshal([]byte(raw), &pages) == nil {
			if err := z.ensureEncryptedPagesUnlocked(ctx, book, pages, nil, 0); err != nil {
				return nil, err
			}
			return pages, nil
		}
	}

	started := time.Now()
	readerAt, actualSize, err := z.open(ctx, book)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelError,
				Component:     "archive",
				Stage:         "archive_index",
				Action:        "open",
				Code:          diagnostics.ClassifyError(err),
				DurationMs:    time.Since(started).Milliseconds(),
				CorrelationID: book.ID,
				Detail:        err.Error(),
				Meta:          map[string]any{"format": formatZIP},
			})
		}
		return nil, err
	}
	defer readerAt.Close()
	if actualSize > 0 && actualSize != book.Size {
		book.Size = actualSize
		version = bookVersion(book)
	}
	directory, err := loadZIPDirectory(comicInfoKey{book.ID, version}, readerAt, actualSize)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelError,
				Component:     "archive",
				Stage:         "archive_index",
				Action:        "parse_zip",
				Code:          diagnostics.ClassifyError(err),
				DurationMs:    time.Since(started).Milliseconds(),
				CorrelationID: book.ID,
				Detail:        err.Error(),
				Meta:          map[string]any{"format": formatZIP, "sizeBytes": actualSize},
			})
		}
		return nil, err
	}
	var pages []PageEntry
	var comicInfo *zip.File
	var comicInfoName string
	for i, file := range directory.reader.File {
		if file.FileInfo().IsDir() {
			continue
		}
		entryName := decodeArchiveEntryName(file.Name)
		if ignoredEntry(entryName) {
			continue
		}
		if comicInfo == nil && comicInfoEntry(entryName) {
			comicInfoName, comicInfo = entryName, file
		}
		mimeType := MimeType(entryName)
		if mimeType == "" {
			continue
		}
		encrypted, scheme, realMethod, checkByte, aeVer, cErr := inspectZIPEntryCrypto(file)
		if cErr != nil {
			return nil, cErr
		}

		pages = append(pages, PageEntry{
			Name:             entryName,
			Format:           formatZIP,
			CompressedSize:   file.CompressedSize64,
			UncompressedSize: file.UncompressedSize64,
			Method:           realMethod,
			MimeType:         mimeType,
			ArchiveIndex:     i + 1, // Zero is reserved for older indexes with a stored DataOffset.
			CRC32:            file.CRC32,
			Encrypted:        encrypted,
			EncScheme:        scheme,
			EncCheckByte:     checkByte,
			EncAEVersion:     aeVer,
		})
		if len(pages)%10 == 0 {
			reportLoadPagesFound(ctx, len(pages))
		}
	}
	if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok {
		hint.format = formatZIP
		if comicInfo != nil {
			hint.name, hint.zipEntry, hint.zipReader = comicInfoName, comicInfo, directory.source
		}
	}
	reportLoadPagesFound(ctx, len(pages))
	slices.SortFunc(pages, func(a, b PageEntry) int {
		if natsort.Less(a.Name, b.Name) {
			return -1
		}
		if natsort.Less(b.Name, a.Name) {
			return 1
		}
		return 0
	})
	for index := range pages {
		pages[index].Number = index + 1
	}

	z.rememberDirectory(directory)
	if err := z.ensureEncryptedPagesUnlocked(ctx, book, pages, readerAt, actualSize); err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(pages)
	if err != nil {
		return nil, err
	}
	err = z.store.RecordArchiveIndexBuild(
		ctx, book.ID, version, string(encoded), len(pages), time.Since(started),
	)
	writeErr := finishIndexWrite(ctx, err)
	if writeErr != nil {
		return pages, writeErr
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:         diagnostics.LevelDebug,
		Component:     "archive",
		Stage:         "archive_index",
		Action:        "parse_zip",
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: book.ID,
		Meta:          map[string]any{"format": formatZIP, "pages": len(pages)},
	})
	z.logger.Info("zip index parsed", "book", book.ID, "pages", len(pages))
	return pages, nil
}

func firstEncryptedPageEntry(pages []PageEntry) (PageEntry, bool) {
	for _, p := range pages {
		if p.Encrypted {
			return p, true
		}
	}
	return PageEntry{}, false
}

func (z *ZIPService) ensureEncryptedPagesUnlocked(ctx context.Context, book database.Book, pages []PageEntry, source ReaderAtCloser, size int64) error {
	sample, hasEnc := firstEncryptedPageEntry(pages)
	if !hasEnc {
		return nil
	}
	cands, hasExplicit, err := resolveArchivePasswordCandidates(ctx, z.store, book)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		if hasExplicit {
			return ErrArchivePasswordInvalid
		}
		return ErrArchivePasswordRequired
	}
	// Fast path: already has a direct password binding and not running explicit verification.
	if source == nil && !hasExplicit && cands[0].Source == "direct" {
		return nil
	}
	maxPageSize := z.maxPageSize(ctx)
	hadDirect := false
	for _, cand := range cands {
		hadDirect = hadDirect || cand.Source == "direct"
		var err error
		if source != nil {
			_, err = z.readZIPEntry(ctx, book, sample, maxPageSize, cand.Password, source, size)
		} else {
			_, err = z.readEntryWithPassword(ctx, book, sample, maxPageSize, cand.Password)
		}
		if err == nil {
			maybeAutoBindArchivePassword(ctx, z.store, book, cand)
			return nil
		}
		if !isArchivePasswordError(err) {
			return err
		}
	}
	return archivePasswordExhaustedError(hasExplicit, hadDirect)
}

func (z *ZIPService) maxPageSize(ctx context.Context) int64 {
	maxPageSize := z.store.Int64Setting(ctx, "max_page_size", 100<<20)
	if maxPageSize <= 0 {
		maxPageSize = 100 << 20
	}
	return maxPageSize
}

func (z *ZIPService) ReadPage(ctx context.Context, book database.Book, pageNumber int) (PageData, error) {
	pages, err := z.ListPages(ctx, book)
	if err != nil {
		return PageData{}, err
	}
	if pageNumber < 1 || pageNumber > len(pages) {
		return PageData{}, sql.ErrNoRows
	}
	return z.readIndexedPage(ctx, book, pages[pageNumber-1], pageNumber, len(pages))
}

func (z *ZIPService) readIndexedPage(ctx context.Context, book database.Book, entry PageEntry, pageNumber, total int) (PageData, error) {
	maxPageSize := z.maxPageSize(ctx)
	if entry.UncompressedSize > uint64(maxPageSize) ||
		entry.CompressedSize > uint64(maxPageSize) {
		return PageData{}, ErrPageTooLarge
	}
	_, hasExplicit := explicitArchivePasswordFromContext(ctx)
	var cands []database.ArchivePasswordCandidate
	if entry.Encrypted {
		var cErr error
		cands, hasExplicit, cErr = resolveArchivePasswordCandidates(ctx, z.store, book)
		if cErr != nil {
			return PageData{}, cErr
		}
		if len(cands) == 0 {
			if hasExplicit {
				return PageData{}, ErrArchivePasswordInvalid
			}
			return PageData{}, ErrArchivePasswordRequired
		}
	}
	loader := func(loadCtx context.Context) ([]byte, error) {
		if !entry.Encrypted {
			return z.readEntryWithPassword(loadCtx, book, entry, maxPageSize, "")
		}
		hasDirect := false
		for _, cand := range cands {
			if cand.Source == "direct" {
				hasDirect = true
			}
			data, err := z.readEntryWithPassword(loadCtx, book, entry, maxPageSize, cand.Password)
			if err == nil {
				maybeAutoBindArchivePassword(loadCtx, z.store, book, cand)
				return data, nil
			}
			if !isArchivePasswordError(err) {
				return nil, err
			}
		}
		return nil, archivePasswordExhaustedError(hasExplicit, hasDirect)
	}
	if hasExplicit || skipsPageCache(ctx) {
		data, err := loader(ctx)
		return PageData{Entry: entry, Data: data, TotalPages: total}, err
	}
	pageKey := fmt.Sprintf("%s:%s:%d", book.ID, bookVersion(book), pageNumber)
	if entry.Method == zip.Deflate || entry.Encrypted {
		data, _, err := z.cache.GetOrLoad(
			ctx, cache.TypePage, pageKey,
			z.store.Int64Setting(ctx, "page_cache_max_bytes", 5<<30),
			loader,
		)
		return PageData{Entry: entry, Data: data, TotalPages: total}, err
	}
	data, err := loader(ctx)
	return PageData{Entry: entry, Data: data, TotalPages: total}, err
}

func (z *ZIPService) readEntryWithPassword(
	ctx context.Context,
	book database.Book,
	entry PageEntry,
	maxPageSize int64,
	password string,
) ([]byte, error) {
	readerAt, size, err := z.open(ctx, book)
	if err != nil {
		return nil, err
	}
	defer readerAt.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if size > 0 && size != book.Size {
		book.Size = size
	}
	return z.readZIPEntry(ctx, book, entry, maxPageSize, password, readerAt, size)
}

func (z *ZIPService) readZIPEntry(ctx context.Context, book database.Book, entry PageEntry,
	maxPageSize int64, password string, readerAt ReaderAtCloser, size int64,
) ([]byte, error) {
	if entry.CompressedSize > uint64(maxPageSize) || entry.UncompressedSize > uint64(maxPageSize) ||
		entry.CompressedSize > math.MaxInt {
		return nil, ErrPageTooLarge
	}
	var err error
	offset := entry.DataOffset
	if offset == 0 {
		key := comicInfoKey{book.ID, bookVersion(book)}
		directory, ok := z.findDirectory(key)
		if !ok {
			directory, err = loadZIPDirectory(key, readerAt, size)
			if err != nil {
				return nil, err
			}
			z.rememberDirectory(directory)
		}
		if entry.ArchiveIndex < 1 || entry.ArchiveIndex > len(directory.reader.File) {
			return nil, ErrInvalidZIP
		}
		file := directory.reader.File[entry.ArchiveIndex-1]
		if !sameArchiveEntryName(file.Name, entry.Name) ||
			file.CompressedSize64 != entry.CompressedSize ||
			file.UncompressedSize64 != entry.UncompressedSize || file.CRC32 != entry.CRC32 {
			return nil, ErrInvalidZIP
		}
		offset, err = directory.source.dataOffset(file, readerAt)
		if err != nil {
			if isTransportOrContextError(err) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: data offset for %s: %w", ErrInvalidZIP, entry.Name, err)
		}
	}
	if offset < 0 || offset > size || entry.CompressedSize > uint64(size-offset) {
		return nil, fmt.Errorf("%w: entry data is outside archive bounds", ErrInvalidZIP)
	}
	compressed := make([]byte, int(entry.CompressedSize))
	reportLoadBytes(ctx, 0, int64(entry.CompressedSize))
	if err := readFullAt(readerAt, compressed, offset); err != nil {
		return nil, err
	}
	reportLoadStage(ctx, "decompressing", "正在解压页面图像…")
	return decodeZIPEntryBytes(compressed, entry, maxPageSize, password)
}

func decodeZIPEntryBytes(
	compressed []byte,
	entry PageEntry,
	maxPageSize int64,
	password string,
) ([]byte, error) {
	payload, err := decryptZIPEntryPayload(compressed, entry, password)
	if err != nil {
		return nil, err
	}
	var data []byte
	switch entry.Method {
	case zip.Store:
		data = payload
	case zip.Deflate:
		reader := flate.NewReader(bytes.NewReader(payload))
		defer reader.Close()
		var err error
		data, err = io.ReadAll(io.LimitReader(reader, min(maxPageSize, math.MaxInt64-1)+1))
		if err != nil {
			if entry.Encrypted {
				return nil, ErrArchivePasswordInvalid
			}
			return nil, err
		}
		if int64(len(data)) > maxPageSize {
			return nil, ErrPageTooLarge
		}
	default:
		return nil, ErrUnsupportedZIP
	}
	if uint64(len(data)) != entry.UncompressedSize {
		if entry.Encrypted {
			return nil, ErrArchivePasswordInvalid
		}
		return nil, fmt.Errorf("%w: page checksum or size mismatch", ErrInvalidZIP)
	}
	// WinZip AE-2 (and AE-1 for small/omitted entries) sets CRC-32 to 0 and relies
	// on HMAC-SHA1-80 authentication already verified above.
	verifyCRC := !(entry.Encrypted && entry.EncAEVersion >= 1 && entry.CRC32 == 0)
	if verifyCRC && crc32.ChecksumIEEE(data) != entry.CRC32 {
		if entry.Encrypted {
			return nil, ErrArchivePasswordInvalid
		}
		return nil, fmt.Errorf("%w: page checksum or size mismatch", ErrInvalidZIP)
	}
	return data, nil
}

func MimeType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".jxl":
		return "image/jxl"
	case ".heif":
		return "image/heif"
	case ".heic":
		return "image/heic"
	default:
		return ""
	}
}

func ignoredEntry(name string) bool {
	clean := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	var last string
	for _, part := range strings.Split(clean, "/") {
		part = strings.TrimSpace(part)
		if part == "" || part == "." {
			continue
		}
		if strings.EqualFold(part, "__MACOSX") {
			return true
		}
		last = part
	}
	if last == "" {
		return true
	}
	lowerBase := strings.ToLower(last)
	return strings.HasPrefix(last, "._") ||
		lowerBase == ".ds_store" ||
		lowerBase == "thumbs.db"
}

func bookVersion(book database.Book) string {
	modified := ""
	if book.FileModifiedAt != nil {
		modified = book.FileModifiedAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf(
		"%s:%s:%d:%s:%s",
		book.FileID, archiveFormat(book.Name), book.Size, book.SHA1, modified,
	)
}

func BookVersion(book database.Book) string {
	return bookVersion(book)
}
