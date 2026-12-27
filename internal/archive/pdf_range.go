package archive

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func openPDFBook(ctx context.Context, book database.Book, store *database.Store, client *oneonefive.Client,
	webDAV *webdav.Manager, gdriveMgr *gdrive.Manager, cacheManager *cache.Manager, logger *slog.Logger,
) (ReaderAtCloser, int64, error) {
	// Small metadata reads should not pull megabytes of an adjacent image.
	blockSize := store.Int64Setting(ctx, "range_block_size", 1<<20)
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	blockSize = min(blockSize, 256<<10)
	reader, size, err := openBookReaderAtWithSize(ctx, book, store, client, webDAV, gdriveMgr, cacheManager, logger, blockSize)
	if err != nil {
		return nil, 0, err
	}
	if isRemoteReaderAt(reader) {
		reader = &pdfRangeReader{ReaderAtCloser: reader, blockSize: blockSize, size: size, remaining: 256 << 20}
	}
	return reader, size, nil
}

type pdfRangeBlock struct {
	start int64
	data  []byte
}

// A two-block window prevents repeated disk-cache reads for PDF's small
// parser reads. Its budget counts aligned blocks as well as parsed bytes.
type pdfRangeReader struct {
	ReaderAtCloser
	blockSize, size, remaining int64
	blocks                     [2]pdfRangeBlock
}

func (r *pdfRangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > r.size {
		return 0, io.EOF
	}
	written := 0
	for written < len(p) && off < r.size {
		start := off / r.blockSize * r.blockSize
		if len(r.blocks[0].data) == 0 || start != r.blocks[0].start {
			if len(r.blocks[1].data) == 0 || start != r.blocks[1].start {
				n := min(r.blockSize, r.size-start)
				if n > r.remaining {
					return written, ErrPageTooLarge
				}
				r.blocks[1].data = nil
				data := make([]byte, n)
				readN, err := r.ReaderAtCloser.ReadAt(data, start)
				if readN != int(n) {
					if err == nil || errors.Is(err, io.EOF) {
						err = io.ErrUnexpectedEOF
					}
					return written, err
				}
				if err != nil && !errors.Is(err, io.EOF) {
					return written, err
				}
				r.remaining -= n
				r.blocks[1] = pdfRangeBlock{start: start, data: data}
			}
			r.blocks[0], r.blocks[1] = r.blocks[1], r.blocks[0]
		}
		n := copy(p[written:], r.blocks[0].data[off-start:])
		written += n
		off += int64(n)
	}
	if written < len(p) {
		return written, io.EOF
	}
	return written, nil
}
