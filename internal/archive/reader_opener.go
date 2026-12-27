package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type ReaderAtCloser interface {
	io.ReaderAt
	io.Closer
}

type noopCloseReaderAt struct {
	io.ReaderAt
}

func (noopCloseReaderAt) Close() error { return nil }

type cryptReaderAtCloser struct {
	dec    *cryptwrap.DecryptedReaderAt
	raw    ReaderAtCloser
	remote bool
}

func (c *cryptReaderAtCloser) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.dec.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) && !isTransportOrContextError(err) {
		return n, cryptDecryptionError{err: err}
	}
	return n, err
}

func (c *cryptReaderAtCloser) Close() error {
	err1 := c.dec.Close()
	var err2 error
	if c.raw != nil {
		err2 = c.raw.Close()
	}
	if err1 != nil {
		return err1
	}
	return err2
}

func isRemoteReaderAt(r ReaderAtCloser) bool {
	if _, ok := r.(noopCloseReaderAt); ok {
		return true
	}
	if c, ok := r.(*cryptReaderAtCloser); ok {
		return c.remote
	}
	return false
}

type physicalOpenerDeps struct {
	store  *database.Store
	client *oneonefive.Client
	webdav *webdav.Manager
	gdrive *gdrive.Manager
	cache  *cache.Manager
	logger *slog.Logger
}

type physicalRawHandle struct {
	reader       ReaderAtCloser
	rawSize      int64
	calibrated   bool
	discoveredRK string
	isRemote     bool
}

// openPhysicalRawHandle dispatches exclusively across the four physical archive
// providers (local, webdav, gdrive, 115). Virtual remote providers fail with
// ErrVirtualRemoteBook and unknown providers fail closed with ErrUnsupportedProvider
// (zero default-to-115 fallback). Both plain and Rclone Crypt paths reuse this
// helper so cache/range/ holds ciphertext-only blocks and cold stat stays <= 1.
// INVARIANT(§5.1, §5.13)
func openPhysicalRawHandle(
	ctx context.Context,
	book database.Book,
	library database.Library,
	deps physicalOpenerDeps,
	blockSize int64,
	rawSizeHint int64,
	needStat bool,
	requireStat bool,
) (physicalRawHandle, error) {
	provider := library.EffectiveProvider()
	switch provider {
	case database.ProviderLocal:
		reportLoadProvider(ctx, database.ProviderLocal)
		file, err := localfs.OpenBook(library.RootPath, book.FileID)
		if err != nil {
			return physicalRawHandle{}, err
		}
		rawSize := rawSizeHint
		calibrated := false
		if detected := detectFileSize(file); detected > 0 {
			if rawSize != detected {
				calibrated = true
			}
			rawSize = detected
		}
		return physicalRawHandle{
			reader:     file,
			rawSize:    rawSize,
			calibrated: calibrated,
			isRemote:   false,
		}, nil

	case database.ProviderWebDAV:
		reportLoadProvider(ctx, database.ProviderWebDAV)
		webdavMgr := deps.webdav
		if webdavMgr == nil {
			webdavMgr = webdav.NewManager()
		}
		account, err := deps.store.WebDAVAccountSecret(ctx, library.WebDAVAccountID)
		if err != nil {
			return physicalRawHandle{}, fmt.Errorf("load WebDAV account: %w", err)
		}
		rawSize := rawSizeHint
		calibrated := false
		if needStat {
			detected, statErr := webdavMgr.StatFileSize(ctx, account, library.RootPath, book.FileID)
			if statErr != nil {
				if requireStat {
					return physicalRawHandle{}, statErr
				}
			} else if detected > 0 {
				rawSize = detected
				calibrated = true
			}
		}
		rawBook := book
		if rawSize > 0 {
			rawBook.Size = rawSize
		}
		return physicalRawHandle{
			reader: noopCloseReaderAt{NewWebDAVReaderAt(
				ctx, rawBook, library, account, deps.store, webdavMgr, deps.cache, deps.logger, blockSize,
			)},
			rawSize:    rawSize,
			calibrated: calibrated,
			isRemote:   true,
		}, nil

	case database.ProviderGDrive:
		reportLoadProvider(ctx, database.ProviderGDrive)
		gdriveMgr := deps.gdrive
		if gdriveMgr == nil {
			gdriveMgr = gdrive.NewManager(deps.store)
		}
		rawSize := rawSizeHint
		discoveredRK := book.ResourceKey
		calibrated := false
		if needStat {
			detected, rk, statErr := gdriveMgr.StatFileSize(ctx, library.GDriveAccountID, book.FileID, book.ResourceKey)
			if rk != "" {
				discoveredRK = rk
			}
			if statErr != nil {
				if requireStat {
					return physicalRawHandle{}, statErr
				}
			} else if detected > 0 {
				rawSize = detected
				calibrated = true
			}
		}
		rawBook := book
		if rawSize > 0 {
			rawBook.Size = rawSize
		}
		rawBook.ResourceKey = discoveredRK
		return physicalRawHandle{
			reader: noopCloseReaderAt{NewGDriveReaderAt(
				ctx, rawBook, library, deps.store, gdriveMgr, deps.cache, deps.logger, blockSize,
			)},
			rawSize:      rawSize,
			calibrated:   calibrated,
			discoveredRK: discoveredRK,
			isRemote:     true,
		}, nil

	case database.Provider115:
		reportLoadProvider(ctx, database.Provider115)
		rawBook := book
		if rawSizeHint > 0 {
			rawBook.Size = rawSizeHint
		}
		return physicalRawHandle{
			reader: noopCloseReaderAt{NewRemoteReaderAtWithBlockSize(
				ctx, rawBook, deps.store, deps.client, deps.cache, deps.logger, blockSize,
			)},
			rawSize:  rawSizeHint,
			isRemote: true,
		}, nil

	case database.ProviderRemoteMA, database.ProviderSuwayomi:
		return physicalRawHandle{}, ErrVirtualRemoteBook

	case database.ProviderUnion:
		return physicalRawHandle{}, sql.ErrNoRows

	default:
		return physicalRawHandle{}, fmt.Errorf("%w: %q", ErrUnsupportedProvider, library.ProviderType)
	}
}

func openBookReaderAtWithSize(
	ctx context.Context,
	book database.Book,
	store *database.Store,
	client115 *oneonefive.Client,
	webdavMgr *webdav.Manager,
	gdriveMgr *gdrive.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
	blockSize int64,
) (ReaderAtCloser, int64, error) {
	library, err := store.LibraryBasic(ctx, book.LibraryID)
	if err != nil {
		return nil, 0, err
	}
	if !library.Enabled {
		return nil, 0, sql.ErrNoRows
	}
	caps := library.Caps()
	if localReplicaOnlyFromContext(ctx) && !caps.SupportsLocalDirectFD {
		return nil, 0, ErrLocalReplicaUnavailable
	}
	if caps.IsVirtualRemoteMount {
		return nil, 0, ErrVirtualRemoteBook
	}
	if caps.IsUnion {
		return nil, 0, sql.ErrNoRows
	}
	if !caps.HasPhysicalArchiveBytes {
		return nil, 0, fmt.Errorf("%w: %q", ErrUnsupportedProvider, library.ProviderType)
	}

	deps := physicalOpenerDeps{
		store:  store,
		client: client115,
		webdav: webdavMgr,
		gdrive: gdriveMgr,
		cache:  cacheManager,
		logger: logger,
	}
	if library.CryptEnabled {
		return openEncryptedBookReaderAtWithSize(ctx, book, library, deps, blockSize)
	}

	needStat := book.Size <= 0
	handle, err := openPhysicalRawHandle(ctx, book, library, deps, blockSize, book.Size, needStat, needStat)
	if err != nil {
		return nil, 0, err
	}
	if handle.calibrated && handle.rawSize > 0 {
		switch library.EffectiveProvider() {
		case database.ProviderLocal:
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelWarn,
				Component:     "archive",
				Stage:         "size_calibrate",
				Action:        "local_fd",
				CorrelationID: book.ID,
				Detail:        "calibrated local/SAF archive size from file descriptor",
				Meta: map[string]any{
					"provider":    database.ProviderLocal,
					"sizeBytes":   book.Size,
					"actualBytes": handle.rawSize,
				},
			})
			persistCalibratedBookSize(ctx, store, book.ID, handle.rawSize)
		case database.ProviderWebDAV:
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelWarn,
				Component:     "archive",
				Stage:         "size_calibrate",
				Action:        "webdav_stat",
				CorrelationID: book.ID,
				Detail:        "calibrated missing WebDAV archive size",
				Meta: map[string]any{
					"provider":    database.ProviderWebDAV,
					"sizeBytes":   book.Size,
					"actualBytes": handle.rawSize,
				},
			})
			persistCalibratedBookSize(ctx, store, book.ID, handle.rawSize)
		case database.ProviderGDrive:
			_ = store.CalibrateBookSize(ctx, book.ID, handle.rawSize, handle.rawSize, handle.discoveredRK)
		}
	}
	return handle.reader, handle.rawSize, nil
}

// openEncryptedBookReaderAtWithSize enforces the strict layering order:
// archive parser -> cryptwrap.DecryptedReaderAt (pure memory) -> 1 MiB ciphertext Range disk cache -> physical backend.
// When rawSize <= 32 or need_size_calibration is set, openPhysicalRawHandle calibrates the raw ciphertext size once before DecryptedSize.
func openEncryptedBookReaderAtWithSize(
	ctx context.Context,
	book database.Book,
	library database.Library,
	deps physicalOpenerDeps,
	blockSize int64,
) (ReaderAtCloser, int64, error) {
	sec, err := deps.store.LibraryCryptSecret(ctx, library.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("load library crypt secret: %w", err)
	}
	dec, err := cryptwrap.NewDecorator(cryptwrap.Config{
		Enabled:                 sec.Enabled,
		Password:                sec.Password,
		Password2:               sec.Password2,
		FilenameEncryption:      sec.FilenameEncryption,
		DirectoryNameEncryption: sec.DirectoryNameEncryption,
		FilenameEncoding:        sec.FilenameEncoding,
		EncryptedSuffix:         sec.EncryptedSuffix,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("init crypt decorator: %w", err)
	}

	rawSize := book.RawSize
	if rawSize <= 0 && !book.NeedSizeCalibration && book.Size > 0 {
		rawSize = dec.Cipher().EncryptedSize(book.Size)
	}
	needCal := book.NeedSizeCalibration || rawSize <= cryptwrap.RcloneCryptHeaderBytes

	handle, err := openPhysicalRawHandle(ctx, book, library, deps, blockSize, rawSize, needCal, true)
	if err != nil {
		return nil, 0, err
	}
	plainSize, resolvedRaw, _, err := dec.EnsurePlainSize(ctx, handle.rawSize, false, nil)
	if err != nil {
		_ = handle.reader.Close()
		return nil, 0, err
	}
	if handle.calibrated || book.Size != plainSize || book.RawSize != resolvedRaw || handle.discoveredRK != book.ResourceKey {
		_ = deps.store.CalibrateBookSize(ctx, book.ID, plainSize, resolvedRaw, handle.discoveredRK)
	}
	decReader, err := dec.NewDecryptedReaderAt(ctx, handle.reader, resolvedRaw)
	if err != nil {
		_ = handle.reader.Close()
		return nil, 0, err
	}
	return &cryptReaderAtCloser{dec: decReader, raw: handle.reader, remote: handle.isRemote}, plainSize, nil
}

func detectFileSize(file *os.File) int64 {
	if file == nil {
		return 0
	}
	if info, err := file.Stat(); err == nil && info.Size() > 0 {
		return info.Size()
	}
	cur, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0
	}
	end, err := file.Seek(0, io.SeekEnd)
	_, _ = file.Seek(cur, io.SeekStart)
	if err != nil || end <= 0 {
		return 0
	}
	return end
}

func persistCalibratedBookSize(ctx context.Context, store *database.Store, bookID string, size int64) {
	if store == nil || bookID == "" || size <= 0 {
		return
	}
	_ = store.CalibrateBookSize(ctx, bookID, size, 0, "")
}

type WebDAVReaderAt struct {
	ctx       context.Context
	book      database.Book
	library   database.Library
	account   database.WebDAVAccountSecret
	store     *database.Store
	webdav    *webdav.Manager
	cache     *cache.Manager
	logger    *slog.Logger
	blockSize int64
	maxBytes  int64
}

func NewWebDAVReaderAt(
	ctx context.Context,
	book database.Book,
	library database.Library,
	account database.WebDAVAccountSecret,
	store *database.Store,
	webdavMgr *webdav.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
	blockSize int64,
) *WebDAVReaderAt {
	if blockSize <= 0 {
		blockSize = store.Int64Setting(ctx, "range_block_size", 1<<20)
	}
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	return &WebDAVReaderAt{
		ctx:       ctx,
		book:      book,
		library:   library,
		account:   account,
		store:     store,
		webdav:    webdavMgr,
		cache:     cacheManager,
		logger:    logger,
		blockSize: blockSize,
		maxBytes:  store.Int64Setting(ctx, "range_cache_max_bytes", 10<<30),
	}
}

func (r *WebDAVReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.book.Size {
		return 0, io.EOF
	}
	requested := len(p)
	short := false
	if int64(len(p)) > r.book.Size-off {
		p = p[:r.book.Size-off]
		short = true
	}
	written := 0
	for written < len(p) {
		absolute := off + int64(written)
		blockIndex := absolute / r.blockSize
		blockOffset := absolute % r.blockSize
		block, _, err := r.cache.GetOrLoad(
			r.ctx,
			cache.TypeRange,
			r.blockKey(blockIndex),
			r.maxBytes,
			func(ctx context.Context) ([]byte, error) { return r.fetchBlock(ctx, blockIndex) },
		)
		if err != nil {
			if !isTransportOrContextError(err) {
				err = wrapRemoteIOError(err)
			}
			return written, err
		}
		if blockOffset >= int64(len(block)) {
			return written, wrapRemoteIOError(fmt.Errorf(
				"webdav: short range block %d: got %d bytes, need offset %d: %w",
				blockIndex, len(block), blockOffset, io.ErrUnexpectedEOF,
			))
		}
		n := copy(p[written:], block[blockOffset:])
		written += n
	}
	if written < len(p) || short || written < requested {
		return written, io.EOF
	}
	return written, nil
}

func (r *WebDAVReaderAt) blockKey(index int64) string {
	modText := ""
	if r.book.FileModifiedAt != nil {
		modText = r.book.FileModifiedAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf(
		"wd:%s:%s:%d:%s:%s:%d:%d",
		r.book.LibraryID, r.book.FileID, r.book.Size, r.book.SHA1, modText, r.blockSize, index,
	)
}

func (r *WebDAVReaderAt) fetchBlock(ctx context.Context, index int64) ([]byte, error) {
	start := index * r.blockSize
	end := min(start+r.blockSize-1, r.book.Size-1)
	expected := end - start + 1
	started := time.Now()
	reportLoadProvider(ctx, database.ProviderWebDAV)
	reportLoadStage(ctx, "", "正在从 WebDAV 流式拉取数据分块…")
	data, err := r.webdav.FetchRange(ctx, r.account, r.library.RootPath, r.book.FileID, start, end)
	if err != nil {
		if errors.Is(err, webdav.ErrRangeNotSupported) {
			return nil, ErrRangeNotSupported
		}
		return nil, wrapRemoteIOError(err)
	}
	reportLoadBytes(ctx, int64(len(data)), 0)
	if err := r.store.RecordBookDownload(ctx, r.book, expected, time.Since(started)); err != nil && r.logger != nil {
		r.logger.Warn("record WebDAV range download stats", "book", r.book.ID, "error", err)
	}
	return data, nil
}
