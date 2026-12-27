package archive

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"log/slog"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/net/html"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	epubIndexSchemaVersion = 1

	epubTailReadBytes        int64 = 128 << 10
	epubMaxCDBytes           int64 = 16 << 20
	epubCoalesceGap          int64 = 64 << 10
	epubCoalesceMaxBatch     int64 = 1 << 20
	epubMaxDocBytes          int64 = 4 << 20
	epubMaxTotalWrapperBytes int64 = 32 << 20
	epubMaxWrapperCount            = 5000
	epubMaxCoverBytes        int64 = 32 << 20

	idpfFontObfuscationAlg  = "http://www.idpf.org/2008/embedding"
	adobeFontObfuscationAlg = "http://ns.adobe.com/pdf/enc#RC"
)

// IsEPUB reports whether name has an EPUB filename extension (including .kepub.epub).
func IsEPUB(name string) bool {
	return database.IsEPUBFileName(name)
}

// IsKEPUBFileName reports whether name has a Kobo KEPUB extension (.kepub.epub or .kepub).
func IsKEPUBFileName(name string) bool {
	return database.IsKEPUBFileName(name)
}

// StripArchiveExt removes the longest known archive suffix (prioritizing .kepub.epub).
func StripArchiveExt(name string) string {
	return database.StripArchiveExt(name)
}

// FileMediaType returns the download Content-Type for original archive file streaming.
func FileMediaType(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(lower, ".epub"):
		return "application/epub+zip"
	case strings.HasSuffix(lower, ".pdf"):
		return "application/pdf"
	case strings.HasSuffix(lower, ".cbz"):
		return "application/vnd.comicbook+zip"
	case strings.HasSuffix(lower, ".zip"):
		return "application/zip"
	case strings.HasSuffix(lower, ".cbr"):
		return "application/vnd.comicbook-rar"
	case strings.HasSuffix(lower, ".rar"):
		return "application/vnd.rar"
	default:
		return "application/octet-stream"
	}
}

// EPUBCoverSink caches out-of-spine or reflow EPUB cover images extracted during an authorized first open.
type EPUBCoverSink interface {
	NeedsEPUBCover(ctx context.Context, book database.Book) bool
	SaveEPUBCover(ctx context.Context, book database.Book, data []byte) error
}

type epubIndexRecord struct {
	SchemaVersion int         `json:"v"`
	Format        string      `json:"format"`
	Layout        string      `json:"layout"`
	Mode          string      `json:"mode"`
	ReadingDir    string      `json:"readingDir,omitempty"`
	CoverEntry    string      `json:"coverEntry,omitempty"`
	CoverIndex    int         `json:"coverIndex,omitempty"`
	Pages         []PageEntry `json:"pages,omitempty"`
}

type epubMetadata struct {
	Title            string
	SeriesTitle      string
	Creators         []string
	Publisher        string
	Description      string
	Language         string
	ReleaseDate      string
	ISBN             string
	ReadingDirection string // "rtl" | "ltr" | ""
}

func (m epubMetadata) hasAny() bool {
	return m.Title != "" || m.SeriesTitle != "" || len(m.Creators) > 0 ||
		m.Publisher != "" || m.Description != "" || m.Language != "" ||
		m.ReleaseDate != "" || m.ISBN != "" || m.ReadingDirection != ""
}

func (m epubMetadata) toScrapedMetadata() (database.BookScrapedMetadata, database.SeriesComicInfoBackfill) {
	var authors []database.Author
	seen := make(map[string]struct{}, len(m.Creators))
	for _, creator := range m.Creators {
		creator = strings.TrimSpace(creator)
		if creator == "" {
			continue
		}
		key := strings.ToLower(creator)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		authors = append(authors, database.Author{Name: creator, Role: "writer"})
	}
	book := database.BookScrapedMetadata{
		Title:       m.Title,
		Summary:     m.Description,
		ReleaseDate: m.ReleaseDate,
		ISBN:        m.ISBN,
		Authors:     authors,
	}
	var seriesDir string
	switch m.ReadingDirection {
	case "rtl":
		seriesDir = "RIGHT_TO_LEFT"
	case "ltr":
		seriesDir = "LEFT_TO_RIGHT"
	}
	series := database.SeriesComicInfoBackfill{
		Title:            m.SeriesTitle,
		Summary:          m.Description,
		Publisher:        m.Publisher,
		Language:         m.Language,
		ReleaseDate:      m.ReleaseDate,
		ReadingDirection: seriesDir,
		Authors:          authors,
	}
	return book, series
}

type epubDirectory struct {
	key                comicInfoKey
	reader             *zip.Reader
	source             *comicInfoZIPReader
	localHeaderOffsets []int64
	cdExtraLens        []uint16
	byPath             map[string]int
	byLowerPath        map[string]int
}

func (d epubDirectory) findEntry(entryPath string) (int, bool) {
	clean := normalizeEPUBPath(entryPath)
	if clean == "" {
		return -1, false
	}
	if idx, ok := d.byPath[clean]; ok {
		return idx, true
	}
	if idx, ok := d.byLowerPath[strings.ToLower(clean)]; ok {
		return idx, true
	}
	return -1, false
}

type epubService struct {
	store         *database.Store
	cache         *cache.Manager
	logger        *slog.Logger
	open          func(context.Context, database.Book) (ReaderAtCloser, int64, error)
	coverSinkMu   sync.RWMutex
	coverSink     EPUBCoverSink
	directoriesMu sync.Mutex
	directories   []epubDirectory
	lifecycle     *serviceLifecycle
	indexFlights  sharedFlightGroup
}

func (e *epubService) setCoverSink(sink EPUBCoverSink) {
	e.coverSinkMu.Lock()
	defer e.coverSinkMu.Unlock()
	e.coverSink = sink
}

func (e *epubService) getCoverSink() EPUBCoverSink {
	e.coverSinkMu.RLock()
	defer e.coverSinkMu.RUnlock()
	return e.coverSink
}

func (e *epubService) rememberDirectory(dir epubDirectory) {
	e.directoriesMu.Lock()
	defer e.directoriesMu.Unlock()
	for i, existing := range e.directories {
		if existing.key == dir.key {
			e.directories = slices.Delete(e.directories, i, i+1)
			break
		}
	}
	const maxDirectories = 8
	if len(e.directories) == maxDirectories {
		e.directories = slices.Delete(e.directories, 0, 1)
	}
	e.directories = append(e.directories, dir)
}

func (e *epubService) findDirectory(key comicInfoKey) (epubDirectory, bool) {
	e.directoriesMu.Lock()
	defer e.directoriesMu.Unlock()
	for _, dir := range e.directories {
		if dir.key == key {
			return dir, true
		}
	}
	return epubDirectory{}, false
}

func effectiveEPUBMode(books ...database.Book) string {
	for _, book := range books {
		if normalized, ok := database.NormalizeEPUBModeOverride(book.EPUBModeOverride); ok && normalized == database.EPUBModeForceImages {
			return database.EPUBModeForceImages
		}
	}
	return ""
}

func effectiveEPUBModeForContext(ctx context.Context, book database.Book) string {
	if logical, ok := logicalBookFromContext(ctx); ok && logical.ID != "" && logical.ID != book.ID {
		return effectiveEPUBMode(book, logical)
	}
	return effectiveEPUBMode(book)
}

func (e *epubService) cachedIndex(ctx context.Context, book database.Book) (epubIndexRecord, bool, error) {
	if e.store == nil {
		return epubIndexRecord{}, false, nil
	}
	version := bookVersion(book)
	raw, ok, err := e.store.ArchiveIndexRawForVersion(ctx, book.ID, version)
	if err != nil || !ok {
		return epubIndexRecord{}, false, err
	}
	var rec epubIndexRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return epubIndexRecord{}, false, nil
	}
	if rec.SchemaVersion != epubIndexSchemaVersion || rec.Format != formatEPUB {
		return epubIndexRecord{}, false, nil
	}
	if rec.Mode != effectiveEPUBModeForContext(ctx, book) {
		return epubIndexRecord{}, false, nil
	}
	switch rec.Layout {
	case database.EPUBLayoutComic, database.EPUBLayoutReflow, database.EPUBLayoutDRM:
		return rec, true, nil
	default:
		return epubIndexRecord{}, false, nil
	}
}

func (e *epubService) syncStateColumns(ctx context.Context, book database.Book, rec epubIndexRecord) {
	if e.store == nil {
		return
	}
	version := bookVersion(book)
	if book.EPUBLayout != rec.Layout || book.EPUBLayoutVersion != version || book.ReadingDirHint != rec.ReadingDir {
		_ = e.store.RecordBookEPUBState(ctx, book.ID, version, rec.Layout, rec.ReadingDir, rec.Mode)
	}
	if logical, ok := logicalBookFromContext(ctx); ok && logical.ID != "" && logical.ID != book.ID {
		logicalVer := bookVersion(logical)
		if logical.EPUBLayout != rec.Layout || logical.EPUBLayoutVersion != logicalVer || logical.ReadingDirHint != rec.ReadingDir {
			_ = e.store.RecordBookEPUBState(ctx, logical.ID, logicalVer, rec.Layout, rec.ReadingDir, rec.Mode)
		}
	}
}

func epubRecordResult(rec epubIndexRecord) ([]PageEntry, error) {
	switch rec.Layout {
	case database.EPUBLayoutComic:
		return rec.Pages, nil
	case database.EPUBLayoutDRM:
		return nil, ErrEPUBDRMUnsupported
	case database.EPUBLayoutReflow:
		return nil, ErrEPUBReflowUnsupported
	default:
		return nil, ErrInvalidEPUB
	}
}

func (e *epubService) listPages(ctx context.Context, book database.Book) ([]PageEntry, error) {
	if rec, ok, err := e.cachedIndex(ctx, book); err != nil {
		return nil, err
	} else if ok {
		e.syncStateColumns(ctx, book, rec)
		return epubRecordResult(rec)
	}

	logical, _ := logicalBookFromContext(ctx)
	mode := effectiveEPUBMode(book, logical)
	flightKey := fmt.Sprintf("%q:%q:%q:%q", book.ID, bookVersion(book), logical.ID, mode)

	type probeFlightResult struct {
		rec      epubIndexRecord
		meta     *epubMetadata
		takeHint sync.Once
	}
	rawRes, err := e.indexFlights.do(ctx, e.lifecycle, 2*time.Minute, flightKey, func(buildCtx context.Context) (any, error) {
		buildCtx = withLogicalBookContext(buildCtx, logical)
		buildCtx = context.WithValue(buildCtx, sharedIndexKey{}, true)
		rec, meta, err := e.probeAndPersist(buildCtx, book, logical)
		return &probeFlightResult{rec: rec, meta: meta}, err
	})
	if rawRes == nil {
		return nil, sharedIndexError(ctx, err)
	}
	val := rawRes.(*probeFlightResult)
	if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok && val != nil {
		val.takeHint.Do(func() {
			hint.format = formatEPUB
			if val.meta != nil && val.meta.hasAny() {
				hint.epubMeta = val.meta
			}
		})
	}
	if err != nil {
		return nil, sharedIndexError(ctx, err)
	}
	return epubRecordResult(val.rec)
}

func (e *epubService) probeAndPersist(
	ctx context.Context,
	book, logical database.Book,
) (epubIndexRecord, *epubMetadata, error) {
	started := time.Now()
	version := bookVersion(book)
	mode := effectiveEPUBMode(book, logical)

	readerAt, actualSize, err := e.open(ctx, book)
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
				Meta:          map[string]any{"format": formatEPUB},
			})
		}
		return epubIndexRecord{}, nil, err
	}
	defer readerAt.Close()
	if actualSize > 0 && (actualSize != book.Size || book.NeedSizeCalibration) {
		book.Size = actualSize
		book.NeedSizeCalibration = false
		version = bookVersion(book)
	}
	if logical.ID != "" && logical.ID != book.ID && (logical.Size <= 0 || logical.NeedSizeCalibration) {
		if e.store != nil {
			if refreshed, rErr := e.store.BookByIDAny(ctx, logical.ID); rErr == nil && refreshed.Size > 0 {
				logical = refreshed
			}
		}
		if logical.Size <= 0 && actualSize > 0 {
			logical.Size = actualSize
			logical.NeedSizeCalibration = false
		}
	}

	dir, err := loadEPUBDirectory(comicInfoKey{book.ID, version}, readerAt, actualSize)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			diagnostics.Default().Record(diagnostics.Event{
				Level:         diagnostics.LevelError,
				Component:     "archive",
				Stage:         "archive_index",
				Action:        "parse_epub",
				Code:          diagnostics.ClassifyError(err),
				DurationMs:    time.Since(started).Milliseconds(),
				CorrelationID: book.ID,
				Detail:        err.Error(),
				Meta:          map[string]any{"format": formatEPUB, "sizeBytes": actualSize},
			})
		}
		return epubIndexRecord{}, nil, err
	}

	e.rememberDirectory(dir)

	pkg, err := e.parsePackage(dir, readerAt, actualSize)
	if err != nil {
		if errors.Is(err, ErrEPUBDRMUnsupported) {
			rec := epubIndexRecord{
				SchemaVersion: epubIndexSchemaVersion,
				Format:        formatEPUB,
				Layout:        database.EPUBLayoutDRM,
				Mode:          mode,
			}
			_ = e.persistRecord(ctx, book, logical, version, rec, time.Since(started))
			return rec, nil, nil
		}
		return epubIndexRecord{}, nil, err
	}

	meta := pkg.metadata
	// Collect spine entries to inspect.
	type spineStep struct {
		isDirectImage bool
		imageIdx      int
		imagePath     string
		imageMime     string
		wrapperIdx    int
		wrapperPath   string
		prePaginated  bool
	}
	var steps []spineStep
	var wrapperIndices []int
	prePaginatedItems := 0

	for _, ref := range pkg.spine {
		if strings.EqualFold(strings.TrimSpace(ref.Linear), "no") {
			continue
		}
		item, ok := pkg.manifestByID[ref.IDRef]
		if !ok || item.Path == "" {
			continue
		}
		if hasSpaceToken(item.Properties, "nav") {
			continue
		}
		idx, exists := dir.findEntry(item.Path)
		if !exists {
			continue
		}
		if dir.reader.File[idx].Flags&1 != 0 {
			rec := epubIndexRecord{
				SchemaVersion: epubIndexSchemaVersion,
				Format:        formatEPUB,
				Layout:        database.EPUBLayoutDRM,
				Mode:          mode,
				ReadingDir:    pkg.readingDir,
			}
			_ = e.persistRecord(ctx, book, logical, version, rec, time.Since(started))
			return rec, &meta, nil
		}
		if mimeType := epubRasterMime(item.MediaType, item.Path); mimeType != "" {
			isPre := hasSpaceToken(ref.Properties, "rendition:layout-pre-paginated")
			if isPre {
				prePaginatedItems++
			}
			steps = append(steps, spineStep{
				isDirectImage: true,
				imageIdx:      idx,
				imagePath:     normalizeEPUBPath(dir.reader.File[idx].Name),
				imageMime:     mimeType,
				prePaginated:  isPre,
			})
			continue
		}
		if isEPUBWrapperDoc(item.MediaType, item.Path) {
			if len(wrapperIndices) >= epubMaxWrapperCount {
				return epubIndexRecord{}, nil, fmt.Errorf("%w: spine document count exceeds safety limit", ErrInvalidEPUB)
			}
			isPre := hasSpaceToken(ref.Properties, "rendition:layout-pre-paginated")
			if isPre {
				prePaginatedItems++
			}
			steps = append(steps, spineStep{
				wrapperIdx:   idx,
				wrapperPath:  item.Path,
				prePaginated: isPre,
			})
			wrapperIndices = append(wrapperIndices, idx)
		}
	}

	wrapperData, err := readEntriesCoalesced(dir, readerAt, actualSize, wrapperIndices, epubMaxDocBytes, epubMaxTotalWrapperBytes)
	if err != nil {
		if errors.Is(err, ErrEPUBDRMUnsupported) {
			rec := epubIndexRecord{
				SchemaVersion: epubIndexSchemaVersion,
				Format:        formatEPUB,
				Layout:        database.EPUBLayoutDRM,
				Mode:          mode,
				ReadingDir:    pkg.readingDir,
			}
			_ = e.persistRecord(ctx, book, logical, version, rec, time.Since(started))
			return rec, &meta, nil
		}
		return epubIndexRecord{}, nil, err
	}

	var (
		spinePages     []PageEntry
		imgSpineItems  int
		longTextItems  int
		totalTextRunes int
	)

	makePageEntry := func(entryIdx int, entryPath, mimeType string) (PageEntry, error) {
		file := dir.reader.File[entryIdx]
		if file.Flags&1 != 0 {
			return PageEntry{}, ErrEPUBDRMUnsupported
		}
		return PageEntry{
			Name:             entryPath,
			Format:           formatEPUB,
			ArchiveIndex:     entryIdx + 1,
			CompressedSize:   file.CompressedSize64,
			UncompressedSize: file.UncompressedSize64,
			Method:           file.Method,
			MimeType:         mimeType,
			CRC32:            file.CRC32,
		}, nil
	}

	for _, step := range steps {
		if step.isDirectImage {
			pe, pErr := makePageEntry(step.imageIdx, step.imagePath, step.imageMime)
			if pErr != nil {
				if errors.Is(pErr, ErrEPUBDRMUnsupported) {
					rec := epubIndexRecord{
						SchemaVersion: epubIndexSchemaVersion,
						Format:        formatEPUB,
						Layout:        database.EPUBLayoutDRM,
						Mode:          mode,
						ReadingDir:    pkg.readingDir,
					}
					_ = e.persistRecord(ctx, book, logical, version, rec, time.Since(started))
					return rec, &meta, nil
				}
				return epubIndexRecord{}, nil, pErr
			}
			spinePages = append(spinePages, pe)
			imgSpineItems++
			continue
		}
		rawDoc, ok := wrapperData[step.wrapperIdx]
		if !ok {
			continue
		}
		images, textRunes := extractEPUBWrapperMedia(rawDoc, step.wrapperPath, dir, pkg.manifestByPath)
		totalTextRunes += textRunes
		if len(images) > 0 {
			imgSpineItems++
			for _, img := range images {
				pe, pErr := makePageEntry(img.idx, img.path, img.mime)
				if pErr != nil {
					if errors.Is(pErr, ErrEPUBDRMUnsupported) {
						rec := epubIndexRecord{
							SchemaVersion: epubIndexSchemaVersion,
							Format:        formatEPUB,
							Layout:        database.EPUBLayoutDRM,
							Mode:          mode,
							ReadingDir:    pkg.readingDir,
						}
						_ = e.persistRecord(ctx, book, logical, version, rec, time.Since(started))
						return rec, &meta, nil
					}
					return epubIndexRecord{}, nil, pErr
				}
				spinePages = append(spinePages, pe)
			}
		}
		if textRunes >= 300 || (len(images) == 0 && textRunes >= 100) {
			longTextItems++
		}
	}

	// Resolve optional OPF cover-image entry.
	var (
		coverIdx   int = -1
		coverPath  string
		coverMime  string
		coverValid bool
	)
	if pkg.coverPath != "" {
		if idx, exists := dir.findEntry(pkg.coverPath); exists {
			if m := epubRasterMime(pkg.coverMediaType, pkg.coverPath); m != "" && dir.reader.File[idx].Flags&1 == 0 {
				coverIdx = idx
				coverPath = normalizeEPUBPath(dir.reader.File[idx].Name)
				coverMime = m
				coverValid = true
			}
		}
	}

	// Determine fixed-layout signal (OPF meta OR majority of spine items).
	fixedLayout := pkg.fixedLayout || (len(steps) > 0 && prePaginatedItems*2 >= len(steps))

	// Apply explainable 3-branch classifier (8A).
	var (
		layout     string
		finalPages []PageEntry
	)
	switch {
	case mode == database.EPUBModeForceImages:
		if len(spinePages) > 0 {
			layout = database.EPUBLayoutComic
			finalPages = spinePages
		} else if coverValid {
			if pe, pErr := makePageEntry(coverIdx, coverPath, coverMime); pErr == nil {
				layout = database.EPUBLayoutComic
				finalPages = []PageEntry{pe}
			} else {
				layout = database.EPUBLayoutReflow
			}
		} else {
			layout = database.EPUBLayoutReflow
		}
	case fixedLayout && len(spinePages) > 0:
		layout = database.EPUBLayoutComic
		finalPages = spinePages
	default:
		imgPages := len(spinePages)
		switch {
		case imgPages == 0:
			layout = database.EPUBLayoutReflow
		case totalTextRunes >= 1500 && (longTextItems >= 2 || totalTextRunes >= imgPages*250):
			layout = database.EPUBLayoutReflow
		default:
			layout = database.EPUBLayoutComic
			finalPages = spinePages
		}
	}
	_ = imgSpineItems

	for i := range finalPages {
		finalPages[i].Number = i + 1
	}

	rec := epubIndexRecord{
		SchemaVersion: epubIndexSchemaVersion,
		Format:        formatEPUB,
		Layout:        layout,
		Mode:          mode,
		ReadingDir:    pkg.readingDir,
		Pages:         finalPages,
	}
	if coverValid {
		rec.CoverEntry = coverPath
		rec.CoverIndex = coverIdx + 1
	}

	// Extract & cache out-of-spine or reflow cover-image without duplicating page 1.
	if coverValid {
		coverIsPageOne := layout == database.EPUBLayoutComic && len(finalPages) > 0 &&
			sameEPUBPath(finalPages[0].Name, coverPath)
		if !coverIsPageOne {
			e.maybeCacheCover(ctx, book, logical, dir, readerAt, actualSize, coverIdx)
		}
	}

	if err := e.persistRecord(ctx, book, logical, version, rec, time.Since(started)); err != nil {
		return rec, &meta, err
	}

	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:         diagnostics.LevelDebug,
		Component:     "archive",
		Stage:         "archive_index",
		Action:        "parse_epub",
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: book.ID,
		Meta: map[string]any{
			"format":     formatEPUB,
			"layout":     layout,
			"pages":      len(finalPages),
			"readingDir": pkg.readingDir,
		},
	})
	if e.logger != nil {
		e.logger.Info("epub index parsed", "book", book.ID, "layout", layout, "pages", len(finalPages), "readingDir", pkg.readingDir)
	}
	return rec, &meta, nil
}

func (e *epubService) maybeCacheCover(
	ctx context.Context,
	book, logical database.Book,
	dir epubDirectory,
	readerAt io.ReaderAt,
	archiveSize int64,
	coverIdx int,
) {
	sink := e.getCoverSink()
	if sink == nil || coverIdx < 0 || coverIdx >= len(dir.reader.File) {
		return
	}
	var targets []database.Book
	if sink.NeedsEPUBCover(ctx, book) {
		targets = append(targets, book)
	}
	if logical.ID != "" && logical.ID != book.ID && sink.NeedsEPUBCover(ctx, logical) {
		targets = append(targets, logical)
	}
	if len(targets) == 0 {
		return
	}
	files, err := readEntriesCoalesced(dir, readerAt, archiveSize, []int{coverIdx}, epubMaxCoverBytes, epubMaxCoverBytes)
	if err != nil {
		return
	}
	coverBytes := files[coverIdx]
	if len(coverBytes) == 0 {
		return
	}
	for _, target := range targets {
		_ = sink.SaveEPUBCover(ctx, target, coverBytes)
	}
}

func (e *epubService) persistRecord(
	ctx context.Context,
	book, logical database.Book,
	version string,
	rec epubIndexRecord,
	duration time.Duration,
) error {
	if e.store == nil {
		return nil
	}
	encoded, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	pageCount := 0
	if rec.Layout == database.EPUBLayoutComic {
		pageCount = len(rec.Pages)
	}
	written, err := e.store.RecordEPUBArchiveIndexBuild(ctx, book.ID, version, string(encoded), pageCount, duration, rec.Mode)
	writeErr := finishIndexWrite(ctx, err)
	if err == nil && written {
		_ = e.store.RecordBookEPUBState(ctx, book.ID, version, rec.Layout, rec.ReadingDir, rec.Mode)
	}
	if logical.ID != "" && logical.ID != book.ID {
		_ = e.store.RecordBookEPUBState(ctx, logical.ID, bookVersion(logical), rec.Layout, rec.ReadingDir, rec.Mode)
	}
	return writeErr
}

// readMetadata reads only container.xml + encryption.xml + OPF metadata (never spine XHTMLs). INVARIANT(§5.1)
func (e *epubService) readMetadata(ctx context.Context, book database.Book) (epubMetadata, error) {
	readerAt, actualSize, err := e.open(ctx, book)
	if err != nil {
		return epubMetadata{}, err
	}
	defer readerAt.Close()
	if actualSize > 0 && actualSize != book.Size {
		book.Size = actualSize
	}

	key := comicInfoKey{book.ID, bookVersion(book)}
	dir, ok := e.findDirectory(key)
	if !ok {
		dir, err = loadEPUBDirectory(key, readerAt, actualSize)
		if err != nil {
			return epubMetadata{}, err
		}
		e.rememberDirectory(dir)
	}
	pkg, err := e.parsePackage(dir, readerAt, actualSize)
	if err != nil {
		return epubMetadata{}, err
	}
	return pkg.metadata, nil
}

// readCoverImage reads the OPF cover-image bytes for explicit batch thumbnail maintenance (e.g. reflow EPUBs).
func (e *epubService) readCoverImage(ctx context.Context, book database.Book) ([]byte, error) {
	readerAt, actualSize, err := e.open(ctx, book)
	if err != nil {
		return nil, err
	}
	defer readerAt.Close()
	if actualSize > 0 && actualSize != book.Size {
		book.Size = actualSize
	}

	key := comicInfoKey{book.ID, bookVersion(book)}
	dir, ok := e.findDirectory(key)
	if !ok {
		dir, err = loadEPUBDirectory(key, readerAt, actualSize)
		if err != nil {
			return nil, err
		}
		e.rememberDirectory(dir)
	}

	coverIdx := -1
	if rec, cached, _ := e.cachedIndex(ctx, book); cached {
		if rec.Layout == database.EPUBLayoutDRM {
			return nil, ErrEPUBDRMUnsupported
		}
		if rec.CoverIndex >= 1 && rec.CoverIndex <= len(dir.reader.File) {
			coverIdx = rec.CoverIndex - 1
		} else if rec.CoverEntry != "" {
			if idx, found := dir.findEntry(rec.CoverEntry); found {
				coverIdx = idx
			}
		}
	} else {
		pkg, err := e.parsePackage(dir, readerAt, actualSize)
		if err != nil {
			return nil, err
		}
		if pkg.coverPath != "" {
			if idx, found := dir.findEntry(pkg.coverPath); found {
				if epubRasterMime(pkg.coverMediaType, pkg.coverPath) != "" {
					coverIdx = idx
				}
			}
		}
	}
	if coverIdx < 0 {
		return nil, sql.ErrNoRows
	}
	files, err := readEntriesCoalesced(dir, readerAt, actualSize, []int{coverIdx}, epubMaxCoverBytes, epubMaxCoverBytes)
	if err != nil {
		return nil, err
	}
	data := files[coverIdx]
	if len(data) == 0 {
		return nil, sql.ErrNoRows
	}
	return data, nil
}

func (e *epubService) readIndexedPage(
	ctx context.Context,
	book database.Book,
	entry PageEntry,
	pageNumber, total int,
) (PageData, error) {
	maxPageSize := int64(100 << 20)
	if e.store != nil {
		maxPageSize = e.store.Int64Setting(ctx, "max_page_size", 100<<20)
	}
	if maxPageSize <= 0 {
		maxPageSize = 100 << 20
	}
	loader := func(loadCtx context.Context) ([]byte, error) {
		if entry.CompressedSize > uint64(maxPageSize) || entry.UncompressedSize > uint64(maxPageSize) ||
			entry.CompressedSize > math.MaxInt {
			return nil, ErrPageTooLarge
		}
		readerAt, size, err := e.open(loadCtx, book)
		if err != nil {
			return nil, err
		}
		defer readerAt.Close()
		if size > 0 && size != book.Size {
			book.Size = size
		}

		key := comicInfoKey{book.ID, bookVersion(book)}
		dir, ok := e.findDirectory(key)
		if !ok {
			dir, err = loadEPUBDirectory(key, readerAt, size)
			if err != nil {
				return nil, err
			}
			e.rememberDirectory(dir)
		}
		if entry.ArchiveIndex < 1 || entry.ArchiveIndex > len(dir.reader.File) {
			return nil, ErrInvalidEPUB
		}
		idx := entry.ArchiveIndex - 1
		file := dir.reader.File[idx]
		if !sameEPUBPath(file.Name, entry.Name) ||
			file.CompressedSize64 != entry.CompressedSize ||
			file.UncompressedSize64 != entry.UncompressedSize ||
			file.CRC32 != entry.CRC32 {
			return nil, ErrInvalidEPUB
		}
		if file.Flags&1 != 0 {
			return nil, ErrEPUBDRMUnsupported
		}

		var offset int64
		if len(dir.localHeaderOffsets) == len(dir.reader.File) && dir.localHeaderOffsets[idx] >= 0 {
			lhOff := dir.localHeaderOffsets[idx]
			var lfh [30]byte
			if err := readFullAt(readerAt, lfh[:], lhOff); err != nil {
				return nil, err
			}
			if binary.LittleEndian.Uint32(lfh[0:4]) != 0x04034b50 {
				return nil, ErrInvalidEPUB
			}
			fnameLen := int64(binary.LittleEndian.Uint16(lfh[26:28]))
			extraLen := int64(binary.LittleEndian.Uint16(lfh[28:30]))
			offset = lhOff + 30 + fnameLen + extraLen
		} else {
			offset, err = dir.source.dataOffset(file, readerAt)
			if err != nil {
				if isTransportOrContextError(err) {
					return nil, err
				}
				return nil, fmt.Errorf("%w: data offset for %s: %v", ErrInvalidEPUB, entry.Name, err)
			}
		}
		if offset < 0 || offset > size || entry.CompressedSize > uint64(size-offset) {
			return nil, fmt.Errorf("%w: entry data outside archive bounds", ErrInvalidEPUB)
		}
		compressed := make([]byte, int(entry.CompressedSize))
		reportLoadBytes(loadCtx, 0, int64(entry.CompressedSize))
		if err := readFullAt(readerAt, compressed, offset); err != nil {
			return nil, err
		}
		reportLoadStage(loadCtx, "decompressing", "正在解压页面图像…")
		return decodeEPUBEntryBytes(compressed, file, maxPageSize)
	}

	if skipsPageCache(ctx) || e.cache == nil {
		data, err := loader(ctx)
		return PageData{Entry: entry, Data: data, TotalPages: total}, err
	}
	pageKey := fmt.Sprintf("%s:%s:epub:%s:%d", book.ID, bookVersion(book), effectiveEPUBModeForContext(ctx, book), pageNumber)
	if entry.Method == zip.Deflate {
		maxCacheBytes := int64(5 << 30)
		if e.store != nil {
			maxCacheBytes = e.store.Int64Setting(ctx, "page_cache_max_bytes", 5<<30)
		}
		data, _, err := e.cache.GetOrLoad(ctx, cache.TypePage, pageKey, maxCacheBytes, loader)
		return PageData{Entry: entry, Data: data, TotalPages: total}, err
	}
	data, err := loader(ctx)
	return PageData{Entry: entry, Data: data, TotalPages: total}, err
}

// --- Central Directory & Coalesced Batch Reading ---

type tailBufferedReaderAt struct {
	base     io.ReaderAt
	bufStart int64
	buf      []byte
}

func (r *tailBufferedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	bufEnd := r.bufStart + int64(len(r.buf))
	if off >= r.bufStart && off <= bufEnd && int64(len(p)) <= bufEnd-off {
		n := copy(p, r.buf[off-r.bufStart:])
		return n, nil
	}
	return r.base.ReadAt(p, off)
}

func readFullAt(r io.ReaderAt, p []byte, off int64) error {
	if len(p) == 0 {
		return nil
	}
	n, err := r.ReadAt(p, off)
	if n == len(p) && (err == nil || errors.Is(err, io.EOF)) {
		return nil
	}
	if err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func loadEPUBDirectory(key comicInfoKey, source io.ReaderAt, size int64) (epubDirectory, error) {
	if size < 22 {
		return epubDirectory{}, ErrInvalidEPUB
	}
	tracker := &trackingReaderAt{base: source}
	tailLen := min(epubTailReadBytes, size)
	tailStart := size - tailLen
	tailBuf := make([]byte, tailLen)
	if err := readFullAt(tracker, tailBuf, tailStart); err != nil {
		if isTransportOrContextError(err) {
			return epubDirectory{}, err
		}
		if tErr := tracker.transportErr(); tErr != nil {
			return epubDirectory{}, tErr
		}
		return epubDirectory{}, fmt.Errorf("%w: read tail: %v", ErrInvalidEPUB, err)
	}

	bufReader := &tailBufferedReaderAt{base: tracker, bufStart: tailStart, buf: tailBuf}

	eocdRel := findEOCD(tailBuf)
	if eocdRel < 0 {
		return epubDirectory{}, fmt.Errorf("%w: missing ZIP end-of-central-directory", ErrInvalidEPUB)
	}
	eocdAbs := tailStart + int64(eocdRel)
	eocd := tailBuf[eocdRel:]

	cdRecords := uint64(binary.LittleEndian.Uint16(eocd[10:12]))
	cdSize := uint64(binary.LittleEndian.Uint32(eocd[12:16]))
	cdOffset := uint64(binary.LittleEndian.Uint32(eocd[16:20]))

	// Check ZIP64 EOCD Locator immediately preceding EOCD.
	if eocdRel >= 20 && binary.LittleEndian.Uint32(tailBuf[eocdRel-20:eocdRel-16]) == 0x07064b50 {
		z64OffU := binary.LittleEndian.Uint64(tailBuf[eocdRel-12 : eocdRel-4])
		if z64OffU <= uint64(size) && size-int64(z64OffU) >= 56 {
			z64Off := int64(z64OffU)
			var z64 [56]byte
			if err := readFullAt(bufReader, z64[:], z64Off); err != nil {
				if isTransportOrContextError(err) {
					return epubDirectory{}, err
				}
			} else if binary.LittleEndian.Uint32(z64[0:4]) == 0x06064b50 {
				cdRecords = binary.LittleEndian.Uint64(z64[32:40])
				cdSize = binary.LittleEndian.Uint64(z64[40:48])
				cdOffset = binary.LittleEndian.Uint64(z64[48:56])
				eocdAbs = z64Off
			}
		}
	}

	if cdSize > uint64(epubMaxCDBytes) || int64(cdSize) > size {
		return epubDirectory{}, fmt.Errorf("%w: central directory too large", ErrInvalidEPUB)
	}
	if cdOffset > uint64(size) {
		return epubDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidEPUB)
	}

	// Account for prepended data (matching archive/zip baseOffset calculation).
	cdSizeI := int64(cdSize)
	actualCDStart := int64(cdOffset)
	var baseOffset int64
	if eocdAbs >= cdSizeI && eocdAbs-cdSizeI > actualCDStart {
		baseOffset = (eocdAbs - cdSizeI) - actualCDStart
		actualCDStart = eocdAbs - cdSizeI
	}
	if actualCDStart < 0 || actualCDStart > size-cdSizeI {
		return epubDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidEPUB)
	}

	// Ensure the entire Central Directory is buffered in memory so zip.NewReader and our CD parser do 0 extra reads.
	if actualCDStart < bufReader.bufStart {
		missing := bufReader.bufStart - actualCDStart
		if missing > epubMaxCDBytes {
			return epubDirectory{}, fmt.Errorf("%w: central directory span too large", ErrInvalidEPUB)
		}
		combined := make([]byte, missing+int64(len(bufReader.buf)))
		if err := readFullAt(tracker, combined[:missing], actualCDStart); err != nil {
			if isTransportOrContextError(err) {
				return epubDirectory{}, err
			}
			if tErr := tracker.transportErr(); tErr != nil {
				return epubDirectory{}, tErr
			}
			return epubDirectory{}, fmt.Errorf("%w: read central directory: %v", ErrInvalidEPUB, err)
		}
		copy(combined[missing:], bufReader.buf)
		bufReader.bufStart = actualCDStart
		bufReader.buf = combined
	}

	wrapped := &comicInfoZIPReader{ReaderAt: bufReader}
	reader, err := zip.NewReader(wrapped, size)
	wrapped.ReaderAt = nil
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		if isTransportOrContextError(err) {
			return epubDirectory{}, err
		}
		if tErr := tracker.transportErr(); tErr != nil {
			return epubDirectory{}, tErr
		}
		return epubDirectory{}, fmt.Errorf("%w: %v", ErrInvalidEPUB, err)
	}

	cdRel := actualCDStart - bufReader.bufStart
	if cdRel < 0 || cdSizeI > int64(len(bufReader.buf))-cdRel {
		return epubDirectory{}, fmt.Errorf("%w: central directory out of bounds", ErrInvalidEPUB)
	}
	cdBytes := bufReader.buf[cdRel : cdRel+cdSizeI]
	offsets, extraLens := parseCDLocalOffsets(cdBytes, len(reader.File), cdRecords, baseOffset)
	if len(offsets) == len(reader.File) {
		localOffsets := make(map[*zip.File]int64, len(reader.File))
		for i, f := range reader.File {
			if offsets[i] >= 0 {
				localOffsets[f] = offsets[i]
			}
		}
		wrapped.localOffsets = localOffsets
	}

	byPath := make(map[string]int, len(reader.File))
	byLower := make(map[string]int, len(reader.File))
	for i, f := range reader.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := normalizeEPUBPath(f.Name)
		if clean == "" {
			continue
		}
		if _, exists := byPath[clean]; !exists {
			byPath[clean] = i
		}
		low := strings.ToLower(clean)
		if _, exists := byLower[low]; !exists {
			byLower[low] = i
		}
	}

	return epubDirectory{
		key:                key,
		reader:             reader,
		source:             wrapped,
		localHeaderOffsets: offsets,
		cdExtraLens:        extraLens,
		byPath:             byPath,
		byLowerPath:        byLower,
	}, nil
}

func findEOCD(buf []byte) int {
	// Search backwards for 0x06054b50 where comment length matches remaining bytes.
	for i := len(buf) - 22; i >= 0; i-- {
		if buf[i] == 0x50 && buf[i+1] == 0x4b && buf[i+2] == 0x05 && buf[i+3] == 0x06 {
			commentLen := int(binary.LittleEndian.Uint16(buf[i+20 : i+22]))
			if i+22+commentLen == len(buf) {
				return i
			}
		}
	}
	return -1
}

func parseCDLocalOffsets(cd []byte, expected int, _ uint64, baseOffset int64) ([]int64, []uint16) {
	offsets := make([]int64, 0, expected)
	extraLens := make([]uint16, 0, expected)
	pos := 0
	for pos+46 <= len(cd) && len(offsets) < expected {
		if binary.LittleEndian.Uint32(cd[pos:pos+4]) != 0x02014b50 {
			return nil, nil
		}
		compSize32 := binary.LittleEndian.Uint32(cd[pos+20 : pos+24])
		uncompSize32 := binary.LittleEndian.Uint32(cd[pos+24 : pos+28])
		fnameLen := int(binary.LittleEndian.Uint16(cd[pos+28 : pos+30]))
		extraLen := binary.LittleEndian.Uint16(cd[pos+30 : pos+32])
		commentLen := int(binary.LittleEndian.Uint16(cd[pos+32 : pos+34]))
		localOff32 := binary.LittleEndian.Uint32(cd[pos+42 : pos+46])

		nextPos := pos + 46 + fnameLen + int(extraLen) + commentLen
		if nextPos > len(cd) {
			return nil, nil
		}
		localOff := int64(localOff32)
		if localOff32 == 0xFFFFFFFF {
			extra := cd[pos+46+fnameLen : pos+46+fnameLen+int(extraLen)]
			if z64Off, ok := parseZIP64ExtraLocalOffset(extra, uncompSize32 == 0xFFFFFFFF, compSize32 == 0xFFFFFFFF); ok {
				localOff = z64Off
			} else {
				localOff = -1
			}
		}
		if localOff >= 0 && baseOffset >= 0 && localOff <= math.MaxInt64-baseOffset {
			localOff += baseOffset
		} else {
			localOff = -1
		}
		offsets = append(offsets, localOff)
		extraLens = append(extraLens, extraLen)
		pos = nextPos
	}
	if len(offsets) != expected {
		return nil, nil
	}
	return offsets, extraLens
}

func parseZIP64ExtraLocalOffset(extra []byte, needUncomp, needComp bool) (int64, bool) {
	pos := 0
	for pos+4 <= len(extra) {
		tag := binary.LittleEndian.Uint16(extra[pos : pos+2])
		size := int(binary.LittleEndian.Uint16(extra[pos+2 : pos+4]))
		pos += 4
		if pos+size > len(extra) {
			return 0, false
		}
		if tag == 0x0001 {
			sub := extra[pos : pos+size]
			off := 0
			if needUncomp {
				off += 8
			}
			if needComp {
				off += 8
			}
			if off+8 <= len(sub) {
				return int64(binary.LittleEndian.Uint64(sub[off : off+8])), true
			}
			return 0, false
		}
		pos += size
	}
	return 0, false
}

func readEntriesCoalesced(
	dir epubDirectory,
	readerAt io.ReaderAt,
	archiveSize int64,
	indices []int,
	maxPerEntry, maxTotalBytes int64,
) (map[int][]byte, error) {
	docs, _, err := readEntriesCoalescedOptional(dir, readerAt, archiveSize, indices, nil, maxPerEntry, maxTotalBytes)
	return docs, err
}

func epubEntryExceedsBudget(f *zip.File, maxPerEntry int64, totalUncomp, totalComp, maxTotalUncomp, maxTotalComp uint64) bool {
	if f.UncompressedSize64 > uint64(maxPerEntry) || f.CompressedSize64 > uint64(maxPerEntry)*2+1024 {
		return true
	}
	return totalUncomp+f.UncompressedSize64 > maxTotalUncomp || totalComp+f.CompressedSize64 > maxTotalComp
}

func readEntriesCoalescedOptional(
	dir epubDirectory,
	readerAt io.ReaderAt,
	archiveSize int64,
	required, optional []int,
	maxPerEntry, maxTotalBytes int64,
) (map[int][]byte, map[int]error, error) {
	result := make(map[int][]byte, len(required)+len(optional))
	optErrs := make(map[int]error)
	if len(required) == 0 && len(optional) == 0 {
		return result, optErrs, nil
	}
	type reqEntry struct {
		idx      int
		file     *zip.File
		lhOff    int64
		estEnd   int64
		optional bool
	}
	seen := make(map[int]struct{}, len(required)+len(optional))
	reqs := make([]reqEntry, 0, len(required)+len(optional))
	var totalUncomp, totalComp uint64
	maxTotalComp := uint64(maxTotalBytes)*2 + 4096
	canCoalesce := len(dir.localHeaderOffsets) == len(dir.reader.File)

	appendIndices := func(indices []int, isOptional bool) error {
		for _, idx := range indices {
			if idx < 0 || idx >= len(dir.reader.File) {
				continue
			}
			if _, dup := seen[idx]; dup {
				continue
			}
			f := dir.reader.File[idx]
			if f.Flags&1 != 0 {
				if isOptional {
					continue
				}
				return ErrEPUBDRMUnsupported
			}
			if isOptional && f.Method != zip.Store && f.Method != zip.Deflate {
				continue
			}
			if epubEntryExceedsBudget(f, maxPerEntry, totalUncomp, totalComp, uint64(maxTotalBytes), maxTotalComp) {
				if isOptional {
					continue
				}
				return ErrPageTooLarge
			}
			lhOff := int64(-1)
			estEnd := int64(0)
			if canCoalesce {
				lhOff = dir.localHeaderOffsets[idx]
				if lhOff < 0 || lhOff > archiveSize || archiveSize-lhOff < 30 {
					if isOptional {
						continue
					}
					canCoalesce = false
				} else {
					extraPad := max(int64(dir.cdExtraLens[idx]), 64)
					estSpan := 30 + int64(len(f.Name)) + extraPad + int64(f.CompressedSize64)
					if estSpan < 0 || estSpan > archiveSize-lhOff {
						estEnd = archiveSize
					} else {
						estEnd = lhOff + estSpan
					}
				}
			}
			seen[idx] = struct{}{}
			totalUncomp += f.UncompressedSize64
			totalComp += f.CompressedSize64
			reqs = append(reqs, reqEntry{idx: idx, file: f, lhOff: lhOff, estEnd: estEnd, optional: isOptional})
		}
		return nil
	}
	if err := appendIndices(required, false); err != nil {
		return nil, nil, err
	}
	if err := appendIndices(optional, true); err != nil {
		return nil, nil, err
	}
	if len(reqs) == 0 {
		return result, optErrs, nil
	}

	if !canCoalesce {
		for _, r := range reqs {
			off, err := dir.source.dataOffset(r.file, readerAt)
			if err != nil {
				dErr := err
				if !isTransportOrContextError(err) {
					dErr = fmt.Errorf("%w: data offset: %v", ErrInvalidEPUB, err)
				}
				if r.optional {
					optErrs[r.idx] = dErr
					continue
				}
				return nil, nil, dErr
			}
			if off < 0 || off > archiveSize || r.file.CompressedSize64 > uint64(archiveSize-off) {
				if r.optional {
					optErrs[r.idx] = ErrInvalidEPUB
					continue
				}
				return nil, nil, ErrInvalidEPUB
			}
			compressed := make([]byte, int(r.file.CompressedSize64))
			if err := readFullAt(readerAt, compressed, off); err != nil {
				if r.optional {
					optErrs[r.idx] = err
					continue
				}
				return nil, nil, err
			}
			raw, err := decodeEPUBEntryBytes(compressed, r.file, maxPerEntry)
			if err != nil {
				if r.optional {
					optErrs[r.idx] = err
					continue
				}
				return nil, nil, err
			}
			result[r.idx] = raw
		}
		return result, optErrs, nil
	}

	slices.SortFunc(reqs, func(a, b reqEntry) int {
		if a.lhOff < b.lhOff {
			return -1
		}
		if a.lhOff > b.lhOff {
			return 1
		}
		return a.idx - b.idx
	})

	type batch struct {
		start   int64
		end     int64
		entries []reqEntry
	}
	var batches []batch
	for _, r := range reqs {
		if len(batches) > 0 {
			last := &batches[len(batches)-1]
			newEnd := max(last.end, r.estEnd)
			if r.lhOff <= last.end+epubCoalesceGap && newEnd-last.start <= epubCoalesceMaxBatch {
				last.end = newEnd
				last.entries = append(last.entries, r)
				continue
			}
		}
		batches = append(batches, batch{start: r.lhOff, end: r.estEnd, entries: []reqEntry{r}})
	}

	for _, b := range batches {
		buf := make([]byte, b.end-b.start)
		if err := readFullAt(readerAt, buf, b.start); err != nil {
			allOptional := true
			for _, r := range b.entries {
				if !r.optional {
					allOptional = false
					break
				}
			}
			if allOptional {
				for _, r := range b.entries {
					optErrs[r.idx] = err
				}
				continue
			}
			return nil, nil, err
		}
		for _, r := range b.entries {
			rel := r.lhOff - b.start
			if rel < 0 || rel+30 > int64(len(buf)) {
				if r.optional {
					optErrs[r.idx] = ErrInvalidEPUB
					continue
				}
				return nil, nil, ErrInvalidEPUB
			}
			if binary.LittleEndian.Uint32(buf[rel:rel+4]) != 0x04034b50 {
				if r.optional {
					optErrs[r.idx] = ErrInvalidEPUB
					continue
				}
				return nil, nil, ErrInvalidEPUB
			}
			fnameLen := int64(binary.LittleEndian.Uint16(buf[rel+26 : rel+28]))
			extraLen := int64(binary.LittleEndian.Uint16(buf[rel+28 : rel+30]))
			hdrLen := 30 + fnameLen + extraLen
			if r.lhOff < 0 || r.lhOff > archiveSize || hdrLen > archiveSize-r.lhOff {
				if r.optional {
					optErrs[r.idx] = ErrInvalidEPUB
					continue
				}
				return nil, nil, ErrInvalidEPUB
			}
			dataStart := r.lhOff + hdrLen
			if r.file.CompressedSize64 > uint64(archiveSize-dataStart) {
				if r.optional {
					optErrs[r.idx] = ErrInvalidEPUB
					continue
				}
				return nil, nil, ErrInvalidEPUB
			}
			dataEnd := dataStart + int64(r.file.CompressedSize64)
			var compressed []byte
			if dataStart >= b.start && dataEnd <= b.end {
				compressed = buf[dataStart-b.start : dataEnd-b.start]
			} else {
				compressed = make([]byte, int(r.file.CompressedSize64))
				if err := readFullAt(readerAt, compressed, dataStart); err != nil {
					if r.optional {
						optErrs[r.idx] = err
						continue
					}
					return nil, nil, err
				}
			}
			raw, err := decodeEPUBEntryBytes(compressed, r.file, maxPerEntry)
			if err != nil {
				if r.optional {
					optErrs[r.idx] = err
					continue
				}
				return nil, nil, err
			}
			result[r.idx] = raw
		}
	}
	return result, optErrs, nil
}

func decodeEPUBEntryBytes(compressed []byte, file *zip.File, maxSize int64) ([]byte, error) {
	var data []byte
	switch file.Method {
	case zip.Store:
		if int64(len(compressed)) > maxSize {
			return nil, ErrPageTooLarge
		}
		data = compressed
	case zip.Deflate:
		reader := flate.NewReader(bytes.NewReader(compressed))
		defer reader.Close()
		var err error
		data, err = io.ReadAll(io.LimitReader(reader, min(maxSize, math.MaxInt64-1)+1))
		if err != nil {
			return nil, fmt.Errorf("%w: decompress %s: %v", ErrInvalidEPUB, file.Name, err)
		}
		if int64(len(data)) > maxSize {
			return nil, ErrPageTooLarge
		}
	default:
		return nil, fmt.Errorf("%w: unsupported compression method %d", ErrInvalidEPUB, file.Method)
	}
	if uint64(len(data)) != file.UncompressedSize64 {
		return nil, fmt.Errorf("%w: entry size mismatch for %s", ErrInvalidEPUB, file.Name)
	}
	if file.CRC32 != 0 && crc32.ChecksumIEEE(data) != file.CRC32 {
		return nil, fmt.Errorf("%w: entry checksum mismatch for %s", ErrInvalidEPUB, file.Name)
	}
	return data, nil
}

// --- Container, Encryption/DRM & OPF Parsing ---

type epubManifestItem struct {
	ID         string
	Path       string
	MediaType  string
	Properties string
}

type epubSpineRef struct {
	IDRef      string
	Linear     string
	Properties string
}

type epubPackage struct {
	opfPath        string
	metadata       epubMetadata
	fixedLayout    bool
	readingDir     string
	coverPath      string
	coverMediaType string
	manifestByID   map[string]epubManifestItem
	manifestByPath map[string]epubManifestItem
	spine          []epubSpineRef
}

type epubEncryptedRef struct {
	URI       string
	Algorithm string
}

func (e *epubService) parsePackage(dir epubDirectory, readerAt io.ReaderAt, archiveSize int64) (epubPackage, error) {
	containerIdx, ok := dir.findEntry("META-INF/container.xml")
	if !ok {
		return epubPackage{}, fmt.Errorf("%w: missing META-INF/container.xml", ErrInvalidEPUB)
	}
	encIdx, hasEnc := dir.findEntry("META-INF/encryption.xml")
	_, hasRights := dir.findEntry("META-INF/rights.xml")
	_, hasLCP := dir.findEntry("META-INF/license.lcpl")
	hasDRMManifest := hasRights || hasLCP

	// Batch 1: container.xml + encryption.xml (if present). Only speculatively piggyback
	// nearby .opf entries when no encryption/DRM manifest is present so an encrypted OPF
	// is rejected by DRM detection before any decompression/checksum attempt.
	required := []int{containerIdx}
	if hasEnc {
		required = append(required, encIdx)
	}
	var speculative []int
	if !hasEnc && !hasDRMManifest && len(dir.localHeaderOffsets) == len(dir.reader.File) {
		containerOff := dir.localHeaderOffsets[containerIdx]
		if containerOff >= 0 {
			for i, f := range dir.reader.File {
				if i == containerIdx || f.FileInfo().IsDir() || f.Flags&1 != 0 {
					continue
				}
				if !strings.HasSuffix(strings.ToLower(f.Name), ".opf") {
					continue
				}
				if f.Method != zip.Store && f.Method != zip.Deflate {
					continue
				}
				if f.UncompressedSize64 > uint64(epubMaxDocBytes) || f.CompressedSize64 > uint64(epubMaxDocBytes)*2+1024 {
					continue
				}
				opfOff := dir.localHeaderOffsets[i]
				if opfOff >= 0 && abs64(opfOff-containerOff) <= epubCoalesceGap*2 {
					speculative = append(speculative, i)
				}
			}
		}
	}

	docs, optErrs, err := readEntriesCoalescedOptional(dir, readerAt, archiveSize, required, speculative, epubMaxDocBytes, epubMaxTotalWrapperBytes)
	if err != nil {
		return epubPackage{}, err
	}

	opfPath, err := parseContainerXML(docs[containerIdx])
	if err != nil {
		return epubPackage{}, err
	}
	opfIdx, ok := dir.findEntry(opfPath)
	if !ok {
		return epubPackage{}, fmt.Errorf("%w: missing OPF %s", ErrInvalidEPUB, opfPath)
	}
	if dir.reader.File[opfIdx].Flags&1 != 0 {
		return epubPackage{}, ErrEPUBDRMUnsupported
	}

	var encRefs []epubEncryptedRef
	if hasEnc {
		encRefs, err = parseEncryptionXML(docs[encIdx])
		if err != nil {
			if hasDRMManifest {
				return epubPackage{}, ErrEPUBDRMUnsupported
			}
			return epubPackage{}, err
		}
		// Reject immediately if the OPF itself is encrypted before attempting XML parse.
		for _, ref := range encRefs {
			if sameEPUBPath(ref.URI, opfPath) {
				return epubPackage{}, ErrEPUBDRMUnsupported
			}
		}
	}

	opfBytes, ok := docs[opfIdx]
	if !ok {
		if optErr, failedSpec := optErrs[opfIdx]; failedSpec {
			return epubPackage{}, optErr
		}
		fetched, fErr := readEntriesCoalesced(dir, readerAt, archiveSize, []int{opfIdx}, epubMaxDocBytes, epubMaxDocBytes)
		if fErr != nil {
			if hasDRMManifest && errors.Is(fErr, ErrInvalidEPUB) {
				return epubPackage{}, ErrEPUBDRMUnsupported
			}
			return epubPackage{}, fErr
		}
		opfBytes = fetched[opfIdx]
	}

	pkg, err := parseOPFXML(opfBytes, opfPath)
	if err != nil {
		if hasDRMManifest {
			return epubPackage{}, ErrEPUBDRMUnsupported
		}
		return epubPackage{}, err
	}

	// Verify encryption.xml entries against manifest media-types: allow ONLY font obfuscation on font resources.
	for _, ref := range encRefs {
		var mediaType string
		if item, exists := pkg.manifestByPath[ref.URI]; exists {
			mediaType = item.MediaType
		} else if item, exists := pkg.manifestByPath[strings.ToLower(ref.URI)]; exists {
			mediaType = item.MediaType
		}
		if isFontObfuscationAlg(ref.Algorithm) && isFontResource(ref.URI, mediaType) {
			continue
		}
		return epubPackage{}, ErrEPUBDRMUnsupported
	}

	return pkg, nil
}

func parseContainerXML(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var firstPath string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: parse container.xml: %v", ErrInvalidEPUB, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || !strings.EqualFold(start.Name.Local, "rootfile") {
			continue
		}
		var fullPath, mediaType string
		for _, attr := range start.Attr {
			switch strings.ToLower(attr.Name.Local) {
			case "full-path":
				fullPath = strings.TrimSpace(attr.Value)
			case "media-type":
				mediaType = strings.TrimSpace(attr.Value)
			}
		}
		if fullPath == "" {
			continue
		}
		if unescaped, uErr := url.PathUnescape(fullPath); uErr == nil {
			fullPath = unescaped
		}
		clean := normalizeEPUBPath(fullPath)
		if clean == "" {
			continue
		}
		if strings.EqualFold(mediaType, "application/oebps-package+xml") {
			return clean, nil
		}
		if firstPath == "" {
			firstPath = clean
		}
	}
	if firstPath == "" {
		return "", fmt.Errorf("%w: no rootfile in container.xml", ErrInvalidEPUB)
	}
	return firstPath, nil
}

func parseEncryptionXML(data []byte) ([]epubEncryptedRef, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var refs []epubEncryptedRef
	var inEncrypted bool
	var cur epubEncryptedRef

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: parse encryption.xml: %v", ErrInvalidEPUB, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "encrypteddata":
				inEncrypted = true
				cur = epubEncryptedRef{}
			case "encryptionmethod":
				if inEncrypted {
					for _, attr := range t.Attr {
						if strings.EqualFold(attr.Name.Local, "algorithm") {
							cur.Algorithm = strings.TrimSpace(attr.Value)
						}
					}
				}
			case "cipherreference":
				if inEncrypted {
					for _, attr := range t.Attr {
						if strings.EqualFold(attr.Name.Local, "uri") {
							uri := strings.TrimSpace(attr.Value)
							if unescaped, uErr := url.PathUnescape(uri); uErr == nil {
								uri = unescaped
							}
							cur.URI = normalizeEPUBPath(uri)
						}
					}
				}
			}
		case xml.EndElement:
			if strings.EqualFold(t.Name.Local, "encrypteddata") {
				if inEncrypted && (cur.URI != "" || cur.Algorithm != "") {
					refs = append(refs, cur)
				}
				inEncrypted = false
				cur = epubEncryptedRef{}
			}
		}
	}
	return refs, nil
}

func isFontObfuscationAlg(alg string) bool {
	alg = strings.TrimSpace(alg)
	return strings.EqualFold(alg, idpfFontObfuscationAlg) || strings.EqualFold(alg, adobeFontObfuscationAlg)
}

func isFontResource(uri, mediaType string) bool {
	ext := strings.ToLower(filepath.Ext(uri))
	switch ext {
	case ".ttf", ".otf", ".woff", ".woff2":
		return true
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	if strings.HasPrefix(mt, "font/") || strings.HasPrefix(mt, "application/font-") || strings.HasPrefix(mt, "application/x-font-") {
		return true
	}
	switch mt {
	case "application/vnd.ms-opentype", "application/vnd.ms-fontobject":
		return true
	}
	return false
}

func parseOPFXML(data []byte, opfPath string) (epubPackage, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	pkg := epubPackage{
		opfPath:        opfPath,
		manifestByID:   make(map[string]epubManifestItem),
		manifestByPath: make(map[string]epubManifestItem),
	}
	opfDir := path.Dir(opfPath)
	if opfDir == "." {
		opfDir = ""
	}

	var (
		hasPackage  bool
		inMetadata  bool
		inManifest  bool
		inSpine     bool
		curTag      string
		curProp     string
		curText     strings.Builder
		coverMetaID string
		writingMode string
	)

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return epubPackage{}, fmt.Errorf("%w: parse OPF: %v", ErrInvalidEPUB, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "package":
				hasPackage = true
			case "metadata":
				inMetadata = true
			case "manifest":
				inManifest = true
			case "spine":
				inSpine = true
				for _, attr := range t.Attr {
					if strings.EqualFold(attr.Name.Local, "page-progression-direction") {
						dir := strings.ToLower(strings.TrimSpace(attr.Value))
						if dir == "rtl" || dir == "ltr" {
							pkg.readingDir = dir
						}
					}
				}
			case "item":
				if inManifest {
					var id, href, mediaType, props string
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "id":
							id = strings.TrimSpace(attr.Value)
						case "href":
							href = strings.TrimSpace(attr.Value)
						case "media-type":
							mediaType = strings.TrimSpace(attr.Value)
						case "properties":
							props = strings.TrimSpace(attr.Value)
						}
					}
					if resolved, ok := resolveEPUBRelativePath(opfDir, href); ok {
						item := epubManifestItem{
							ID:         id,
							Path:       resolved,
							MediaType:  mediaType,
							Properties: props,
						}
						if id != "" {
							pkg.manifestByID[id] = item
						}
						pkg.manifestByPath[resolved] = item
						pkg.manifestByPath[strings.ToLower(resolved)] = item
						if hasSpaceToken(props, "cover-image") && pkg.coverPath == "" {
							pkg.coverPath = resolved
							pkg.coverMediaType = mediaType
						}
					}
				}
			case "itemref":
				if inSpine {
					var ref epubSpineRef
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "idref":
							ref.IDRef = strings.TrimSpace(attr.Value)
						case "linear":
							ref.Linear = strings.TrimSpace(attr.Value)
						case "properties":
							ref.Properties = strings.TrimSpace(attr.Value)
						}
					}
					if ref.IDRef != "" {
						pkg.spine = append(pkg.spine, ref)
					}
				}
			case "meta":
				if inMetadata {
					var nameAttr, contentAttr, propAttr string
					for _, attr := range t.Attr {
						switch strings.ToLower(attr.Name.Local) {
						case "name":
							nameAttr = strings.TrimSpace(attr.Value)
						case "content":
							contentAttr = strings.TrimSpace(attr.Value)
						case "property":
							propAttr = strings.TrimSpace(attr.Value)
						}
					}
					switch strings.ToLower(nameAttr) {
					case "cover":
						if contentAttr != "" && coverMetaID == "" {
							coverMetaID = contentAttr
						}
					case "fixed-layout":
						if strings.EqualFold(contentAttr, "true") {
							pkg.fixedLayout = true
						}
					case "primary-writing-mode":
						if writingMode == "" {
							writingMode = strings.ToLower(contentAttr)
						}
					case "calibre:series":
						if pkg.metadata.SeriesTitle == "" && contentAttr != "" {
							pkg.metadata.SeriesTitle = contentAttr
						}
					}
					if propAttr != "" {
						curTag = "meta"
						curProp = strings.ToLower(propAttr)
						curText.Reset()
					}
				}
			case "title", "creator", "publisher", "description", "language", "date", "identifier":
				if inMetadata {
					curTag = local
					curProp = ""
					curText.Reset()
				}
			}
		case xml.CharData:
			if inMetadata && curTag != "" {
				curText.Write(t)
			}
		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "metadata":
				inMetadata = false
			case "manifest":
				inManifest = false
			case "spine":
				inSpine = false
			}
			if inMetadata && curTag == local {
				val := strings.TrimSpace(curText.String())
				if val != "" {
					switch curTag {
					case "title":
						if pkg.metadata.Title == "" {
							pkg.metadata.Title = val
						}
					case "creator":
						pkg.metadata.Creators = append(pkg.metadata.Creators, val)
					case "publisher":
						if pkg.metadata.Publisher == "" {
							pkg.metadata.Publisher = val
						}
					case "description":
						if pkg.metadata.Description == "" {
							pkg.metadata.Description = cleanHTMLDescription(val)
						}
					case "language":
						if pkg.metadata.Language == "" {
							pkg.metadata.Language = val
						}
					case "date":
						if pkg.metadata.ReleaseDate == "" {
							if normalized := normalizeOPFDate(val); normalized != "" {
								pkg.metadata.ReleaseDate = normalized
							}
						}
					case "identifier":
						if pkg.metadata.ISBN == "" {
							if isbn := extractOPFISBN(val); isbn != "" {
								pkg.metadata.ISBN = isbn
							}
						}
					case "meta":
						switch curProp {
						case "rendition:layout":
							if strings.EqualFold(val, "pre-paginated") {
								pkg.fixedLayout = true
							}
						case "belongs-to-collection":
							if pkg.metadata.SeriesTitle == "" {
								pkg.metadata.SeriesTitle = val
							}
						}
					}
				}
				curTag = ""
				curProp = ""
				curText.Reset()
			}
		}
	}

	if !hasPackage || len(pkg.spine) == 0 {
		return epubPackage{}, fmt.Errorf("%w: OPF missing package or spine", ErrInvalidEPUB)
	}
	if pkg.readingDir == "" {
		if strings.HasSuffix(writingMode, "-rl") {
			pkg.readingDir = "rtl"
		} else if strings.HasSuffix(writingMode, "-lr") {
			pkg.readingDir = "ltr"
		}
	}
	pkg.metadata.ReadingDirection = pkg.readingDir

	// Resolve EPUB 2 <meta name="cover" content="manifest-id"/> fallback.
	if pkg.coverPath == "" && coverMetaID != "" {
		if item, ok := pkg.manifestByID[coverMetaID]; ok {
			pkg.coverPath = item.Path
			pkg.coverMediaType = item.MediaType
		} else if resolved, ok := resolveEPUBRelativePath(opfDir, coverMetaID); ok {
			if item, exists := pkg.manifestByPath[resolved]; exists {
				pkg.coverPath = item.Path
				pkg.coverMediaType = item.MediaType
			} else if epubRasterMime("", resolved) != "" {
				pkg.coverPath = resolved
			}
		}
	}

	return pkg, nil
}

// --- Spine Wrapper Document Extraction (HTML / XHTML / SVG) ---

type resolvedEPUBImage struct {
	idx  int
	path string
	mime string
}

func extractEPUBWrapperMedia(
	rawDoc []byte,
	wrapperPath string,
	dir epubDirectory,
	manifestByPath map[string]epubManifestItem,
) ([]resolvedEPUBImage, int) {
	wrapperDir := path.Dir(wrapperPath)
	if wrapperDir == "." {
		wrapperDir = ""
	}

	z := html.NewTokenizer(bytes.NewReader(rawDoc))
	var (
		images        []resolvedEPUBImage
		visibleRunes  int
		skipTextDepth int
	)

	isIgnoredTextTag := func(tag string) bool {
		switch tag {
		case "script", "style", "title", "head", "noscript", "template", "desc", "metadata":
			return true
		default:
			return false
		}
	}

	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return images, visibleRunes
		case html.StartTagToken, html.SelfClosingTagToken:
			nameBytes, hasAttr := z.TagName()
			tag := strings.ToLower(string(nameBytes))
			if tt == html.StartTagToken {
				if tag == "body" {
					skipTextDepth = 0
				} else if isIgnoredTextTag(tag) {
					skipTextDepth++
				}
			}
			if !hasAttr {
				continue
			}
			if tag != "img" && tag != "image" {
				continue
			}
			var (
				src    string
				width  string
				height string
			)
			for {
				k, v, more := z.TagAttr()
				key := strings.ToLower(string(k))
				val := strings.TrimSpace(string(v))
				switch tag {
				case "img":
					switch key {
					case "src":
						if src == "" {
							src = val
						}
					case "width":
						width = val
					case "height":
						height = val
					}
				case "image":
					switch key {
					case "href", "xlink:href":
						if src == "" {
							src = val
						}
					case "width":
						width = val
					case "height":
						height = val
					}
				}
				if !more {
					break
				}
			}
			if src == "" || isTinyTrackingDimension(width) || isTinyTrackingDimension(height) {
				continue
			}
			resolved, ok := resolveEPUBRelativePath(wrapperDir, src)
			if !ok {
				continue
			}
			idx, exists := dir.findEntry(resolved)
			if !exists {
				continue
			}
			var mediaType string
			if item, ok := manifestByPath[resolved]; ok {
				mediaType = item.MediaType
			} else if item, ok := manifestByPath[strings.ToLower(resolved)]; ok {
				mediaType = item.MediaType
			}
			mimeType := epubRasterMime(mediaType, resolved)
			if mimeType == "" {
				continue
			}
			images = append(images, resolvedEPUBImage{
				idx:  idx,
				path: normalizeEPUBPath(dir.reader.File[idx].Name),
				mime: mimeType,
			})
		case html.EndTagToken:
			nameBytes, _ := z.TagName()
			if isIgnoredTextTag(strings.ToLower(string(nameBytes))) && skipTextDepth > 0 {
				skipTextDepth--
			}
		case html.TextToken:
			if skipTextDepth == 0 {
				for _, r := range string(z.Text()) {
					if !unicode.IsSpace(r) {
						visibleRunes++
					}
				}
			}
		}
	}
}

func isTinyTrackingDimension(raw string) bool {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" || strings.HasSuffix(raw, "%") || strings.HasSuffix(raw, "em") || strings.HasSuffix(raw, "rem") || strings.HasSuffix(raw, "vw") || strings.HasSuffix(raw, "vh") {
		return false
	}
	raw = strings.TrimSuffix(raw, "px")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return false
	}
	return v > 0 && v <= 4
}

// --- Path, Media-Type & Metadata Helpers ---

func normalizeEPUBPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.TrimLeft(s, "/")
	if s == "" {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

func resolveEPUBRelativePath(baseDir, rawRef string) (string, bool) {
	ref := strings.TrimSpace(rawRef)
	if ref == "" {
		return "", false
	}
	lower := strings.ToLower(ref)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "file:") {
		return "", false
	}
	if i := strings.IndexByte(ref, '#'); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.IndexByte(ref, '?'); i >= 0 {
		ref = ref[:i]
	}
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	if unescaped, err := url.PathUnescape(ref); err == nil {
		ref = unescaped
	}
	ref = strings.ReplaceAll(ref, "\\", "/")

	var parts []string
	if !strings.HasPrefix(ref, "/") && baseDir != "" {
		for _, seg := range strings.Split(baseDir, "/") {
			if seg != "" && seg != "." {
				parts = append(parts, seg)
			}
		}
	}
	for _, seg := range strings.Split(strings.TrimLeft(ref, "/"), "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(parts) == 0 {
				return "", false
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "/"), true
}

func sameEPUBPath(a, b string) bool {
	na, nb := normalizeEPUBPath(a), normalizeEPUBPath(b)
	return na != "" && (na == nb || strings.EqualFold(na, nb))
}

func epubRasterMime(mediaType, entryPath string) string {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "image/jpeg", "image/jpg":
		return "image/jpeg"
	case "image/png":
		return "image/png"
	case "image/webp":
		return "image/webp"
	case "image/gif":
		return "image/gif"
	case "image/avif":
		return "image/avif"
	}
	if mt != "" && !strings.HasPrefix(mt, "image/") {
		return ""
	}
	if mt == "image/svg+xml" {
		return ""
	}
	switch strings.ToLower(filepath.Ext(entryPath)) {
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
	default:
		return ""
	}
}

func isEPUBWrapperDoc(mediaType, entryPath string) bool {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "application/xhtml+xml", "text/html", "image/svg+xml", "application/xml", "text/xml":
		return true
	}
	switch strings.ToLower(filepath.Ext(entryPath)) {
	case ".xhtml", ".html", ".htm", ".svg", ".xml":
		return true
	default:
		return false
	}
}

func hasSpaceToken(list, want string) bool {
	for _, tok := range strings.Fields(list) {
		if strings.EqualFold(tok, want) {
			return true
		}
	}
	return false
}

func cleanHTMLDescription(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.ContainsAny(raw, "<>") {
		return raw
	}
	z := html.NewTokenizer(strings.NewReader(raw))
	var b strings.Builder
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt == html.TextToken {
			b.Write(z.Text())
		} else if tt == html.StartTagToken || tt == html.SelfClosingTagToken {
			name, _ := z.TagName()
			switch strings.ToLower(string(name)) {
			case "br", "p", "div":
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func normalizeOPFDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 10 && raw[4] == '-' && raw[7] == '-' {
		if _, err := time.Parse("2006-01-02", raw[:10]); err == nil {
			return raw[:10]
		}
	}
	return ""
}

func extractOPFISBN(raw string) string {
	s := strings.TrimSpace(raw)
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "urn:isbn:") {
		s = strings.TrimSpace(s[len("urn:isbn:"):])
	} else if strings.HasPrefix(lower, "isbn:") {
		s = strings.TrimSpace(s[len("isbn:"):])
	} else {
		return ""
	}
	cleaned := strings.ReplaceAll(strings.ReplaceAll(s, "-", ""), " ", "")
	if len(cleaned) == 10 || len(cleaned) == 13 {
		return s
	}
	return ""
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
