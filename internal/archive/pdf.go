package archive

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

func recordPDFDiagnosticError(ctx context.Context, bookID, stage, action string, pageNumber int, started time.Time, err error) {
	if err == nil || errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return
	}
	rec := diagnostics.Default()
	if rec == nil {
		return
	}
	meta := map[string]any{"format": formatPDF}
	if pageNumber > 0 {
		meta["pageNumber"] = pageNumber
	}
	rec.Record(diagnostics.Event{
		Level:         diagnostics.LevelError,
		Component:     "archive",
		Stage:         stage,
		Action:        action,
		Code:          diagnostics.ClassifyError(err),
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: bookID,
		Detail:        diagnostics.SanitizeText(err.Error()),
		Meta:          meta,
	})
}

type pdfService struct {
	store        *database.Store
	cache        *cache.Manager
	open         func(context.Context, database.Book) (ReaderAtCloser, int64, error)
	renderer     *pdfRenderer
	lifecycle    *serviceLifecycle
	indexFlights sharedFlightGroup
}

func newPDFPageEntry(number int) PageEntry {
	return PageEntry{
		Number: number, Name: fmt.Sprintf("page-%d.jpg", number), Format: formatPDF, MimeType: "image/jpeg",
		PDF: &pdfPageIndex{Version: pdfIndexVersion},
	}
}

func (s *pdfService) cachedIndex(ctx context.Context, book database.Book) ([]PageEntry, bool, error) {
	raw, ok, err := s.store.ArchiveIndexRawForVersion(ctx, book.ID, bookVersion(book))
	if err != nil || !ok {
		return nil, false, err
	}
	var pages []PageEntry
	if json.Unmarshal([]byte(raw), &pages) != nil || len(pages) == 0 || len(pages) > pdfMaxPages {
		return nil, false, nil
	}
	for i, page := range pages {
		if page.Format != formatPDF || page.Number != i+1 || page.PDF == nil || page.PDF.Version != pdfIndexVersion {
			return nil, false, nil
		}
	}
	return pages, true, nil
}

type pdfIndex struct {
	pages []PageEntry
	size  int64
}

func (s *pdfService) listPages(ctx context.Context, book database.Book) ([]PageEntry, error) {
	index, err := s.index(ctx, book)
	return index.pages, err
}

func (s *pdfService) index(ctx context.Context, book database.Book) (pdfIndex, error) {
	pages, ok, err := s.cachedIndex(ctx, book)
	if err != nil || ok {
		return pdfIndex{pages: pages, size: book.Size}, err
	}
	flightKey := fmt.Sprintf("%q:%q", book.ID, bookVersion(book))
	val, err := s.indexFlights.do(ctx, s.lifecycle, 2*time.Minute, flightKey, func(buildCtx context.Context) (any, error) {
		ctx, cancel := s.readContext(buildCtx)
		defer cancel()
		if pages, ok, err := s.cachedIndex(ctx, book); err != nil || ok {
			return pdfIndex{pages: pages, size: book.Size}, err
		}
		openStart := time.Now()
		source, size, err := s.open(ctx, book)
		if err != nil {
			recordPDFDiagnosticError(ctx, book.ID, "archive_index", "open_pdf", 0, openStart, err)
			return nil, err
		}
		defer source.Close()
		return s.buildAndStore(context.WithValue(ctx, sharedIndexKey{}, true), book, source, size)
	})
	if err := sharedIndexError(ctx, err); err != nil {
		return pdfIndex{}, err
	}
	if val == nil {
		return pdfIndex{}, context.Canceled
	}
	return val.(pdfIndex), nil
}

func (s *pdfService) readContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.renderer.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func (s *pdfService) buildAndStore(ctx context.Context, book database.Book, source ReaderAtCloser, size int64) (pdfIndex, error) {
	started := time.Now()
	reader := &pdfReader{ctx: ctx, source: source, size: size, remaining: pdfParseBudget}
	pages, err := s.buildIndex(reader)
	if err != nil {
		recordPDFDiagnosticError(ctx, book.ID, "archive_index", "index_pdf", 0, started, err)
		return pdfIndex{}, err
	}
	book.Size = size
	encoded, err := json.Marshal(pages)
	if err != nil {
		return pdfIndex{}, err
	}
	err = s.store.RecordArchiveIndexBuild(ctx, book.ID, bookVersion(book), string(encoded), len(pages), time.Since(started))
	if err := finishIndexWrite(ctx, err); err != nil {
		return pdfIndex{pages: pages, size: size}, err
	}
	reportLoadPagesFound(ctx, len(pages))
	return pdfIndex{pages: pages, size: size}, nil
}

func (s *pdfService) buildIndex(reader *pdfReader) ([]PageEntry, error) {
	doc, err := openPDF(reader)
	if reader.err != nil {
		return nil, reader.err
	}
	if err != nil {
		return nil, err
	}
	if doc.encrypted {
		total, err := s.renderer.count(reader)
		if err != nil {
			return nil, err
		}
		if total == 0 {
			return nil, ErrInvalidPDF
		}
		entries := make([]PageEntry, total)
		for i := range entries {
			entries[i] = newPDFPageEntry(i + 1)
		}
		return entries, nil
	}
	entries, err := doc.pageIndex()
	if reader.err != nil {
		return nil, reader.err
	}
	if err != nil {
		if isTransportOrContextError(err) || errors.Is(err, ErrPageTooLarge) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: page tree: %w", ErrInvalidPDF, err)
	}
	if len(entries) == 0 {
		return nil, ErrInvalidPDF
	}
	return entries, nil
}

func (s *pdfService) readPage(ctx context.Context, book database.Book, number int) (PageData, error) {
	if number < 1 {
		return PageData{}, sql.ErrNoRows
	}
	index, err := s.index(ctx, book)
	if err != nil {
		return PageData{}, err
	}
	if number > len(index.pages) {
		return PageData{}, sql.ErrNoRows
	}
	book.Size = index.size
	page := PageData{Entry: index.pages[number-1], TotalPages: len(index.pages)}
	key := pdfRenderKey(book, number)
	if s.cache != nil {
		data, ok, err := s.cache.Get(ctx, cache.TypePDFPage, key)
		if err != nil {
			return PageData{}, err
		}
		if ok {
			page.Data = data
			return page, nil
		}
	}
	ctx, cancel := s.readContext(ctx)
	defer cancel()
	openStart := time.Now()
	source, size, err := s.open(ctx, book)
	if err != nil {
		recordPDFDiagnosticError(ctx, book.ID, "page_read", "open_pdf", number, openStart, err)
		return PageData{}, err
	}
	defer source.Close()
	if book.Size != size {
		index, err = s.buildAndStore(ctx, book, source, size)
		if err != nil {
			return PageData{}, err
		}
		if number > len(index.pages) {
			return PageData{}, sql.ErrNoRows
		}
		book.Size = size
		key = pdfRenderKey(book, number)
		page = PageData{Entry: index.pages[number-1], TotalPages: len(index.pages)}
	}
	reader := &pdfReader{ctx: ctx, source: source, size: size, remaining: pdfParseBudget}
	if page.Entry.PDF.Object != 0 || page.Entry.PDF.Lazy {
		data, mimeType, err := fastPDFPage(reader, page.Entry.PDF, number)
		if err == nil {
			page.Data, page.Entry.MimeType = data, mimeType
			if mimeType == "image/png" {
				page.Entry.Name = fmt.Sprintf("page-%d.png", number)
			}
			return page, nil
		}
		if reader.err != nil && !errors.Is(reader.err, ErrPageTooLarge) {
			recordPDFDiagnosticError(ctx, book.ID, "page_read", "extract_pdf", number, openStart, reader.err)
			return PageData{}, reader.err
		}
		if isTransportOrContextError(err) {
			recordPDFDiagnosticError(ctx, book.ID, "page_read", "extract_pdf", number, openStart, err)
			return PageData{}, err
		}
		if errors.Is(err, ErrInvalidPDF) {
			recordPDFDiagnosticError(ctx, book.ID, "page_read", "extract_pdf", number, openStart, err)
			return PageData{}, err
		}
	}
	render := func(ctx context.Context) ([]byte, error) {
		renderStart := time.Now()
		reportLoadStage(ctx, "decompressing", "正在渲染 PDF 页面…")
		reader := &pdfReader{ctx: ctx, source: source, size: size, remaining: pdfParseBudget}
		data, rErr := s.renderer.render(reader, number)
		if rErr != nil {
			recordPDFDiagnosticError(ctx, book.ID, "page_read", "render_pdf", number, renderStart, rErr)
		}
		return data, rErr
	}
	if s.cache != nil {
		data, _, err := s.cache.GetOrLoad(ctx, cache.TypePDFPage, key, s.store.Int64Setting(ctx, "page_cache_max_bytes", 5<<30), render)
		page.Data = data
		return page, err
	}
	page.Data, err = render(ctx)
	return page, err
}

func pdfRenderKey(book database.Book, number int) string {
	return fmt.Sprintf("%s:%s:%s:%d", book.ID, pdfRenderVersion, bookVersion(book), number)
}

func fastPDFPage(reader *pdfReader, index *pdfPageIndex, number int) ([]byte, string, error) {
	doc, err := openPDF(reader)
	if err != nil {
		return nil, "", err
	}
	return extractPDFPage(doc, index, number)
}

func extractPDFPage(doc *pdfDocument, index *pdfPageIndex, number int) ([]byte, string, error) {
	reader := doc.reader
	if doc.encrypted {
		return nil, "", errPDFSyntax
	}
	if index.Lazy {
		resolved, err := doc.pageAt(number)
		if reader.err != nil {
			return nil, "", reader.err
		}
		if err != nil {
			return nil, "", err
		}
		index = &resolved
	}
	analysis, err := doc.analyzePage(index)
	if err != nil {
		return nil, "", err
	}
	return analysis.extract(index.Rotate)
}
