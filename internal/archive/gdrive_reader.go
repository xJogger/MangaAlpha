// Google Drive fileId O(1) Range reader backed by 1 MiB Range disk cache (storing raw
// ciphertext blocks when crypt is enabled) and DualChannelLimiter priority channel.
// INVARIANT(§3.4, §5.1)

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

// GDriveReaderAt implements io.ReaderAt over Google Drive files/{fileId}?alt=media
// with 1 MiB Range block caching. For crypt-enabled libraries, book.Size is set to
// the physical ciphertext raw_size so disk cache strictly holds ciphertext bytes only.
type GDriveReaderAt struct {
	ctx       context.Context
	book      database.Book
	library   database.Library
	store     *database.Store
	gdrive    *gdrive.Manager
	cache     *cache.Manager
	logger    *slog.Logger
	blockSize int64
	maxBytes  int64
}

// NewGDriveReaderAt constructs a Range-cached io.ReaderAt for a Google Drive book.
func NewGDriveReaderAt(
	ctx context.Context,
	book database.Book,
	library database.Library,
	store *database.Store,
	gdriveMgr *gdrive.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
	blockSize int64,
) *GDriveReaderAt {
	if blockSize <= 0 {
		blockSize = store.Int64Setting(ctx, "range_block_size", 1<<20)
	}
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	return &GDriveReaderAt{
		ctx:       ctx,
		book:      book,
		library:   library,
		store:     store,
		gdrive:    gdriveMgr,
		cache:     cacheManager,
		logger:    logger,
		blockSize: blockSize,
		maxBytes:  store.Int64Setting(ctx, "range_cache_max_bytes", 10<<30),
	}
}

func (r *GDriveReaderAt) ReadAt(p []byte, off int64) (int, error) {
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
				"gdrive: short range block %d: got %d bytes, need offset %d: %w",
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

func (r *GDriveReaderAt) blockKey(index int64) string {
	modText := ""
	if r.book.FileModifiedAt != nil {
		modText = r.book.FileModifiedAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf(
		"gd:%s:%s:%d:%s:%s:%d:%d",
		r.book.LibraryID, r.book.FileID, r.book.Size, r.book.SHA1, modText, r.blockSize, index,
	)
}

func (r *GDriveReaderAt) fetchBlock(ctx context.Context, index int64) ([]byte, error) {
	start := index * r.blockSize
	end := min(start+r.blockSize-1, r.book.Size-1)
	expected := end - start + 1
	started := time.Now()
	reportLoadProvider(ctx, database.ProviderGDrive)
	reportLoadStage(ctx, "", "正在从 Google Drive 流式拉取数据分块…")
	highPriority := !netlimit.IsLowPriority(ctx)
	data, err := r.gdrive.OpenRawRangeByFileID(
		ctx, r.library.GDriveAccountID, r.book.FileID, r.book.ResourceKey, start, end, highPriority,
	)
	if err != nil {
		if errors.Is(err, gdrive.ErrRangeNotSupported) {
			return nil, ErrRangeNotSupported
		}
		return nil, wrapRemoteIOError(err)
	}
	if int64(len(data)) != expected {
		return nil, wrapRemoteIOError(fmt.Errorf("gdrive: range block %d returned %d bytes, expected %d", index, len(data), expected))
	}
	reportLoadBytes(ctx, int64(len(data)), 0)
	if err := r.store.RecordBookDownload(ctx, r.book, expected, time.Since(started)); err != nil && r.logger != nil {
		r.logger.Warn("record Google Drive range download stats", "book", r.book.ID, "error", err)
	}
	return data, nil
}
