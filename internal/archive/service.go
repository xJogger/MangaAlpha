package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/providercap"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const (
	formatZIP  = "zip"
	formatRAR  = "rar"
	formatPDF  = "pdf"
	formatEPUB = "epub"
)

type PageEntry struct {
	PDF              *pdfPageIndex `json:"pdf,omitempty"`
	Number           int           `json:"number"`
	Name             string        `json:"name"`
	Format           string        `json:"format,omitempty"`
	ArchiveIndex     int           `json:"archiveIndex,omitempty"`
	CompressedSize   uint64        `json:"compressedSize"`
	UncompressedSize uint64        `json:"uncompressedSize"`
	Method           uint16        `json:"method,omitempty"`
	MimeType         string        `json:"mimeType"`
	DataOffset       int64         `json:"dataOffset,omitempty"`
	CRC32            uint32        `json:"crc32,omitempty"`
	Width            int           `json:"width,omitempty"`
	Height           int           `json:"height,omitempty"`
	Encrypted        bool          `json:"encrypted,omitempty"`
	EncScheme        string        `json:"encScheme,omitempty"`
	EncCheckByte     byte          `json:"encCheckByte,omitempty"`
	EncAEVersion     uint16        `json:"encAEVersion,omitempty"`
}

type PageData struct {
	Entry      PageEntry
	Data       []byte
	TotalPages int
}

type Service struct {
	store          *database.Store
	logger         *slog.Logger
	gdrive         *gdrive.Manager
	zip            *ZIPService
	rar            *RARService
	pdf            *pdfService
	epub           *epubService
	pagePrefetch   *pagePrefetcher
	volumePrefetch *VolumeIndexPrefetcher
	loadTracker    *LoadTracker
	comicInfo      *comicInfoCache
	lifecycle      *serviceLifecycle
	indexFlights   sharedFlightGroup
	virtualMediaMu sync.RWMutex
	virtualMedia   VirtualMediaProvider
}

func NewService(
	store *database.Store,
	client *oneonefive.Client,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *Service {
	return NewServiceWithWebDAV(store, client, webdav.NewManager(), cacheManager, logger)
}

func NewServiceWithWebDAV(
	store *database.Store,
	client *oneonefive.Client,
	webdavManager *webdav.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *Service {
	if webdavManager == nil {
		webdavManager = webdav.NewManager()
	}
	service := &Service{
		store:       store,
		logger:      logger,
		zip:         NewZIPServiceWithWebDAV(store, client, webdavManager, cacheManager, logger),
		rar:         NewRARServiceWithWebDAV(store, client, webdavManager, cacheManager, logger),
		loadTracker: newLoadTracker(),
		lifecycle:   newServiceLifecycle(),
	}
	service.pdf = &pdfService{
		store: store, cache: cacheManager, renderer: newPDFRenderer(), lifecycle: service.lifecycle,
		open: func(ctx context.Context, book database.Book) (ReaderAtCloser, int64, error) {
			return openPDFBook(ctx, book, store, client, webdavManager, service.gdrive, cacheManager, logger)
		},
	}
	service.epub = &epubService{
		store: store, cache: cacheManager, logger: logger, lifecycle: service.lifecycle,
		open: func(ctx context.Context, book database.Book) (ReaderAtCloser, int64, error) {
			blockSize := store.Int64Setting(ctx, "range_block_size", 1<<20)
			return openBookReaderAtWithSize(ctx, book, store, client, webdavManager, service.gdrive, cacheManager, logger, blockSize)
		},
	}
	service.pagePrefetch = newPagePrefetcher(func(ctx context.Context, book database.Book, page int) (PageData, error) {
		return service.readPage(WithoutComicInfoCaching(ctx), book, page, true)
	})
	service.pagePrefetch.logger = logger
	service.volumePrefetch = newVolumeIndexPrefetcher(
		store, func(ctx context.Context, book database.Book) ([]PageEntry, error) {
			return service.ListPages(WithPhysicalArchiveOnly(WithoutComicInfoCaching(ctx)), book)
		}, logger,
	)
	if store != nil {
		service.startComicInfoCache()
	}
	return service
}

// WithGDrive attaches a shared lazy Google Drive manager to all archive readers (ZIP/RAR/PDF/EPUB).
func (s *Service) WithGDrive(mgr *gdrive.Manager) *Service {
	if s != nil && mgr != nil {
		s.gdrive = mgr
		if s.zip != nil {
			s.zip.gdrive = mgr
		}
		if s.rar != nil {
			s.rar.gdrive = mgr
		}
	}
	return s
}

type localReplicaOnlyKey struct{}
type physicalArchiveOnlyKey struct{}

// WithLocalReplicaOnly restricts archive replica resolution and opening to
// enabled local/SMB physical replicas only, preventing silent failover to
// remote (115/WebDAV) replicas. INVARIANT(§5.1, §5.13)
func WithLocalReplicaOnly(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, localReplicaOnlyKey{}, true)
}

func localReplicaOnlyFromContext(ctx context.Context) bool {
	return ctx != nil && ctx.Value(localReplicaOnlyKey{}) == true
}

// WithPhysicalArchiveOnly restricts archive replica resolution and opening to
// enabled physical archive providers (115/local/webdav/gdrive) only, returning
// ErrVirtualRemoteBook when a book or union volume has no physical archive replica.
func WithPhysicalArchiveOnly(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, physicalArchiveOnlyKey{}, true)
}

func physicalArchiveOnlyFromContext(ctx context.Context) bool {
	return ctx != nil && ctx.Value(physicalArchiveOnlyKey{}) == true
}

func (s *Service) resolveCandidates(ctx context.Context, book database.Book) ([]database.Book, bool, error) {
	localOnly := localReplicaOnlyFromContext(ctx)
	physicalOnly := physicalArchiveOnlyFromContext(ctx)
	if s.store != nil {
		sources, srcMeta, err := s.store.UnionBookSourceBooks(ctx, book.ID)
		if err == nil && len(sources) > 0 {
			if !localOnly && !physicalOnly {
				return sources, true, nil
			}
			filtered := make([]database.Book, 0, len(sources))
			for i, cand := range sources {
				provider := ""
				if i < len(srcMeta) {
					provider = srcMeta[i].ProviderType
				}
				caps := providercap.Spec(provider)
				if localOnly {
					if caps.SupportsLocalDirectFD {
						filtered = append(filtered, cand)
					}
					continue
				}
				if caps.HasPhysicalArchiveBytes {
					filtered = append(filtered, cand)
				}
			}
			if len(filtered) == 0 {
				if localOnly {
					return nil, true, ErrLocalReplicaUnavailable
				}
				return nil, true, ErrVirtualRemoteBook
			}
			return filtered, true, nil
		}
		if localOnly || physicalOnly {
			if err != nil {
				return nil, false, err
			}
			lib, libErr := s.store.LibraryBasic(ctx, book.LibraryID)
			if libErr != nil {
				if errors.Is(libErr, sql.ErrNoRows) {
					if localOnly {
						return nil, false, ErrLocalReplicaUnavailable
					}
					return nil, false, sql.ErrNoRows
				}
				return nil, false, libErr
			}
			if !lib.Enabled {
				if localOnly {
					return nil, false, ErrLocalReplicaUnavailable
				}
				return nil, false, sql.ErrNoRows
			}
			caps := lib.Caps()
			if localOnly {
				if !caps.SupportsLocalDirectFD {
					return nil, false, ErrLocalReplicaUnavailable
				}
				return []database.Book{book}, false, nil
			}
			if caps.IsVirtualRemoteMount {
				return nil, false, ErrVirtualRemoteBook
			}
			if caps.IsUnion {
				return nil, false, sql.ErrNoRows
			}
			if !caps.HasPhysicalArchiveBytes {
				return nil, false, ErrVirtualRemoteBook
			}
			return []database.Book{book}, false, nil
		}
	} else if localOnly {
		return nil, false, ErrLocalReplicaUnavailable
	} else if physicalOnly {
		return nil, false, ErrVirtualRemoteBook
	}
	return []database.Book{book}, false, nil
}

func (s *Service) SetEPUBCoverSink(sink EPUBCoverSink) {
	if s != nil && s.epub != nil {
		s.epub.setCoverSink(sink)
	}
}

// ReadEPUBCover reads the OPF cover-image bytes of an EPUB book (used by explicit maintenance tasks).
func (s *Service) ReadEPUBCover(ctx context.Context, book database.Book) ([]byte, error) {
	if !IsEPUB(book.Name) {
		return nil, ErrUnsupportedArchive
	}
	ctx = withServiceLifecycle(WithPhysicalArchiveOnly(withLogicalBookContext(ctx, book)), s.lifecycle)
	candidates, _, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for idx, cand := range candidates {
		data, err := s.epub.readCoverImage(ctx, cand)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if !shouldFallbackReplica(err) || idx+1 >= len(candidates) {
			return nil, err
		}
	}
	return nil, lastErr
}

// OpenBookStream opens the underlying archive file as an io.ReadSeeker suitable for
// http.ServeContent (supporting HEAD and HTTP Range / 206 Partial Content across all providers).
func (s *Service) OpenBookStream(ctx context.Context, book database.Book) (io.ReadSeeker, int64, time.Time, io.Closer, error) {
	ctx = withServiceLifecycle(WithPhysicalArchiveOnly(ctx), s.lifecycle)
	candidates, _, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return nil, 0, time.Time{}, nil, err
	}
	blockSize := int64(1 << 20)
	if s.store != nil {
		blockSize = s.store.Int64Setting(ctx, "range_block_size", 1<<20)
	}
	var lastErr error
	for idx, cand := range candidates {
		readerAt, size, err := openBookReaderAtWithSize(
			ctx, cand, s.store, s.zip.client, s.zip.webdav, s.gdrive, s.zip.cache, s.logger, blockSize,
		)
		if err == nil {
			modTime := cand.UpdatedAt
			if cand.FileModifiedAt != nil && !cand.FileModifiedAt.IsZero() {
				modTime = *cand.FileModifiedAt
			}
			return io.NewSectionReader(readerAt, 0, size), size, modTime, readerAt, nil
		}
		lastErr = err
		if !shouldFallbackReplica(err) || idx+1 >= len(candidates) {
			return nil, 0, time.Time{}, nil, err
		}
	}
	return nil, 0, time.Time{}, nil, lastErr
}

func shouldFallbackReplica(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, sql.ErrNoRows) ||
		errors.Is(err, ErrEncryptedPDF) || errors.Is(err, ErrEPUBDRMUnsupported) || errors.Is(err, ErrEPUBReflowUnsupported) ||
		errors.Is(err, ErrLocalReplicaUnavailable) ||
		isArchivePasswordError(err) {
		return false
	}
	return true
}

func (s *Service) cachedArchiveFormat(ctx context.Context, book database.Book) string {
	if s.store == nil {
		return ""
	}
	raw, ok, err := s.store.ArchiveIndexRawForVersion(ctx, book.ID, bookVersion(book))
	if err != nil || !ok {
		return ""
	}
	var pages []PageEntry
	if json.Unmarshal([]byte(raw), &pages) != nil || len(pages) == 0 {
		return ""
	}
	switch pages[0].Format {
	case formatZIP, formatRAR:
		return pages[0].Format
	default:
		return ""
	}
}

func (s *Service) detectMagicFormat(ctx context.Context, book database.Book) string {
	readerAt, actualSize, err := openBookReaderAtWithSize(
		ctx, book, s.store, s.zip.client, s.zip.webdav, s.gdrive, s.zip.cache, s.logger, 64<<10,
	)
	if err != nil || actualSize < 4 {
		if readerAt != nil {
			_ = readerAt.Close()
		}
		return ""
	}
	defer readerAt.Close()
	var header [8]byte
	n, err := readerAt.ReadAt(header[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	sig := header[:n]
	switch {
	case len(sig) >= 7 && bytes.HasPrefix(sig, []byte{'R', 'a', 'r', '!', 0x1a, 0x07}):
		return formatRAR
	case len(sig) >= 4 && (bytes.HasPrefix(sig, []byte{'P', 'K', 0x03, 0x04}) ||
		bytes.HasPrefix(sig, []byte{'P', 'K', 0x05, 0x06}) ||
		bytes.HasPrefix(sig, []byte{'P', 'K', 0x07, 0x08})):
		return formatZIP
	default:
		return ""
	}
}

func (s *Service) effectiveFormat(ctx context.Context, book database.Book) string {
	if IsPDF(book.Name) {
		return formatPDF
	}
	if IsEPUB(book.Name) {
		return formatEPUB
	}
	if cached := s.cachedArchiveFormat(ctx, book); cached != "" {
		return cached
	}
	return archiveFormat(book.Name)
}

type sharedIndexKey struct{}

type indexWriteError struct{ error }

func finishIndexWrite(ctx context.Context, err error) error {
	if err != nil && ctx.Value(sharedIndexKey{}) == true {
		return indexWriteError{err}
	}
	return database.OptionalCacheWriteError(ctx, "upsert archive index", err)
}

func sharedIndexError(ctx context.Context, err error) error {
	if writeErr, ok := err.(indexWriteError); ok {
		return database.OptionalCacheWriteError(ctx, "upsert archive index", writeErr.error)
	}
	return err
}

func (s *Service) listPagesDirect(ctx context.Context, book database.Book) ([]PageEntry, error) {
	if lib, isVirtual, vErr := s.resolveVirtualLibrary(ctx, book); isVirtual {
		if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok && hint != nil {
			hint.format = formatVirtual
		}
		if vErr != nil {
			return nil, vErr
		}
		return s.listVirtualPages(ctx, lib, book)
	} else if vErr != nil {
		return nil, vErr
	}
	book = s.refreshCalibratedBook(ctx, book)
	if IsPDF(book.Name) {
		return s.pdf.listPages(ctx, book)
	}
	if IsEPUB(book.Name) {
		return s.epub.listPages(ctx, book)
	}
	logical, _ := logicalBookFromContext(ctx)
	// A union binding or explicit unlock can supply a different password for the
	// same physical file. Share only results with the same password context.
	password, explicit := explicitArchivePasswordFromContext(ctx)
	digest := sha256.Sum256([]byte(password))
	key := fmt.Sprintf("%q:%q:%q:%t:%x", book.ID, bookVersion(book), logical.ID, explicit, digest)
	type indexResult struct {
		pages    []PageEntry
		hint     comicInfoHint
		takeHint sync.Once
	}
	val, err := s.indexFlights.do(ctx, s.lifecycle, 2*time.Minute, key, func(buildCtx context.Context) (any, error) {
		var hint comicInfoHint
		buildCtx = context.WithValue(buildCtx, comicInfoHintKey{}, &hint)
		buildCtx = context.WithValue(buildCtx, sharedIndexKey{}, true)
		pages, err := s.buildPageIndex(buildCtx, book)
		return &indexResult{pages: pages, hint: hint}, err
	})
	if val == nil {
		return nil, sharedIndexError(ctx, err)
	}
	index := val.(*indexResult)
	if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok {
		index.takeHint.Do(func() { *hint = index.hint })
	}
	return index.pages, sharedIndexError(ctx, err)
}

func (s *Service) buildPageIndex(ctx context.Context, book database.Book) ([]PageEntry, error) {
	primary := s.effectiveFormat(ctx, book)
	var (
		pages []PageEntry
		err   error
	)
	switch primary {
	case formatZIP:
		pages, err = s.zip.ListPages(ctx, book)
	case formatRAR:
		pages, err = s.rar.ListPages(ctx, book)
	default:
		return nil, ErrUnsupportedArchive
	}
	if err == nil {
		return pages, nil
	}
	if (primary == formatZIP && errors.Is(err, ErrInvalidZIP)) || (primary == formatRAR && errors.Is(err, ErrInvalidRAR)) {
		if detected := s.detectMagicFormat(ctx, book); detected != "" && detected != primary {
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelWarn,
				Component:     "archive",
				Stage:         "archive_fallback",
				Action:        "magic_detect",
				CorrelationID: book.ID,
				Detail:        "archive file header differs from extension; falling back by magic bytes",
				Meta:          map[string]any{"format": primary, "fallbackFormat": detected},
			})
			switch detected {
			case formatZIP:
				return s.zip.ListPages(ctx, book)
			case formatRAR:
				return s.rar.ListPages(ctx, book)
			}
		}
	}
	return pages, err
}

func (s *Service) readPageDirect(ctx context.Context, book database.Book, pageNumber int) (PageData, error) {
	started := time.Now()
	var page PageData
	var err error
	diagFormat := archiveFormat(book.Name)
	if lib, isVirtual, vErr := s.resolveVirtualLibrary(ctx, book); isVirtual {
		diagFormat = formatVirtual
		if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok && hint != nil {
			hint.format = formatVirtual
		}
		if vErr != nil {
			err = vErr
		} else {
			page, err = s.readVirtualPage(ctx, lib, book, pageNumber)
		}
	} else if vErr != nil {
		err = vErr
	} else {
		book = s.refreshCalibratedBook(ctx, book)
		if IsPDF(book.Name) {
			page, err = s.pdf.readPage(ctx, book, pageNumber)
		} else {
			var pages []PageEntry
			pages, err = s.listPagesDirect(ctx, book)
			if err == nil {
				book = s.refreshCalibratedBook(ctx, book)
				if pageNumber < 1 || pageNumber > len(pages) {
					err = sql.ErrNoRows
				} else {
					entry := pages[pageNumber-1]
					format := entry.Format
					if format == "" {
						format = archiveFormat(book.Name)
					}
					switch format {
					case formatZIP:
						page, err = s.zip.readIndexedPage(ctx, book, entry, pageNumber, len(pages))
					case formatRAR:
						page, err = s.rar.readIndexedPage(ctx, book, entry, pageNumber, len(pages))
					case formatEPUB:
						page, err = s.epub.readIndexedPage(ctx, book, entry, pageNumber, len(pages))
					default:
						err = ErrUnsupportedArchive
					}
				}
			}
		}
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelError,
				Component:     "archive",
				Stage:         "page_read",
				Action:        "read",
				Code:          diagnostics.ClassifyError(err),
				DurationMs:    time.Since(started).Milliseconds(),
				CorrelationID: book.ID,
				Detail:        err.Error(),
				Meta:          map[string]any{"format": diagFormat, "pageNumber": pageNumber},
			})
		}
		return PageData{}, err
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:         diagnostics.LevelDebug,
		Component:     "archive",
		Stage:         "page_read",
		Action:        "read",
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: book.ID,
		Meta:          map[string]any{"format": page.Entry.Format, "pageNumber": pageNumber, "sizeBytes": len(page.Data)},
	})
	return page, nil
}

func (s *Service) refreshCalibratedBook(ctx context.Context, book database.Book) database.Book {
	if (book.Size <= 0 || book.NeedSizeCalibration) && s.store != nil {
		if refreshed, err := s.store.BookByIDAny(ctx, book.ID); err == nil && refreshed.Size > 0 {
			return refreshed
		}
	}
	return book
}

func (s *Service) syncCalibratedUnionBookSize(ctx context.Context, book, cand database.Book) database.Book {
	if s.store == nil || (book.Size > 0 && !book.NeedSizeCalibration) {
		return book
	}
	if refreshed, err := s.store.BookByIDAny(ctx, book.ID); err == nil && refreshed.Size > 0 {
		return refreshed
	}
	if cand.ID != "" && cand.ID != book.ID {
		if refreshedCand, err := s.store.BookByIDAny(ctx, cand.ID); err == nil && refreshedCand.Size > 0 {
			book.Size = refreshedCand.Size
			book.NeedSizeCalibration = false
			return book
		}
	}
	if cand.Size > 0 {
		book.Size = cand.Size
		book.NeedSizeCalibration = false
	}
	return book
}

// EnsureCalibratedBook resolves and persists physical size metadata for books
// stored with Size<=0 or NeedSizeCalibration=true without reading archive bytes
// (metadata-only StatFileSize / file Stat). Virtual remote books are returned as-is.
func (s *Service) EnsureCalibratedBook(ctx context.Context, book database.Book) (database.Book, error) {
	if s == nil || (book.Size > 0 && !book.NeedSizeCalibration) {
		return book, nil
	}
	if refreshed := s.refreshCalibratedBook(ctx, book); refreshed.Size > 0 && !refreshed.NeedSizeCalibration {
		return refreshed, nil
	}
	if _, isVirtual, vErr := s.resolveVirtualLibrary(ctx, book); isVirtual {
		if vErr != nil {
			return book, vErr
		}
		return book, nil
	} else if vErr != nil {
		return book, vErr
	}
	ctx = withServiceLifecycle(WithPhysicalArchiveOnly(withLogicalBookContext(ctx, book)), s.lifecycle)
	candidates, isUnion, err := s.resolveCandidates(ctx, book)
	if err != nil {
		if errors.Is(err, ErrVirtualRemoteBook) {
			return book, nil
		}
		return book, err
	}
	blockSize := int64(1 << 20)
	if s.store != nil {
		blockSize = s.store.Int64Setting(ctx, "range_block_size", 1<<20)
	}
	var lastErr error
	for idx, cand := range candidates {
		readerAt, actualSize, oErr := openBookReaderAtWithSize(
			ctx, cand, s.store, s.zip.client, s.zip.webdav, s.gdrive, s.zip.cache, s.logger, blockSize,
		)
		if oErr == nil {
			_ = readerAt.Close()
			if isUnion {
				cand = s.refreshCalibratedBook(ctx, cand)
				book = s.syncCalibratedUnionBookSize(ctx, book, cand)
				if book.Size <= 0 && actualSize > 0 {
					book.Size = actualSize
				}
				book.NeedSizeCalibration = false
				return book, nil
			}
			refreshed := s.refreshCalibratedBook(ctx, book)
			if refreshed.Size <= 0 && actualSize > 0 {
				refreshed.Size = actualSize
				refreshed.NeedSizeCalibration = false
			}
			return refreshed, nil
		}
		lastErr = oErr
		if !shouldFallbackReplica(oErr) || idx+1 >= len(candidates) {
			return book, oErr
		}
	}
	return book, lastErr
}

func (s *Service) syncUnionIndexSummary(ctx context.Context, unionBook database.Book, epubMode string, pageCount int, duration time.Duration) {
	if s.store == nil || pageCount <= 0 {
		return
	}
	if IsEPUB(unionBook.Name) {
		_, _ = s.store.RecordEPUBArchiveIndexBuild(ctx, unionBook.ID, BookVersion(unionBook), "[]", pageCount, duration, epubMode)
		return
	}
	_ = s.store.RecordArchiveIndexBuild(ctx, unionBook.ID, BookVersion(unionBook), "[]", pageCount, duration)
}

// LoadStatus returns live server-side indexing/streaming progress for a book or specific page.
func (s *Service) LoadStatus(bookID string, pageNumber int) LoadProgress {
	if s == nil || s.loadTracker == nil {
		return LoadProgress{BookID: bookID, Stage: "idle"}
	}
	return s.loadTracker.Status(bookID, pageNumber)
}

func (s *Service) ListPages(ctx context.Context, book database.Book) ([]PageEntry, error) {
	ctx = withServiceLifecycle(withLogicalBookContext(ctx, book), s.lifecycle)
	candidates, isUnion, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return nil, err
	}
	ctx, finish := s.loadTracker.begin(ctx, book.ID, 0, "indexing", "正在读取归档目录索引…", book.Size)
	defer finish()
	var lastErr error
	for idx, cand := range candidates {
		started := time.Now()
		var hint comicInfoHint
		pages, err := s.listPagesDirect(withComicInfoHint(ctx, &hint), cand)
		cand = s.refreshCalibratedBook(ctx, cand)
		logicalBook := book
		if !isUnion && cand.ID == book.ID {
			logicalBook = cand
		} else if isUnion {
			logicalBook = s.syncCalibratedUnionBookSize(ctx, book, cand)
		}
		s.queueComicInfo(ctx, cand, logicalBook, hint, err)
		if err == nil {
			if isUnion {
				book = logicalBook
				s.syncUnionIndexSummary(ctx, book, effectiveEPUBMode(cand, book), len(pages), time.Since(started))
			}
			return pages, nil
		}
		lastErr = err
		if !shouldFallbackReplica(err) || idx+1 >= len(candidates) {
			return nil, err
		}
		reportLoadStage(ctx, "indexing", "当前存储层读取失败，正在自动切换备用层…")
		if s.logger != nil {
			s.logger.Warn("union book listPages failed on layer, falling back",
				"unionBook", book.ID, "failedLibrary", cand.LibraryID,
				"nextLibrary", candidates[idx+1].LibraryID, "error", err)
		}
	}
	return nil, lastErr
}

// VerifyAndBindBookPassword tests password against the real encrypted archive
// (verifying decryption of its first image page) and persists the password binding
// on success. Returns the page count or ErrArchivePasswordInvalid.
func (s *Service) VerifyAndBindBookPassword(ctx context.Context, book database.Book, password string) (int, error) {
	if IsPDF(book.Name) {
		return 0, ErrEncryptedPDF
	}
	if IsEPUB(book.Name) {
		return 0, ErrEPUBDRMUnsupported
	}
	if password == "" {
		return 0, ErrArchivePasswordRequired
	}
	// Virtual remote books never write to downstream archive_passwords; remote_ma
	// proxies verification to upstream while suwayomi fails closed.
	if lib, isVirtual, vErr := s.resolveVirtualLibrary(ctx, book); isVirtual {
		if vErr != nil {
			return 0, vErr
		}
		if !lib.Caps().SupportsUpstreamPasswordProxy {
			return 0, ErrVirtualUnlockUnsupported
		}
		vp := s.virtualMediaProvider()
		if vp == nil {
			return 0, ErrVirtualUnlockUnsupported
		}
		return vp.UnlockVirtualBook(ctx, lib, book, password)
	} else if vErr != nil {
		return 0, vErr
	}
	verifyCtx := withServiceLifecycle(WithPhysicalArchiveOnly(WithExplicitArchivePassword(withLogicalBookContext(ctx, book), password)), s.lifecycle)
	candidates, isUnion, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return 0, err
	}
	var lastErr error
	for idx, cand := range candidates {
		started := time.Now()
		pages, err := s.listPagesDirect(verifyCtx, cand)
		if err == nil {
			// listPagesDirect already verified decryption of the first encrypted page
			// against the explicit password; only persist a binding when the archive is
			// actually encrypted.
			if _, hasEnc := firstEncryptedPageEntry(pages); hasEnc && s.store != nil {
				var extra []database.Book
				if isUnion && cand.ID != "" && cand.ID != book.ID {
					extra = append(extra, cand)
				}
				if err := s.store.SaveArchivePasswordBinding(ctx, book, password, extra...); err != nil {
					return 0, err
				}
			}
			if isUnion {
				book = s.syncCalibratedUnionBookSize(ctx, book, cand)
				s.syncUnionIndexSummary(ctx, book, "", len(pages), time.Since(started))
			}
			return len(pages), nil
		}
		lastErr = err
		if !shouldFallbackReplica(err) || idx+1 >= len(candidates) {
			return 0, err
		}
	}
	return 0, lastErr
}

func (s *Service) ReadPage(
	ctx context.Context,
	book database.Book,
	pageNumber int,
) (PageData, error) {
	return s.readPage(ctx, book, pageNumber, false)
}

func (s *Service) readPage(ctx context.Context, book database.Book, pageNumber int, prefetch bool) (PageData, error) {
	ctx = withServiceLifecycle(withLogicalBookContext(ctx, book), s.lifecycle)
	candidates, isUnion, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return PageData{}, err
	}
	if !prefetch {
		if !netlimit.IsLowPriority(ctx) {
			s.pagePrefetch.preemptIfOutside(book.ID, pageNumber)
		}
		var finish func()
		ctx, finish = s.loadTracker.begin(ctx, book.ID, pageNumber, "downloading", "正在准备远程页面数据…", 0)
		defer finish()
	}
	var lastErr error
	for idx, cand := range candidates {
		if prefetch && IsPDF(cand.Name) {
			return PageData{}, ErrUnsupportedArchive
		}
		started := time.Now()
		var hint comicInfoHint
		page, err := s.readPageDirect(withComicInfoHint(ctx, &hint), cand, pageNumber)
		cand = s.refreshCalibratedBook(ctx, cand)
		logicalBook := book
		if !isUnion && cand.ID == book.ID {
			logicalBook = cand
		} else if isUnion {
			logicalBook = s.syncCalibratedUnionBookSize(ctx, book, cand)
		}
		s.queueComicInfo(ctx, cand, logicalBook, hint, err)
		if err == nil {
			if isUnion && page.TotalPages > 0 {
				book = logicalBook
				if ok, _ := s.store.HasArchiveIndexVersion(ctx, book.ID, BookVersion(book)); !ok {
					s.syncUnionIndexSummary(ctx, book, effectiveEPUBMode(cand, book), page.TotalPages, time.Since(started))
				}
			}
			return page, nil
		}
		lastErr = err
		if !shouldFallbackReplica(err) || idx+1 >= len(candidates) {
			return PageData{}, err
		}
		reportLoadStage(ctx, "downloading", "当前存储层读取失败，正在切换备用层重试…")
		if s.logger != nil {
			s.logger.Warn("union book readPage failed on layer, falling back",
				"unionBook", book.ID, "page", pageNumber, "failedLibrary", cand.LibraryID,
				"nextLibrary", candidates[idx+1].LibraryID, "error", err)
		}
	}
	return PageData{}, lastErr
}

func (s *Service) Prefetch(book database.Book, afterPage, count int) {
	if count > 0 && !IsPDF(book.Name) {
		if book.Size <= 0 || book.NeedSizeCalibration {
			book = s.refreshCalibratedBook(context.Background(), book)
		}
		s.pagePrefetch.start(book, afterPage, count)
	}
}

func (s *Service) PrefetchNextVolumeIndex(
	book database.Book,
	pageNumber, totalPages int,
) {
	s.volumePrefetch.Trigger(book, pageNumber, totalPages)
}

func (s *Service) Close() {
	s.lifecycle.cancelOnly()
	s.pagePrefetch.close()
	s.volumePrefetch.Close()
	if s.comicInfo != nil {
		s.comicInfo.cancel()
		<-s.comicInfo.done
	}
	if s.pdf != nil {
		s.pdf.renderer.close()
	}
	s.lifecycle.wait()
}

func MediaType(name string) string {
	switch archiveFormat(name) {
	case formatZIP:
		return "application/zip"
	case formatRAR:
		return "application/x-rar-compressed"
	case formatPDF:
		return "application/pdf"
	case formatEPUB:
		return "application/epub+zip"
	default:
		return "application/octet-stream"
	}
}

func IsPDF(name string) bool {
	return archiveFormat(name) == formatPDF
}

func archiveFormat(name string) string {
	if IsEPUB(name) {
		return formatEPUB
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".zip", ".cbz":
		return formatZIP
	case ".rar", ".cbr":
		return formatRAR
	case ".pdf":
		return formatPDF
	default:
		return ""
	}
}
