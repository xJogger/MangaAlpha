// Streaming non-solid RAR4/RAR5 reader enforcing transport/context error isolation so
// network or cancellation failures never map to 422 ErrInvalidRAR / ErrArchivePasswordInvalid.
// INVARIANT(§5.3)
package archive

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwaples/rardecode/v2"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/natsort"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const remoteRARName = "archive.rar"

type RARService struct {
	store         *database.Store
	client        *oneonefive.Client
	webdav        *webdav.Manager
	gdrive        *gdrive.Manager
	cache         *cache.Manager
	logger        *slog.Logger
	directoriesMu sync.Mutex
	directories   []rarDirectory
}

type rarDirectoryKey struct {
	bookID       string
	version      string
	passwordHash [32]byte
}

type rarDirectory struct {
	key      rarDirectoryKey
	files    []*rardecode.File
	remoteFS *remoteArchiveFS
}

func makeRARDirectoryKey(book database.Book, password string) rarDirectoryKey {
	return rarDirectoryKey{
		bookID:       book.ID,
		version:      bookVersion(book),
		passwordHash: sha256.Sum256([]byte(password)),
	}
}

func (r *RARService) rememberDirectory(directory rarDirectory) {
	r.directoriesMu.Lock()
	defer r.directoriesMu.Unlock()
	for i, existing := range r.directories {
		if existing.key == directory.key {
			r.directories = slices.Delete(r.directories, i, i+1)
			break
		}
	}
	const maxDirectories = 8
	if len(r.directories) == maxDirectories {
		r.directories = slices.Delete(r.directories, 0, 1)
	}
	r.directories = append(r.directories, directory)
}

func (r *RARService) findDirectory(key rarDirectoryKey) (rarDirectory, bool) {
	r.directoriesMu.Lock()
	defer r.directoriesMu.Unlock()
	for i, directory := range r.directories {
		if directory.key == key {
			if i < len(r.directories)-1 {
				r.directories = slices.Delete(r.directories, i, i+1)
				r.directories = append(r.directories, directory)
			}
			return directory, true
		}
	}
	return rarDirectory{}, false
}

func NewRARService(
	store *database.Store,
	client *oneonefive.Client,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *RARService {
	return NewRARServiceWithWebDAV(store, client, webdav.NewManager(), cacheManager, logger)
}

func NewRARServiceWithWebDAV(
	store *database.Store,
	client *oneonefive.Client,
	webdavManager *webdav.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *RARService {
	return &RARService{
		store: store, client: client, webdav: webdavManager, cache: cacheManager, logger: logger,
	}
}

func (r *RARService) maxPageSize(ctx context.Context) int64 {
	maxPageSize := r.store.Int64Setting(ctx, "max_page_size", 100<<20)
	if maxPageSize <= 0 {
		maxPageSize = 100 << 20
	}
	return maxPageSize
}

func (r *RARService) ListPages(ctx context.Context, book database.Book) ([]PageEntry, error) {
	version := bookVersion(book)
	if raw, ok, err := r.store.ArchiveIndexRawForVersion(ctx, book.ID, version); err != nil {
		return nil, err
	} else if ok {
		var pages []PageEntry
		if json.Unmarshal([]byte(raw), &pages) == nil {
			if err := r.ensureEncryptedPagesUnlocked(ctx, book, pages); err != nil {
				return nil, err
			}
			return pages, nil
		}
	}

	started := time.Now()
	cands, hasExplicit, err := resolveArchivePasswordCandidates(ctx, r.store, book)
	if err != nil {
		return nil, err
	}

	var (
		pages    []PageEntry
		parseErr error
	)
	if len(cands) == 0 {
		files, remote, err := r.listFilesWithPassword(ctx, book, "")
		if err != nil {
			if hasExplicit && isArchivePasswordError(err) {
				return nil, ErrArchivePasswordInvalid
			}
			if !isArchivePasswordError(err) {
				r.recordRARError(book, started, "parse_rar", err)
			}
			return nil, err
		}
		if actualSize := remote.calibratedSize.Load(); actualSize > 0 && actualSize != book.Size {
			book.Size = actualSize
		}
		pages, err = rarPageEntriesWithContext(ctx, files)
		if err != nil {
			r.recordRARError(book, started, "validate_rar", err)
			return nil, err
		}
		attachRARComicInfoReader(ctx, remote, false)
		if _, hasEnc := firstEncryptedPageEntry(pages); hasEnc {
			if hasExplicit {
				return nil, ErrArchivePasswordInvalid
			}
			return nil, ErrArchivePasswordRequired
		}
		r.rememberDirectory(rarDirectory{key: makeRARDirectoryKey(book, ""), files: files, remoteFS: remote})
	} else {
		maxPageSize := r.maxPageSize(ctx)
		hasDirect := false
		unlocked := false
		for _, cand := range cands {
			if cand.Source == "direct" {
				hasDirect = true
			}
			files, remoteFS, lErr := r.listFilesWithPassword(ctx, book, cand.Password)
			if lErr != nil {
				if isArchivePasswordError(lErr) {
					continue
				}
				parseErr = lErr
				break
			}
			if actualSize := remoteFS.calibratedSize.Load(); actualSize > 0 && actualSize != book.Size {
				book.Size = actualSize
			}
			candPages, vErr := rarPageEntriesWithContext(ctx, files)
			if vErr != nil {
				parseErr = vErr
				break
			}
			sample, hasEnc := firstEncryptedPageEntry(candPages)
			if !hasEnc {
				attachRARComicInfoReader(ctx, remoteFS, true)
				r.rememberDirectory(rarDirectory{key: makeRARDirectoryKey(book, cand.Password), files: files, remoteFS: remoteFS})
				pages = candPages
				unlocked = true
				break
			}
			if sample.UncompressedSize > uint64(maxPageSize) || sample.CompressedSize > uint64(maxPageSize) {
				parseErr = ErrPageTooLarge
				break
			}
			if _, rErr := readRARFileEntry(ctx, remoteFS, files, sample, maxPageSize, true); rErr != nil {
				if isArchivePasswordError(rErr) {
					continue
				}
				parseErr = rErr
				break
			}
			maybeAutoBindArchivePassword(ctx, r.store, book, cand)
			attachRARComicInfoReader(ctx, remoteFS, true)
			r.rememberDirectory(rarDirectory{key: makeRARDirectoryKey(book, cand.Password), files: files, remoteFS: remoteFS})
			pages = candPages
			unlocked = true
			break
		}
		if !unlocked {
			if parseErr != nil {
				r.recordRARError(book, started, "parse_rar", parseErr)
				return nil, parseErr
			}
			return nil, archivePasswordExhaustedError(hasExplicit, hasDirect)
		}
	}

	reportLoadPagesFound(ctx, len(pages))
	err = r.saveIndex(ctx, book, pages, time.Since(started))
	if err := finishIndexWrite(ctx, err); err != nil {
		return pages, err
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:         diagnostics.LevelDebug,
		Component:     "archive",
		Stage:         "archive_index",
		Action:        "parse_rar",
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: book.ID,
		Meta:          map[string]any{"format": formatRAR, "pages": len(pages)},
	})
	r.logger.Info("rar index parsed", "book", book.ID, "pages", len(pages))
	return pages, nil
}

func (r *RARService) recordRARError(book database.Book, started time.Time, action string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelError,
		Component:     "archive",
		Stage:         "archive_index",
		Action:        action,
		Code:          diagnostics.ClassifyError(err),
		DurationMs:    time.Since(started).Milliseconds(),
		CorrelationID: book.ID,
		Detail:        err.Error(),
		Meta:          map[string]any{"format": formatRAR, "sizeBytes": book.Size},
	})
}

func (r *RARService) ensureEncryptedPagesUnlocked(ctx context.Context, book database.Book, pages []PageEntry) error {
	sample, hasEnc := firstEncryptedPageEntry(pages)
	if !hasEnc {
		return nil
	}
	cands, hasExplicit, err := resolveArchivePasswordCandidates(ctx, r.store, book)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		if hasExplicit {
			return ErrArchivePasswordInvalid
		}
		return ErrArchivePasswordRequired
	}
	if !hasExplicit && cands[0].Source == "direct" {
		return nil
	}
	maxPageSize := r.maxPageSize(ctx)
	hasDirect := false
	for _, cand := range cands {
		if cand.Source == "direct" {
			hasDirect = true
		}
		if _, err := r.readEntryWithPassword(ctx, book, sample, maxPageSize, cand.Password); err == nil {
			maybeAutoBindArchivePassword(ctx, r.store, book, cand)
			return nil
		} else if !isArchivePasswordError(err) {
			return err
		}
	}
	return archivePasswordExhaustedError(hasExplicit, hasDirect)
}

func rarPageEntries(files []*rardecode.File) ([]PageEntry, error) {
	return rarPageEntriesWithContext(context.Background(), files)
}

func rarPageEntriesWithContext(ctx context.Context, files []*rardecode.File) ([]PageEntry, error) {
	var comicInfo *rardecode.File
	var comicInfoName string
	pages := make([]PageEntry, 0, len(files))
	for index, file := range files {
		if err := validateRARFile(file); err != nil {
			return nil, err
		}
		if file.IsDir {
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
		encrypted := file.Encrypted || file.HeaderEncrypted
		scheme := ""
		if encrypted {
			scheme = encSchemeRAR
		}
		pages = append(pages, PageEntry{
			Name:             entryName,
			Format:           formatRAR,
			ArchiveIndex:     index,
			CompressedSize:   uint64(file.PackedSize),
			UncompressedSize: uint64(file.UnPackedSize),
			MimeType:         mimeType,
			Encrypted:        encrypted,
			EncScheme:        scheme,
		})
	}
	if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok {
		hint.format, hint.name, hint.rarEntry = formatRAR, comicInfoName, comicInfo
	}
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
	return pages, nil
}

func attachRARComicInfoReader(ctx context.Context, remote *remoteArchiveFS, hasPassword bool) {
	if hint, ok := ctx.Value(comicInfoHintKey{}).(*comicInfoHint); ok && hint.rarEntry != nil {
		hint.rarFS, hint.rarPassword = remote, hasPassword
	}
}

func (r *RARService) ReadPage(
	ctx context.Context,
	book database.Book,
	pageNumber int,
) (PageData, error) {
	pages, err := r.ListPages(ctx, book)
	if err != nil {
		return PageData{}, err
	}
	if pageNumber < 1 || pageNumber > len(pages) {
		return PageData{}, sql.ErrNoRows
	}
	return r.readIndexedPage(ctx, book, pages[pageNumber-1], pageNumber, len(pages))
}

func (r *RARService) readIndexedPage(ctx context.Context, book database.Book, entry PageEntry, pageNumber, total int) (PageData, error) {
	maxPageSize := r.maxPageSize(ctx)
	if entry.UncompressedSize > uint64(maxPageSize) ||
		entry.CompressedSize > uint64(maxPageSize) {
		return PageData{}, ErrPageTooLarge
	}
	_, hasExplicit := explicitArchivePasswordFromContext(ctx)
	var cands []database.ArchivePasswordCandidate
	if entry.Encrypted {
		var cErr error
		cands, hasExplicit, cErr = resolveArchivePasswordCandidates(ctx, r.store, book)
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
			return r.readEntryWithPassword(loadCtx, book, entry, maxPageSize, "")
		}
		hasDirect := false
		for _, cand := range cands {
			if cand.Source == "direct" {
				hasDirect = true
			}
			data, err := r.readEntryWithPassword(loadCtx, book, entry, maxPageSize, cand.Password)
			if err == nil {
				maybeAutoBindArchivePassword(loadCtx, r.store, book, cand)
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
	data, _, err := r.cache.GetOrLoad(
		ctx, cache.TypePage, pageKey,
		r.store.Int64Setting(ctx, "page_cache_max_bytes", 5<<30),
		loader,
	)
	return PageData{Entry: entry, Data: data, TotalPages: total}, err
}

func (r *RARService) listFiles(
	ctx context.Context,
	book database.Book,
) ([]*rardecode.File, *remoteArchiveFS, error) {
	return r.listFilesWithPassword(ctx, book, "")
}

func (r *RARService) listFilesWithPassword(
	ctx context.Context,
	book database.Book,
	password string,
) ([]*rardecode.File, *remoteArchiveFS, error) {
	indexBlockSize := r.store.Int64Setting(ctx, "rar_index_block_size", 64<<10)
	dataBlockSize := r.store.Int64Setting(ctx, "range_block_size", 1<<20)
	remoteFS := newRemoteArchiveFS(
		ctx, book, r.store, r.client, r.webdav, r.gdrive, r.cache, r.logger, indexBlockSize, dataBlockSize,
	)
	maxDictionarySize := r.store.Int64Setting(ctx, "rar_max_dictionary_size", 100<<20)
	if maxDictionarySize < 256<<10 {
		maxDictionarySize = 256 << 10
	}
	opts := []rardecode.Option{
		rardecode.FileSystem(remoteFS),
		rardecode.BufferSize(32 << 10),
		rardecode.MaxDictionarySize(maxDictionarySize),
	}
	if password != "" {
		opts = append(opts, rardecode.Password(password))
	}
	files, err := rardecode.List(remoteRARName, opts...)
	if err != nil {
		if tErr := remoteFS.listTracker.transportErr(); tErr != nil {
			return nil, remoteFS, tErr
		}
		if isTransportOrContextError(err) {
			return nil, remoteFS, err
		}
		if oErr := remoteFS.listTracker.openError(); oErr != nil {
			return nil, remoteFS, oErr
		}
		return nil, remoteFS, mapRARErrorWithPassword(err, password != "")
	}
	return files, remoteFS, nil
}

func (r *RARService) readEntry(
	ctx context.Context,
	book database.Book,
	entry PageEntry,
	maxPageSize int64,
) ([]byte, error) {
	return r.readEntryWithPassword(ctx, book, entry, maxPageSize, "")
}

func (r *RARService) readEntryWithPassword(
	ctx context.Context,
	book database.Book,
	entry PageEntry,
	maxPageSize int64,
	password string,
) ([]byte, error) {
	key := makeRARDirectoryKey(book, password)
	if dir, ok := r.findDirectory(key); ok {
		return readRARFileEntry(ctx, dir.remoteFS, dir.files, entry, maxPageSize, password != "")
	}
	files, remoteFS, err := r.listFilesWithPassword(ctx, book, password)
	if err != nil {
		return nil, err
	}
	if actualSize := remoteFS.calibratedSize.Load(); actualSize > 0 && actualSize != book.Size {
		book.Size = actualSize
		key = makeRARDirectoryKey(book, password)
	}
	r.rememberDirectory(rarDirectory{key: key, files: files, remoteFS: remoteFS})
	return readRARFileEntry(ctx, remoteFS, files, entry, maxPageSize, password != "")
}

func readRARFileEntry(
	ctx context.Context,
	remoteFS *remoteArchiveFS,
	files []*rardecode.File,
	entry PageEntry,
	maxPageSize int64,
	hasPassword bool,
) ([]byte, error) {
	if entry.ArchiveIndex < 0 || entry.ArchiveIndex >= len(files) {
		return nil, fmt.Errorf("%w: page entry no longer exists", ErrInvalidRAR)
	}
	return readRARFile(ctx, remoteFS, files[entry.ArchiveIndex], entry, maxPageSize, hasPassword)
}

func resolveRARReadError(err error, tracker *rarReadTracker, hasPassword bool) error {
	if err == nil {
		return nil
	}
	if isTransportOrContextError(err) {
		return err
	}
	if tErr := tracker.transportErr(); tErr != nil {
		return tErr
	}
	if oErr := tracker.openError(); oErr != nil {
		return oErr
	}
	return mapRARErrorWithPassword(err, hasPassword)
}

func readRARFile(ctx context.Context, remoteFS *remoteArchiveFS, file *rardecode.File, entry PageEntry, maxPageSize int64, hasPassword bool) ([]byte, error) {
	remoteFS.UseDataBlocks()
	if err := validateRARFile(file); err != nil {
		return nil, err
	}
	if !sameArchiveEntryName(file.Name, entry.Name) || uint64(file.UnPackedSize) != entry.UncompressedSize {
		return nil, fmt.Errorf("%w: page entry changed", ErrInvalidRAR)
	}
	isEnc := file.Encrypted || file.HeaderEncrypted || entry.Encrypted
	tracker := &rarReadTracker{}
	reader, err := remoteFS.openFile(ctx, tracker, file)
	if err != nil {
		return nil, resolveRARReadError(err, tracker, hasPassword && isEnc)
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, maxPageSize+1))
	closeErr := reader.Close()
	if readErr != nil {
		return nil, resolveRARReadError(readErr, tracker, hasPassword && isEnc)
	}
	if closeErr != nil {
		return nil, resolveRARReadError(closeErr, tracker, hasPassword && isEnc)
	}
	if int64(len(data)) > maxPageSize {
		return nil, ErrPageTooLarge
	}
	if uint64(len(data)) != entry.UncompressedSize {
		if tErr := tracker.transportErr(); tErr != nil {
			return nil, tErr
		}
		if hasPassword && isEnc {
			return nil, ErrArchivePasswordInvalid
		}
		return nil, fmt.Errorf("%w: page size mismatch", ErrInvalidRAR)
	}
	return data, nil
}

func (r *RARService) saveIndex(
	ctx context.Context,
	book database.Book,
	pages []PageEntry,
	duration time.Duration,
) error {
	encoded, err := json.Marshal(pages)
	if err != nil {
		return err
	}
	return r.store.RecordArchiveIndexBuild(
		ctx, book.ID, bookVersion(book), string(encoded), len(pages), duration,
	)
}

func validateRARFile(file *rardecode.File) error {
	switch {
	case !file.IsDir && file.Solid:
		return ErrSolidRAR
	case !file.IsDir && file.UnKnownSize:
		return fmt.Errorf("%w: entry %q has unknown unpacked size", ErrUnsupportedRAR, file.Name)
	case file.PackedSize < 0 || file.UnPackedSize < 0:
		return fmt.Errorf("%w: entry %q has an invalid size", ErrInvalidRAR, file.Name)
	default:
		return nil
	}
}

func mapRARError(err error) error {
	return mapRARErrorWithPassword(err, false)
}

func mapRARErrorWithPassword(err error, hasPassword bool) error {
	if err == nil {
		return nil
	}
	if isTransportOrContextError(err) || isCryptDecryptionError(err) || errors.Is(err, cryptwrap.ErrEncryptedFileTooShort) {
		return err
	}
	if strings.Contains(strings.ToLower(err.Error()), "authenticate decrypted block") {
		return err
	}
	switch {
	case errors.Is(err, ErrSolidRAR),
		errors.Is(err, ErrEncryptedRAR),
		errors.Is(err, ErrArchivePasswordRequired),
		errors.Is(err, ErrArchivePasswordInvalid),
		errors.Is(err, ErrMultiVolumeRAR),
		errors.Is(err, ErrUnsupportedRAR),
		errors.Is(err, ErrInvalidRAR):
		return err
	case errors.Is(err, rardecode.ErrSolidOpen):
		return ErrSolidRAR
	case errors.Is(err, rardecode.ErrBadPassword):
		return ErrArchivePasswordInvalid
	case errors.Is(err, rardecode.ErrArchiveEncrypted),
		errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		if hasPassword {
			return ErrArchivePasswordInvalid
		}
		return ErrArchivePasswordRequired
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: a required volume is unavailable", ErrMultiVolumeRAR)
	case errors.Is(err, rardecode.ErrDictionaryTooLarge):
		return fmt.Errorf("%w: decompression dictionary exceeds the configured limit", ErrUnsupportedRAR)
	default:
		if hasPassword {
			// RAR4 has no dedicated header password check hash; an incorrect password on
			// an encrypted RAR4 archive surfaces as a header CRC, file checksum, or decode error.
			msg := strings.ToLower(err.Error())
			if strings.Contains(msg, "password") ||
				strings.Contains(msg, "checksum") ||
				strings.Contains(msg, "corrupt") ||
				strings.Contains(msg, "bad header") ||
				strings.Contains(msg, "decode") ||
				strings.Contains(msg, "unexpected eof") {
				return ErrArchivePasswordInvalid
			}
		}
		return fmt.Errorf("%w: %v", ErrInvalidRAR, err)
	}
}

type rarReadTracker struct {
	mu      sync.Mutex
	openErr error
	ioErr   error
}

func (t *rarReadTracker) recordOpenErr(err error) {
	if t == nil || err == nil {
		return
	}
	t.mu.Lock()
	if t.openErr == nil {
		t.openErr = err
	}
	if t.ioErr == nil && isTransportOrContextError(err) {
		t.ioErr = err
	}
	t.mu.Unlock()
}

func (t *rarReadTracker) recordReadErr(err error) {
	if t == nil || err == nil || errors.Is(err, io.EOF) {
		return
	}
	if isTransportOrContextError(err) || isCryptDecryptionError(err) {
		t.mu.Lock()
		if t.ioErr == nil {
			t.ioErr = err
		}
		t.mu.Unlock()
	}
}

func (t *rarReadTracker) openError() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.openErr
}

func (t *rarReadTracker) transportErr() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ioErr
}

type remoteArchiveFS struct {
	ctx            context.Context
	book           database.Book
	store          *database.Store
	client         *oneonefive.Client
	webdav         *webdav.Manager
	gdrive         *gdrive.Manager
	cache          *cache.Manager
	logger         *slog.Logger
	indexSize      int64
	dataSize       int64
	dataMode       atomic.Bool
	calibratedSize atomic.Int64
	listTracker    *rarReadTracker

	openMu      sync.Mutex
	openCtx     context.Context
	openTracker *rarReadTracker
}

func newRemoteArchiveFS(
	ctx context.Context,
	book database.Book,
	store *database.Store,
	client *oneonefive.Client,
	webdavManager *webdav.Manager,
	gdriveManager *gdrive.Manager,
	cacheManager *cache.Manager,
	logger *slog.Logger,
	indexSize, dataSize int64,
) *remoteArchiveFS {
	if indexSize <= 0 {
		indexSize = 64 << 10
	}
	if dataSize <= 0 {
		dataSize = 1 << 20
	}
	return &remoteArchiveFS{
		ctx: ctx, book: book, store: store, client: client, webdav: webdavManager, gdrive: gdriveManager,
		cache: cacheManager, logger: logger, indexSize: indexSize, dataSize: dataSize,
		listTracker: &rarReadTracker{},
	}
}

func (r *remoteArchiveFS) UseDataBlocks() {
	r.dataMode.Store(true)
}

func (r *remoteArchiveFS) openFile(ctx context.Context, tracker *rarReadTracker, file *rardecode.File) (io.ReadCloser, error) {
	r.openMu.Lock()
	r.openCtx = ctx
	r.openTracker = tracker
	reader, err := file.Open()
	r.openCtx = nil
	r.openTracker = nil
	r.openMu.Unlock()
	return reader, err
}

func (r *remoteArchiveFS) Open(name string) (fs.File, error) {
	clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(name, "\\", "/")), "./")
	if clean != remoteRARName {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	blockSize := r.indexSize
	if r.dataMode.Load() {
		blockSize = r.dataSize
	}
	ctx := r.openCtx
	if ctx == nil {
		ctx = r.ctx
	}
	tracker := r.openTracker
	if tracker == nil {
		tracker = r.listTracker
	}
	book := r.book
	if sz := r.calibratedSize.Load(); sz > 0 {
		book.Size = sz
	}
	reader, actualSize, err := openBookReaderAtWithSize(
		ctx, book, r.store, r.client, r.webdav, r.gdrive, r.cache, r.logger, blockSize,
	)
	if err != nil {
		tracker.recordOpenErr(err)
		return nil, err
	}
	if actualSize > 0 {
		r.calibratedSize.Store(actualSize)
	}
	return &remoteArchiveFile{reader: reader, size: actualSize, name: remoteRARName, tracker: tracker}, nil
}

type remoteArchiveFile struct {
	reader  ReaderAtCloser
	size    int64
	offset  int64
	name    string
	tracker *rarReadTracker
}

func (r *remoteArchiveFile) Read(p []byte) (int, error) {
	n, err := r.reader.ReadAt(p, r.offset)
	r.offset += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		r.tracker.recordReadErr(err)
	}
	return n, err
}

func (r *remoteArchiveFile) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = r.size + offset
	default:
		return 0, fs.ErrInvalid
	}
	if next < 0 {
		return 0, fs.ErrInvalid
	}
	r.offset = next
	return next, nil
}

func (r *remoteArchiveFile) Stat() (fs.FileInfo, error) {
	return remoteArchiveFileInfo{name: r.name, size: r.size}, nil
}

func (r *remoteArchiveFile) Close() error {
	if r.reader != nil {
		return r.reader.Close()
	}
	return nil
}

type remoteArchiveFileInfo struct {
	name string
	size int64
}

func (r remoteArchiveFileInfo) Name() string       { return r.name }
func (r remoteArchiveFileInfo) Size() int64        { return r.size }
func (r remoteArchiveFileInfo) Mode() fs.FileMode  { return 0o444 }
func (r remoteArchiveFileInfo) ModTime() time.Time { return time.Time{} }
func (r remoteArchiveFileInfo) IsDir() bool        { return false }
func (r remoteArchiveFileInfo) Sys() any           { return nil }
