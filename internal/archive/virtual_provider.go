// Virtual media provider bridge enforcing physicalArchiveOnly / localReplicaOnly guardrails.
// INVARIANT(§5.1, §5.13)

package archive

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const formatVirtual = "virtual"

// VirtualPageMeta describes a single 1-based page exposed by a remote virtual
// book backend (remote_ma or suwayomi).
type VirtualPageMeta struct {
	Index     int
	Name      string
	MediaType string
	Width     int
	Height    int
}

// VirtualPageContent carries validated image bytes for a single virtual page.
type VirtualPageContent struct {
	Data      []byte
	MediaType string
	FileName  string
}

// VirtualBookStream carries an on-demand download stream for a virtual remote book.
type VirtualBookStream struct {
	Body        io.ReadCloser
	ContentType string
	FileName    string
	Size        int64
	ModTime     time.Time
}

// VirtualMediaProvider bridges remote virtual book backends into archive.Service
// via a narrow interface so internal/archive never imports internal/remotemount.
type VirtualMediaProvider interface {
	ListVirtualPages(ctx context.Context, lib database.Library, book database.Book) ([]VirtualPageMeta, error)
	ReadVirtualPage(ctx context.Context, lib database.Library, book database.Book, pageNum int) (VirtualPageContent, error)
	UnlockVirtualBook(ctx context.Context, lib database.Library, book database.Book, password string) (int, error)
	OpenVirtualBookStream(ctx context.Context, lib database.Library, book database.Book) (VirtualBookStream, error)
}

// WithVirtualMediaProvider attaches a remote virtual media provider for on-demand
// page listing and streaming of remote_ma and suwayomi virtual books.
func (s *Service) WithVirtualMediaProvider(p VirtualMediaProvider) *Service {
	if s == nil {
		return s
	}
	s.virtualMediaMu.Lock()
	s.virtualMedia = p
	s.virtualMediaMu.Unlock()
	return s
}

func (s *Service) virtualMediaProvider() VirtualMediaProvider {
	if s == nil {
		return nil
	}
	s.virtualMediaMu.RLock()
	p := s.virtualMedia
	s.virtualMediaMu.RUnlock()
	return p
}

// resolveVirtualLibrary checks whether book belongs to a remote mount library and
// enforces localReplicaOnly / physicalArchiveOnly guardrails before any virtual
// provider call can occur.
func (s *Service) resolveVirtualLibrary(ctx context.Context, book database.Book) (database.Library, bool, error) {
	if s == nil || s.store == nil || book.LibraryID == "" {
		return database.Library{}, false, nil
	}
	// Fast path when no VirtualMediaProvider is wired: physical archive formats already
	// enforce ErrVirtualRemoteBook in openBookReaderAtWithSize without an extra DB lookup.
	if s.virtualMediaProvider() == nil && archiveFormat(book.Name) != "" {
		return database.Library{}, false, nil
	}
	lib, err := s.store.LibraryBasic(ctx, book.LibraryID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.Library{}, false, nil
		}
		return database.Library{}, false, err
	}
	if !lib.Caps().IsVirtualRemoteMount {
		return database.Library{}, false, nil
	}
	if !lib.Enabled {
		return database.Library{}, true, sql.ErrNoRows
	}
	if localReplicaOnlyFromContext(ctx) {
		return database.Library{}, true, ErrLocalReplicaUnavailable
	}
	if physicalArchiveOnlyFromContext(ctx) {
		return database.Library{}, true, ErrVirtualRemoteBook
	}
	return lib, true, nil
}

type virtualNotFoundErr interface {
	NotFound() bool
}

func normalizeVirtualPageError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sql.ErrNoRows
	}
	var nf virtualNotFoundErr
	if errors.As(err, &nf) && nf.NotFound() {
		return sql.ErrNoRows
	}
	return err
}

func (s *Service) listVirtualPages(ctx context.Context, lib database.Library, book database.Book) ([]PageEntry, error) {
	vp := s.virtualMediaProvider()
	if vp == nil {
		return nil, ErrVirtualRemoteBook
	}
	reportLoadProvider(ctx, lib.EffectiveProvider())
	reportLoadStage(ctx, "indexing", "正在获取远端书库页面目录…")
	metaPages, err := vp.ListVirtualPages(ctx, lib, book)
	if err != nil {
		return nil, normalizeVirtualPageError(err)
	}
	entries := make([]PageEntry, 0, len(metaPages))
	for i, p := range metaPages {
		num := p.Index
		if num <= 0 {
			num = i + 1
		}
		mimeType := strings.TrimSpace(p.MediaType)
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = fmt.Sprintf("%04d.jpg", num)
		}
		entries = append(entries, PageEntry{
			Number:   num,
			Name:     name,
			Format:   formatVirtual,
			MimeType: mimeType,
			Width:    p.Width,
			Height:   p.Height,
		})
	}
	return entries, nil
}

func (s *Service) readVirtualPage(ctx context.Context, lib database.Library, book database.Book, pageNumber int) (PageData, error) {
	vp := s.virtualMediaProvider()
	if vp == nil {
		return PageData{}, ErrVirtualRemoteBook
	}
	if pageNumber < 1 {
		return PageData{}, sql.ErrNoRows
	}
	totalPages := book.PageCount
	entry := PageEntry{
		Number:   pageNumber,
		Name:     fmt.Sprintf("%04d.jpg", pageNumber),
		Format:   formatVirtual,
		MimeType: "image/jpeg",
	}
	if totalPages <= 0 || pageNumber > totalPages {
		pages, err := s.listVirtualPages(ctx, lib, book)
		if err != nil {
			return PageData{}, err
		}
		totalPages = len(pages)
		if pageNumber > totalPages {
			return PageData{}, sql.ErrNoRows
		}
		entry = pages[pageNumber-1]
	}
	reportLoadProvider(ctx, lib.EffectiveProvider())
	reportLoadStage(ctx, "downloading", "正在从远端书库拉取页面图像…")
	content, err := vp.ReadVirtualPage(ctx, lib, book, pageNumber)
	if err != nil {
		return PageData{}, normalizeVirtualPageError(err)
	}
	if name := strings.TrimSpace(content.FileName); name != "" {
		entry.Name = name
	}
	if mimeType := strings.TrimSpace(content.MediaType); mimeType != "" {
		entry.MimeType = mimeType
	}
	entry.Format = formatVirtual
	entry.Number = pageNumber
	entry.UncompressedSize = uint64(len(content.Data))
	reportLoadBytes(ctx, int64(len(content.Data)), int64(len(content.Data)))
	return PageData{
		Entry:      entry,
		Data:       content.Data,
		TotalPages: totalPages,
	}, nil
}

func (s *Service) visitVirtualConversionPages(
	ctx context.Context,
	lib database.Library,
	book database.Book,
	beforePage func(context.Context) error,
	visit func(ConversionPage) error,
) error {
	pages, err := s.listVirtualPages(ctx, lib, book)
	if err != nil {
		return err
	}
	bookWithCount := book
	if len(pages) > 0 {
		bookWithCount.PageCount = len(pages)
	}
	for i := range pages {
		if beforePage != nil {
			if err := beforePage(ctx); err != nil {
				return err
			}
		}
		page, err := s.readVirtualPage(ctx, lib, bookWithCount, i+1)
		if err != nil {
			return err
		}
		if err := visit(ConversionPage{Data: page.Data}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// OpenVirtualBookStream opens a streaming download body for a virtual remote book
// (remote_ma pass-through or suwayomi on-the-fly store-mode CBZ).
func (s *Service) OpenVirtualBookStream(ctx context.Context, book database.Book) (VirtualBookStream, error) {
	lib, isVirtual, err := s.resolveVirtualLibrary(ctx, book)
	if err != nil {
		return VirtualBookStream{}, err
	}
	if !isVirtual {
		return VirtualBookStream{}, ErrUnsupportedProvider
	}
	vp := s.virtualMediaProvider()
	if vp == nil {
		return VirtualBookStream{}, ErrVirtualRemoteBook
	}
	stream, err := vp.OpenVirtualBookStream(ctx, lib, book)
	if err != nil {
		return VirtualBookStream{}, normalizeVirtualPageError(err)
	}
	return stream, nil
}
