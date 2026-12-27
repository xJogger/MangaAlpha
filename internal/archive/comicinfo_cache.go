package archive

// INVARIANT(§4.3)

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwaples/rardecode/v2"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	ComicInfoParsed             = "parsed"
	ComicInfoAbsent             = "absent"
	ComicInfoSkippedSolid       = "skipped_solid"
	ComicInfoSkippedEncrypted   = "skipped_encrypted"
	ComicInfoSkippedUnsupported = "skipped_unsupported"
	maxComicInfoSize            = 512 << 10
	comicInfoFailureCooldown    = 10 * time.Minute
	maxComicInfoFailureEntries  = 1024
)

// ComicInfoParser converts a bounded archive entry into catalog fields.
type ComicInfoParser func(io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error)

type comicInfoHint struct {
	format      string
	name        string
	status      string
	zipEntry    *zip.File
	zipReader   *comicInfoZIPReader
	rarEntry    *rardecode.File
	rarFS       *remoteArchiveFS
	rarPassword bool
	epubMeta    *epubMetadata
}

type comicInfoKey struct {
	bookID, version string
}

type comicInfoJob struct {
	book, logical database.Book
	hint          comicInfoHint
	password      string
	scope         database.UserScope
	scoped        bool
}

type comicInfoCache struct {
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	queue      chan comicInfoJob
	mu         sync.Mutex
	pending    map[comicInfoKey]struct{}
	failed     map[comicInfoKey]time.Time
	extracting map[string]chan struct{}
	parser     ComicInfoParser
}

func (c *comicInfoCache) isFailedCooldownLocked(key comicInfoKey, now time.Time) bool {
	until, ok := c.failed[key]
	if !ok {
		return false
	}
	if now.Before(until) {
		return true
	}
	delete(c.failed, key)
	return false
}

func (c *comicInfoCache) recordFailureCooldown(key comicInfoKey) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failed == nil {
		c.failed = make(map[comicInfoKey]time.Time)
	}
	if len(c.failed) >= maxComicInfoFailureEntries {
		for k, until := range c.failed {
			if !now.Before(until) {
				delete(c.failed, k)
			}
		}
		if len(c.failed) >= maxComicInfoFailureEntries {
			clear(c.failed)
		}
	}
	c.failed[key] = now.Add(comicInfoFailureCooldown)
}

// zip.File retains its ReaderAt. Local header offsets are captured once from
// the Central Directory so dataOffset reads the 30-byte local file header
// completely lock-free, holding r.mu only while touching the r.offsets map.
type comicInfoZIPReader struct {
	io.ReaderAt
	mu           sync.Mutex
	offsets      map[*zip.File]int64
	localOffsets map[*zip.File]int64
	fallbackMu   sync.Mutex
}

func (r *comicInfoZIPReader) dataOffset(file *zip.File, source io.ReaderAt) (int64, error) {
	r.mu.Lock()
	if offset, ok := r.offsets[file]; ok {
		r.mu.Unlock()
		return offset, nil
	}
	r.mu.Unlock()

	if lhOff, ok := r.localOffsets[file]; ok && lhOff >= 0 {
		var lfh [30]byte
		if err := readFullAt(source, lfh[:], lhOff); err != nil {
			return 0, err
		}
		if binary.LittleEndian.Uint32(lfh[0:4]) != 0x04034b50 {
			return 0, zip.ErrFormat
		}
		fnameLen := int64(binary.LittleEndian.Uint16(lfh[26:28]))
		extraLen := int64(binary.LittleEndian.Uint16(lfh[28:30]))
		offset := lhOff + 30 + fnameLen + extraLen
		r.mu.Lock()
		if r.offsets == nil {
			r.offsets = make(map[*zip.File]int64)
		}
		r.offsets[file] = offset
		r.mu.Unlock()
		return offset, nil
	}

	tracker := &trackingReaderAt{base: source}
	r.fallbackMu.Lock()
	r.ReaderAt = tracker
	offset, err := file.DataOffset()
	r.ReaderAt = nil
	r.fallbackMu.Unlock()
	if err != nil {
		if tErr := tracker.transportErr(); tErr != nil {
			return 0, tErr
		}
		return 0, err
	}
	r.mu.Lock()
	if r.offsets == nil {
		r.offsets = make(map[*zip.File]int64)
	}
	r.offsets[file] = offset
	r.mu.Unlock()
	return offset, nil
}

type comicInfoHintKey struct{}
type suppressComicInfoKey struct{}

// WithoutComicInfoCaching is used for index-only work and speculative reads.
func WithoutComicInfoCaching(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressComicInfoKey{}, true)
}

func comicInfoEntry(name string) bool {
	return strings.EqualFold(path.Base(strings.ReplaceAll(name, "\\", "/")), "ComicInfo.xml")
}

func withComicInfoHint(ctx context.Context, hint *comicInfoHint) context.Context {
	if ctx.Value(suppressComicInfoKey{}) == true {
		return ctx
	}
	return context.WithValue(ctx, comicInfoHintKey{}, hint)
}

func (s *Service) startComicInfoCache() {
	ctx, cancel := context.WithCancel(context.Background())
	c := &comicInfoCache{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), queue: make(chan comicInfoJob, 32),
		pending: make(map[comicInfoKey]struct{}), failed: make(map[comicInfoKey]time.Time), extracting: make(map[string]chan struct{}),
	}
	s.comicInfo = c
	go func() {
		defer close(c.done)
		for c.ctx.Err() == nil {
			select {
			case <-c.ctx.Done():
				return
			case job := <-c.queue:
				ctx, cancel := context.WithTimeout(netlimit.WithLowPriority(c.ctx), 2*time.Minute)
				ctx = withLogicalBookContext(ctx, job.logical)
				if job.scoped {
					ctx = database.WithUserScope(ctx, job.scope)
				}
				if job.password != "" {
					ctx = WithExplicitArchivePassword(ctx, job.password)
				}
				_, _, bgErr := s.extractPhysicalComicInfo(ctx, job, false)
				key := comicInfoKey{job.book.ID, BookVersion(job.book)}
				if bgErr != nil && !isTransportOrContextError(bgErr) && !isCryptDecryptionError(bgErr) && !errors.Is(bgErr, sql.ErrNoRows) {
					c.recordFailureCooldown(key)
				}
				cancel()
				c.mu.Lock()
				delete(c.pending, key)
				c.mu.Unlock()
			}
		}
	}()
}

func (s *Service) SetComicInfoParser(parser ComicInfoParser) {
	s.comicInfo.mu.Lock()
	defer s.comicInfo.mu.Unlock()
	s.comicInfo.parser = parser
}

func (s *Service) queueComicInfo(ctx context.Context, book, logical database.Book, hint comicInfoHint, readErr error) {
	c := s.comicInfo
	if c == nil || c.ctx.Err() != nil || ctx.Value(suppressComicInfoKey{}) == true || hint.format == formatVirtual || IsPDF(book.Name) {
		return
	}
	isEPUB := IsEPUB(book.Name)
	switch {
	case errors.Is(readErr, ErrSolidRAR):
		hint.status = ComicInfoSkippedSolid
	case isArchivePasswordError(readErr), errors.Is(readErr, ErrEPUBDRMUnsupported):
		hint.status = ComicInfoSkippedEncrypted
	case isEPUB && errors.Is(readErr, ErrEPUBReflowUnsupported):
		// Still backfill OPF metadata collected during the first open of a reflow EPUB.
	case errors.Is(readErr, ErrVirtualRemoteBook):
		return
	case readErr != nil:
		return
	}
	password, _ := explicitArchivePasswordFromContext(ctx)
	scope, scoped := database.UserScopeFromContext(ctx)
	key := comicInfoKey{book.ID, BookVersion(book)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.pending[key]; exists || c.isFailedCooldownLocked(key, time.Now()) || (!isEPUB && c.parser == nil) {
		return
	}
	select {
	case c.queue <- comicInfoJob{book: book, logical: logical, hint: hint, password: password, scope: scope, scoped: scoped}:
		c.pending[key] = struct{}{}
	default:
	}
}

func comicInfoTerminal(status string) bool {
	return status == ComicInfoParsed || status == ComicInfoAbsent || status == ComicInfoSkippedSolid ||
		status == ComicInfoSkippedUnsupported
}

// ExtractBookComicInfo reads the embedded metadata for an explicitly selected book.
func (s *Service) ExtractBookComicInfo(ctx context.Context, book database.Book) (string, error) {
	status, _, err := s.ExtractBookComicInfoWithOptions(ctx, book, false)
	return status, err
}

// ExtractBookComicInfoWithOptions also reports whether metadata was newly parsed.
func (s *Service) ExtractBookComicInfoWithOptions(ctx context.Context, book database.Book, force bool) (string, bool, error) {
	ctx = WithPhysicalArchiveOnly(withLogicalBookContext(ctx, book))
	candidates, _, err := s.resolveCandidates(ctx, book)
	if errors.Is(err, ErrVirtualRemoteBook) {
		return ComicInfoSkippedUnsupported, false, nil
	}
	if err != nil {
		return "", false, err
	}
	for i, physical := range candidates {
		if physical.LibraryID != book.LibraryID && !s.store.IsLibraryEnabled(ctx, physical.LibraryID) {
			continue
		}
		status, changed, err := s.extractPhysicalComicInfo(ctx, comicInfoJob{book: physical, logical: book}, force)
		if errors.Is(err, ErrVirtualRemoteBook) {
			return ComicInfoSkippedUnsupported, false, nil
		}
		if i == len(candidates)-1 || !shouldFallbackReplica(err) {
			return status, changed, err
		}
	}
	return "", false, sql.ErrNoRows
}

func (c *comicInfoCache) claim(ctx context.Context, id string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if prev := c.extracting[id]; prev != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-prev:
			}
			continue
		}
		done := make(chan struct{})
		c.extracting[id] = done
		c.mu.Unlock()
		return func() {
			c.mu.Lock()
			delete(c.extracting, id)
			close(done)
			c.mu.Unlock()
		}, nil
	}
}

func (s *Service) extractPhysicalComicInfo(ctx context.Context, job comicInfoJob, force bool) (string, bool, error) {
	ctx = withServiceLifecycle(ctx, s.lifecycle)
	book := job.book
	release, err := s.comicInfo.claim(ctx, book.ID)
	if err != nil {
		return "", false, err
	}
	defer release()
	// Recheck the catalog before opening a queued book or committing to its version.
	checkVersion := func() error {
		if _, err := s.store.BookByID(ctx, job.logical.ID); err != nil {
			return err
		}
		if book.LibraryID != job.logical.LibraryID && !s.store.IsLibraryEnabled(ctx, book.LibraryID) {
			return sql.ErrNoRows
		}
		current, err := s.store.BookByIDAny(ctx, book.ID)
		if err == nil && BookVersion(current) != BookVersion(book) {
			return sql.ErrNoRows
		}
		return err
	}
	if book.Size <= 0 || book.NeedSizeCalibration {
		if refreshed := s.refreshCalibratedBook(ctx, book); refreshed.Size > 0 && refreshed.FileID == book.FileID && refreshed.SHA1 == book.SHA1 {
			book = refreshed
		}
	}
	if err := checkVersion(); err != nil {
		return "", false, err
	}
	version := BookVersion(book)
	current, _, err := s.store.BookMetadataByID(ctx, book.ID)
	if err != nil {
		return "", false, err
	}
	if !force && current.ComicInfoVersion == version && comicInfoTerminal(current.ComicInfoStatus) {
		if job.logical.ID != "" && job.logical.ID != book.ID {
			return s.syncLogicalBookFromPhysical(ctx, job, version, current)
		}
		return current.ComicInfoStatus, false, nil
	}
	var raw []byte
	var epubMeta *epubMetadata
	status := job.hint.status
	if IsPDF(book.Name) {
		status = ComicInfoSkippedUnsupported
	}
	if status == "" && IsEPUB(book.Name) {
		if job.hint.epubMeta != nil {
			copied := *job.hint.epubMeta
			epubMeta = &copied
		} else {
			parsed, epErr := s.epub.readMetadata(ctx, book)
			switch {
			case errors.Is(epErr, ErrEPUBDRMUnsupported):
				status = ComicInfoSkippedEncrypted
			case errors.Is(epErr, ErrVirtualRemoteBook):
				return ComicInfoSkippedUnsupported, false, nil
			case epErr != nil:
				return "", false, epErr
			case !parsed.hasAny():
				status = ComicInfoAbsent
			default:
				epubMeta = &parsed
			}
		}
		if status == "" && (epubMeta == nil || !epubMeta.hasAny()) {
			status = ComicInfoAbsent
		}
	} else if status == "" {
		if job.hint.format != "" && job.hint.name == "" {
			status = ComicInfoAbsent
		} else {
			raw, err = s.readComicInfo(ctx, book, job.hint)
			switch {
			case errors.Is(err, ErrSolidRAR):
				status = ComicInfoSkippedSolid
			case isArchivePasswordError(err):
				status = ComicInfoSkippedEncrypted
			case errors.Is(err, ErrVirtualRemoteBook):
				return ComicInfoSkippedUnsupported, false, nil
			case errors.Is(err, ErrUnsupportedArchive), errors.Is(err, ErrMultiVolumeRAR):
				status = ComicInfoSkippedUnsupported
			case err != nil:
				return "", false, err
			case raw == nil:
				status = ComicInfoAbsent
			}
		}
	}
	if book.Size <= 0 || book.NeedSizeCalibration {
		if refreshed := s.refreshCalibratedBook(ctx, book); refreshed.Size > 0 && refreshed.FileID == book.FileID && refreshed.SHA1 == book.SHA1 {
			book = refreshed
			version = BookVersion(book)
		}
	}
	if err := checkVersion(); err != nil {
		return "", false, err
	}
	if status != "" {
		if current.ComicInfoVersion != version || current.ComicInfoStatus != status {
			if err := s.store.SetBookComicInfoSentinel(ctx, book.ID, version, status); err != nil {
				return status, false, err
			}
		}
		if job.logical.ID != "" && job.logical.ID != book.ID {
			if err := s.syncLogicalBookSentinel(ctx, job.logical.ID, version, status); err != nil {
				return status, false, err
			}
		}
		return status, false, nil
	}
	if epubMeta != nil {
		bookMeta, seriesMeta := epubMeta.toScrapedMetadata()
		if err := s.persistScrapedComicInfo(ctx, job, version, bookMeta, seriesMeta, force); err != nil {
			return "", false, err
		}
		return ComicInfoParsed, true, nil
	}
	if err := s.persistComicInfo(ctx, job, version, raw, force); err != nil {
		return "", false, err
	}
	return ComicInfoParsed, true, nil
}

func (s *Service) readComicInfo(ctx context.Context, book database.Book, hint comicInfoHint) ([]byte, error) {
	format := hint.format
	if format == "" {
		format = s.effectiveFormat(ctx, book)
	}
	read := func(format string) ([]byte, error) {
		switch format {
		case formatZIP:
			return s.zip.readComicInfo(ctx, book, hint)
		case formatRAR:
			return s.rar.readComicInfo(ctx, book, hint)
		default:
			return nil, ErrUnsupportedArchive
		}
	}
	raw, err := read(format)
	if hint.format == "" && (errors.Is(err, ErrInvalidZIP) || errors.Is(err, ErrInvalidRAR)) {
		if detected := s.detectMagicFormat(ctx, book); detected != "" && detected != format {
			return read(detected)
		}
	}
	return raw, err
}

func findZIPComicInfoEntry(files []*zip.File) *zip.File {
	for _, file := range files {
		if !file.FileInfo().IsDir() && comicInfoEntry(decodeArchiveEntryName(file.Name)) {
			return file
		}
	}
	return nil
}

func (z *ZIPService) readComicInfo(ctx context.Context, book database.Book, hint comicInfoHint) ([]byte, error) {
	blockSize := z.store.Int64Setting(ctx, "range_block_size", 1<<20)
	readerAt, size, err := openBookReaderAtWithSize(ctx, book, z.store, z.client, z.webdav, z.gdrive, z.cache, z.logger, blockSize)
	if err != nil {
		return nil, err
	}
	defer readerAt.Close()
	if size > 0 && size != book.Size {
		book.Size = size
	}
	entry := hint.zipEntry
	zipReader := hint.zipReader
	if entry == nil {
		key := comicInfoKey{book.ID, bookVersion(book)}
		dir, ok := z.findDirectory(key)
		if !ok {
			dir, err = loadZIPDirectory(key, readerAt, size)
			if err != nil {
				return nil, err
			}
			z.rememberDirectory(dir)
		}
		zipReader = dir.source
		entry = findZIPComicInfoEntry(dir.reader.File)
	}
	if entry == nil {
		return nil, nil
	}
	if entry.UncompressedSize64 > maxComicInfoSize || entry.CompressedSize64 > 2*maxComicInfoSize {
		return nil, ErrPageTooLarge
	}
	encrypted, scheme, method, check, ae, err := inspectZIPEntryCrypto(entry)
	if err != nil {
		return nil, err
	}
	var candidates []database.ArchivePasswordCandidate
	if encrypted {
		candidates, _, err = resolveArchivePasswordCandidates(ctx, z.store, book)
		if err != nil {
			return nil, err
		}
		if len(candidates) == 0 {
			return nil, ErrArchivePasswordRequired
		}
	}
	var offset int64
	if zipReader != nil {
		offset, err = zipReader.dataOffset(entry, readerAt)
	} else {
		offset, err = entry.DataOffset()
	}
	if err != nil {
		return nil, err
	}
	item := PageEntry{
		UncompressedSize: entry.UncompressedSize64, Method: method, CRC32: entry.CRC32,
		Encrypted: encrypted, EncScheme: scheme, EncCheckByte: check, EncAEVersion: ae,
	}
	if offset < 0 || offset > size || entry.CompressedSize64 > uint64(size-offset) {
		return nil, ErrInvalidZIP
	}
	compressed := make([]byte, int(entry.CompressedSize64))
	if err := readFullAt(readerAt, compressed, offset); err != nil {
		return nil, err
	}
	if !encrypted {
		return decodeZIPEntryBytes(compressed, item, maxComicInfoSize, "")
	}
	for _, candidate := range candidates {
		data, err := decodeZIPEntryBytes(compressed, item, maxComicInfoSize, candidate.Password)
		if !isArchivePasswordError(err) {
			return data, err
		}
	}
	return nil, ErrArchivePasswordInvalid
}

func rarComicInfoEntry(files []*rardecode.File, name string) (PageEntry, error) {
	var entry PageEntry
	for i, file := range files {
		if err := validateRARFile(file); err != nil {
			return PageEntry{}, err
		}
		if entry.Name != "" || file.IsDir {
			continue
		}
		entryName := decodeArchiveEntryName(file.Name)
		if comicInfoEntry(entryName) && (name == "" || name == entryName || sameArchiveEntryName(file.Name, name)) {
			entry = PageEntry{
				Name: entryName, ArchiveIndex: i, UncompressedSize: uint64(file.UnPackedSize),
				CompressedSize: uint64(file.PackedSize), Encrypted: file.Encrypted || file.HeaderEncrypted,
			}
		}
	}
	return entry, nil
}

func (r *RARService) readComicInfo(ctx context.Context, book database.Book, hint comicInfoHint) ([]byte, error) {
	if file := hint.rarEntry; file != nil {
		entry := PageEntry{
			Name: decodeArchiveEntryName(file.Name), UncompressedSize: uint64(file.UnPackedSize),
			Encrypted: file.Encrypted || file.HeaderEncrypted,
		}
		if entry.UncompressedSize > maxComicInfoSize {
			return nil, ErrPageTooLarge
		}
		data, err := readRARFile(ctx, hint.rarFS, file, entry, maxComicInfoSize, hint.rarPassword)
		if !isArchivePasswordError(err) || !hint.rarPassword {
			return data, err
		}
	}
	candidates, explicit, err := resolveArchivePasswordCandidates(ctx, r.store, book)
	if err != nil {
		return nil, err
	}
	if !explicit {
		candidates = append(candidates, database.ArchivePasswordCandidate{})
	}
	for _, candidate := range candidates {
		files, remote, err := r.listFilesWithPassword(ctx, book, candidate.Password)
		if isArchivePasswordError(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entry, err := rarComicInfoEntry(files, hint.name)
		if err != nil {
			return nil, err
		}
		if candidate.Password == "" {
			for _, file := range files {
				if file.Encrypted || file.HeaderEncrypted {
					return nil, ErrArchivePasswordRequired
				}
			}
		}
		if entry.Name == "" {
			return nil, nil
		}
		if entry.UncompressedSize > maxComicInfoSize {
			return nil, ErrPageTooLarge
		}
		data, err := readRARFileEntry(ctx, remote, files, entry, maxComicInfoSize, candidate.Password != "")
		if !isArchivePasswordError(err) {
			return data, err
		}
	}
	return nil, ErrArchivePasswordInvalid
}

func (s *Service) syncLogicalSeriesFromPhysical(ctx context.Context, physicalSeriesID, logicalSeriesID string) error {
	if physicalSeriesID == "" || logicalSeriesID == "" || physicalSeriesID == logicalSeriesID {
		return nil
	}
	physSeries, err := s.store.SeriesByIDAny(ctx, physicalSeriesID, true)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	physMeta, err := s.store.SeriesMetadataByID(ctx, physSeries)
	if err != nil {
		return err
	}
	patch := database.SeriesComicInfoBackfill{
		Publisher:        physMeta.Publisher,
		ReadingDirection: physMeta.ReadingDirection,
		Language:         physMeta.Language,
		Summary:          physMeta.Summary,
		IsNSFW:           physMeta.IsNSFW,
	}
	if patch.Publisher == "" && patch.ReadingDirection == "" && patch.Language == "" && patch.Summary == "" && !patch.IsNSFW {
		return nil
	}
	return s.store.BackfillSeriesMetadataFromComicInfo(ctx, logicalSeriesID, patch)
}

func (s *Service) syncLogicalBookFromPhysical(ctx context.Context, job comicInfoJob, version string, physical database.BookMetadata) (string, bool, error) {
	logicalID := job.logical.ID
	logicalMeta, _, err := s.store.BookMetadataByID(ctx, logicalID)
	if err != nil {
		return "", false, err
	}
	if logicalMeta.ComicInfoVersion == version && comicInfoTerminal(logicalMeta.ComicInfoStatus) &&
		logicalMeta.ComicInfoStatus == physical.ComicInfoStatus {
		return physical.ComicInfoStatus, false, nil
	}
	if physical.ComicInfoStatus != ComicInfoParsed {
		return physical.ComicInfoStatus, false, s.store.SetBookComicInfoSentinel(ctx, logicalID, version, physical.ComicInfoStatus)
	}
	if err := s.syncLogicalSeriesFromPhysical(ctx, job.book.SeriesID, job.logical.SeriesID); err != nil {
		return "", false, err
	}
	meta := database.BookScrapedMetadata{
		Title:            physical.Title,
		Summary:          physical.Summary,
		Number:           physical.Number,
		NumberSort:       physical.NumberSort,
		ReleaseDate:      physical.ReleaseDate,
		ISBN:             physical.ISBN,
		BgmIsNSFW:        physical.BgmIsNSFW,
		SeriesGroup:      physical.SeriesGroup,
		StoryArc:         physical.StoryArc,
		StoryArcNumber:   physical.StoryArcNumber,
		ComicInfoVersion: version,
		ComicInfoStatus:  physical.ComicInfoStatus,
	}
	if len(physical.Authors) > 0 {
		meta.Authors = slices.Clone(physical.Authors)
	}
	if len(physical.Tags) > 0 {
		meta.Tags = slices.Clone(physical.Tags)
	}
	if len(physical.Links) > 0 {
		meta.Links = slices.Clone(physical.Links)
	}
	updated, err := s.syncLogicalBookMetadata(ctx, logicalID, version, meta)
	return physical.ComicInfoStatus, updated, err
}

func (s *Service) syncLogicalBookMetadata(ctx context.Context, logicalID, version string, meta database.BookScrapedMetadata) (bool, error) {
	err := s.store.BackfillBookComicInfo(ctx, logicalID, meta, false)
	if errors.Is(err, database.ErrMetadataChanged) || errors.Is(err, database.ErrBookBangumiNSFWConflict) {
		return false, s.syncLogicalBookSentinel(ctx, logicalID, version, meta.ComicInfoStatus)
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) syncLogicalBookSentinel(ctx context.Context, logicalID, version, status string) error {
	logicalMeta, _, err := s.store.BookMetadataByID(ctx, logicalID)
	if err != nil {
		return err
	}
	if logicalMeta.ComicInfoVersion == version && logicalMeta.ComicInfoStatus == status {
		return nil
	}
	return s.store.SetBookComicInfoSentinel(ctx, logicalID, version, status)
}

func (s *Service) persistComicInfo(ctx context.Context, job comicInfoJob, version string, raw []byte, force bool) error {
	s.comicInfo.mu.Lock()
	parser := s.comicInfo.parser
	s.comicInfo.mu.Unlock()
	if parser == nil {
		return errors.New("ComicInfo parser is not configured")
	}
	meta, series, err := parser(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return s.persistScrapedComicInfo(ctx, job, version, meta, series, force)
}

func (s *Service) persistScrapedComicInfo(
	ctx context.Context,
	job comicInfoJob,
	version string,
	meta database.BookScrapedMetadata,
	series database.SeriesComicInfoBackfill,
	force bool,
) error {
	if err := s.store.BackfillSeriesMetadataFromComicInfo(ctx, job.book.SeriesID, series); err != nil {
		return err
	}
	if job.logical.SeriesID != "" && job.logical.SeriesID != job.book.SeriesID {
		if err := s.store.BackfillSeriesMetadataFromComicInfo(ctx, job.logical.SeriesID, series); err != nil {
			return err
		}
	}
	meta.ComicInfoVersion, meta.ComicInfoStatus = version, ComicInfoParsed
	if err := s.store.BackfillBookComicInfo(ctx, job.book.ID, meta, force); err != nil {
		return err
	}
	if job.logical.ID != "" && job.logical.ID != job.book.ID {
		if _, err := s.syncLogicalBookMetadata(ctx, job.logical.ID, version, meta); err != nil {
			return err
		}
	}
	return nil
}
