package archive

// INVARIANT(§5.8)

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io"
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	pdfiumerrors "github.com/klippa-app/go-pdfium/errors"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

const pdfRenderVersion = "pdfium-jpeg-v1"

var (
	pdfCompilationCacheOnce sync.Once
	pdfCompilationCache     wazero.CompilationCache
	pdfInitMu               sync.Mutex
)

// sharedPDFCompilationCache returns a process-wide in-memory wazero
// CompilationCache shared across pdfRenderer instances so the embedded PDFium
// WASM module is compiled once per process. Individual pdfRenderer.close()
// calls must only close their own pool and never close this shared cache.
func sharedPDFCompilationCache() wazero.CompilationCache {
	pdfCompilationCacheOnce.Do(func() {
		pdfCompilationCache = wazero.NewCompilationCache()
	})
	return pdfCompilationCache
}

type pdfRenderer struct {
	ctx     context.Context
	cancel  context.CancelFunc
	once    sync.Once
	mu      sync.RWMutex
	pool    pdfium.Pool
	workers int
	err     error
}

func newPDFRenderer() *pdfRenderer {
	ctx, cancel := context.WithCancel(context.Background())
	return &pdfRenderer{ctx: ctx, cancel: cancel, workers: min(2, runtime.NumCPU())}
}

func (r *pdfRenderer) init() {
	initPool := func(config wazero.RuntimeConfig) (pdfium.Pool, error) {
		pdfInitMu.Lock()
		pool, err := webassembly.Init(webassembly.Config{
			MaxIdle: r.workers, MaxTotal: r.workers,
			FSConfig: wazero.NewFSConfig(), Stdout: io.Discard, Stderr: io.Discard,
			RuntimeConfig: config.
				WithCompilationCache(sharedPDFCompilationCache()).
				WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
				WithMemoryLimitPages(4096),
		})
		pdfInitMu.Unlock()
		if err != nil {
			return nil, err
		}
		// The pool initializes even if its first worker cannot instantiate.
		// Probe an instance here so the interpreter also covers that failure.
		probe, err := pool.GetInstanceWithContext(r.ctx)
		if err == nil {
			err = probe.Close()
		}
		if err != nil {
			_ = pool.Close()
			return nil, err
		}
		return pool, nil
	}
	r.pool, r.err = initPool(wazero.NewRuntimeConfig())
	if r.err != nil && r.ctx.Err() == nil {
		r.pool, r.err = initPool(wazero.NewRuntimeConfigInterpreter())
	}
}

func (r *pdfRenderer) close() {
	// Cancel Range reads and pending borrows, then wait for document cleanup
	// before closing the runtime that owns the PDFium handles.
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pool != nil {
		_ = r.pool.Close()
		r.pool = nil
	}
}

func (r *pdfRenderer) document(reader *pdfReader, use func(pdfium.Pdfium, references.FPDF_DOCUMENT) error) error {
	// The embedded wasm32 FPDF_FILEACCESS describes offsets with 32-bit unsigned longs.
	if reader.size <= 0 || reader.size > math.MaxUint32 {
		return ErrPageTooLarge
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if err := reader.ctx.Err(); err != nil {
		return err
	}
	r.once.Do(r.init)
	if r.err != nil {
		return fmt.Errorf("initialize PDFium WebAssembly: %w", r.err)
	}
	ctx, cancel := context.WithTimeout(reader.ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	instance, err := r.pool.GetInstanceWithContext(ctx)
	if err != nil {
		return err
	}
	defer instance.Close()
	// Each request owns a document and its ReaderAt. Both are closed before
	// returning the worker, so request-scoped Range readers are never retained.
	doc, err := instance.OpenDocument(&requests.OpenDocument{
		FileReader: io.NewSectionReader(reader, 0, reader.size), FileReaderSize: reader.size,
	})
	if err != nil {
		if reader.err != nil {
			return reader.err
		}
		if errors.Is(err, pdfiumerrors.ErrPassword) {
			return ErrEncryptedPDF
		}
		if err := reader.ctx.Err(); err != nil {
			return err
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("%w: PDFium open: %w", ErrInvalidPDF, err)
	}
	defer func() { _, _ = instance.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document}) }()
	err = use(instance, doc.Document)
	if reader.err != nil {
		return reader.err
	}
	if err != nil {
		if ctxErr := reader.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
	}
	return err
}

func (r *pdfRenderer) count(reader *pdfReader) (int, error) {
	var total int
	err := r.document(reader, func(instance pdfium.Pdfium, doc references.FPDF_DOCUMENT) error {
		var err error
		total, err = pdfiumPageCount(instance, doc)
		return err
	})
	return total, err
}

func pdfiumPageCount(instance pdfium.Pdfium, doc references.FPDF_DOCUMENT) (int, error) {
	result, err := instance.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc})
	if err != nil {
		return 0, fmt.Errorf("%w: PDFium page count: %w", ErrInvalidPDF, err)
	}
	total := result.PageCount
	if total < 0 || total > pdfMaxPages {
		return 0, ErrPageTooLarge
	}
	return total, nil
}

func (r *pdfRenderer) render(reader *pdfReader, number int) ([]byte, error) {
	var data []byte
	err := r.document(reader, func(instance pdfium.Pdfium, doc references.FPDF_DOCUMENT) error {
		return renderPDFPage(instance, doc, number, 2200, 170.0/72, func(img image.Image) error {
			var err error
			data, err = pdfJPEG(img, 88)
			return err
		})
	})
	return data, err
}

func renderPDFPage(instance pdfium.Pdfium, doc references.FPDF_DOCUMENT, number, maxEdge int, scale float64, use func(image.Image) error) error {
	page := requests.Page{ByIndex: &requests.PageByIndex{Document: doc, Index: number - 1}}
	size, err := instance.GetPageSize(&requests.GetPageSize{Page: page})
	if err != nil {
		return fmt.Errorf("%w: PDFium page size: %w", ErrInvalidPDF, err)
	}
	w, h, ok := pdfPixelSize(size.Width, size.Height, scale, maxEdge, 4_000_000)
	if !ok {
		return ErrInvalidPDF
	}
	rendered, err := instance.RenderPageInPixels(&requests.RenderPageInPixels{
		Page: page, Width: w, Height: h, RenderFlags: enums.FPDF_RENDER_FLAG_ANNOT,
	})
	if err != nil {
		return fmt.Errorf("%w: PDFium page render: %w", ErrInvalidPDF, err)
	}
	defer rendered.Cleanup()
	img := rendered.Result.RenderedImage
	if img == nil {
		return ErrInvalidPDF
	}
	if rendered.Result.HasTransparency {
		white := image.NewRGBA(img.Bounds())
		draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(white, white.Bounds(), img, img.Bounds().Min, draw.Over)
		img = white
	}
	return use(img)
}
