package archive

import (
	"context"
	"errors"
	"image"
	"math"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type skipPageCacheKey struct{}

func skipsPageCache(ctx context.Context) bool {
	return ctx.Value(skipPageCacheKey{}) == true
}

// ConversionPage carries either original encoded image data or an image
// rendered directly from PDF. Rendered is valid only during the visitor call.
type ConversionPage struct {
	Data     []byte
	Rendered image.Image
}

// VisitConversionPages streams a book for an explicit conversion. beforePage
// runs before any work on each page, including remote reads. Archive ranges
// can be reused, while decoded pages stay out of the online reading cache.
func (s *Service) VisitConversionPages(ctx context.Context, book database.Book, pdfMaxEdge int,
	beforePage func(context.Context) error, visit func(ConversionPage) error,
) error {
	ctx = withLogicalBookContext(ctx, book)
	ctx = context.WithValue(WithoutComicInfoCaching(ctx), skipPageCacheKey{}, true)
	candidates, _, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return err
	}
	for i, candidate := range candidates {
		var emitted bool
		if lib, isVirtual, vErr := s.resolveVirtualLibrary(ctx, candidate); isVirtual {
			if vErr != nil {
				err = vErr
			} else {
				err = s.visitVirtualConversionPages(ctx, lib, candidate, beforePage, func(page ConversionPage) error {
					emitted = true
					return visit(page)
				})
			}
		} else if vErr != nil {
			err = vErr
		} else if IsPDF(candidate.Name) {
			err = s.pdf.renderBatch(ctx, candidate, pdfMaxEdge, beforePage, func(page ConversionPage) error {
				emitted = true
				return visit(page)
			})
		} else {
			err = s.visitIndexedConversionPages(ctx, candidate, beforePage, func(page ConversionPage) error {
				emitted = true
				return visit(page)
			})
		}
		if err == nil || emitted || i == len(candidates)-1 || !shouldFallbackReplica(err) {
			return err
		}
	}
	return err
}

func (s *Service) visitIndexedConversionPages(ctx context.Context, book database.Book,
	beforePage func(context.Context) error, visit func(ConversionPage) error,
) error {
	pages, err := s.listPagesDirect(ctx, book)
	if err != nil {
		return err
	}
	book = s.refreshCalibratedBook(ctx, book)
	format := archiveFormat(book.Name)
	if len(pages) != 0 && pages[0].Format != "" {
		format = pages[0].Format
	}
	for i, entry := range pages {
		if err := beforePage(ctx); err != nil {
			return err
		}
		var page PageData
		switch format {
		case formatZIP:
			page, err = s.zip.readIndexedPage(ctx, book, entry, i+1, len(pages))
		case formatRAR:
			page, err = s.rar.readIndexedPage(ctx, book, entry, i+1, len(pages))
		case formatEPUB:
			page, err = s.epub.readIndexedPage(ctx, book, entry, i+1, len(pages))
		default:
			return ErrUnsupportedArchive
		}
		if err != nil {
			return err
		}
		if err := visit(ConversionPage{Data: page.Data}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// RenderPDFPages reuses the source and parsed cross-reference across pages. A zero
// maxEdge uses the reader's 170 DPI and 2200 pixel limit.
func (s *Service) RenderPDFPages(ctx context.Context, book database.Book, maxEdge int,
	beforePage func(context.Context) error, visit func(ConversionPage) error,
) error {
	ctx = withLogicalBookContext(ctx, book)
	candidates, _, err := s.resolveCandidates(ctx, book)
	if err != nil {
		return err
	}
	for i, candidate := range candidates {
		var started bool
		err = s.pdf.renderBatch(ctx, candidate, maxEdge, beforePage, func(page ConversionPage) error {
			started = true
			return visit(page)
		})
		if err == nil || started || i == len(candidates)-1 || !shouldFallbackReplica(err) {
			return err
		}
	}
	return err
}

func (s *pdfService) renderBatch(ctx context.Context, book database.Book, maxEdge int,
	beforePage func(context.Context) error, visit func(ConversionPage) error,
) error {
	ctx, cancel := s.readContext(ctx)
	defer cancel()
	source, size, err := s.open(ctx, book)
	if err != nil {
		return err
	}
	defer source.Close()
	reader := &pdfReader{ctx: ctx, source: source, size: size, remaining: pdfParseBudget}
	directReader := &pdfReader{ctx: ctx, source: source, size: size, remaining: pdfParseBudget}
	direct, _ := openPDF(directReader)
	if directReader.err != nil && !errors.Is(directReader.err, ErrPageTooLarge) {
		return directReader.err
	}
	scale := math.Inf(1)
	if maxEdge <= 0 {
		maxEdge, scale = 2200, 170.0/72
	}
	total, err := s.renderer.count(reader)
	if err != nil {
		return err
	}
	if total == 0 {
		return ErrInvalidPDF
	}
	for number := 1; number <= total; number++ {
		// A throttled conversion must release the worker between pages.
		if err := beforePage(ctx); err != nil {
			return err
		}
		reader.remaining, reader.calls = pdfParseBudget, 0
		if remote, ok := source.(*pdfRangeReader); ok {
			remote.remaining = 256 << 20
		}
		if direct != nil && !direct.encrypted {
			directReader.remaining, directReader.calls, directReader.err = pdfParseBudget, 0, nil
			data, _, err := extractPDFPage(direct, &pdfPageIndex{Lazy: true}, number)
			// The cross-reference remains useful across pages. Parsed
			// objects can include large page-specific resource dictionaries.
			clear(direct.objects)
			if directReader.err != nil && !errors.Is(directReader.err, ErrPageTooLarge) {
				return directReader.err
			}
			if err == nil {
				if err := visit(ConversionPage{Data: data}); err != nil {
					return err
				}
				continue
			}
		}
		if err := s.renderer.document(reader, func(instance pdfium.Pdfium, doc references.FPDF_DOCUMENT) error {
			return renderPDFPage(instance, doc, number, maxEdge, scale, func(img image.Image) error {
				return visit(ConversionPage{Rendered: img})
			})
		}); err != nil {
			return err
		}
	}
	return ctx.Err()
}
