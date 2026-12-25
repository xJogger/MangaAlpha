package kobo

// INVARIANT(§5.1, §5.4)

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

const (
	SettingAutoPreconvertEnabled = "kobo_auto_preconvert_enabled"
	AutoPreconvertWindowSize     = 10
	failedCooldownDuration       = time.Hour
	maxFailedCooldownEntries     = 2048
)

// Has reports whether a cached KePub artifact currently exists on disk without
// touching LRU timestamps or opening any comic archive.
func (c *Cache) Has(key CacheKey) bool {
	_, ok := c.Stat(key)
	return ok
}

// MaxBytes returns the configured Kobo cache capacity in bytes.
func (c *Cache) MaxBytes() int64 {
	if c == nil {
		return 0
	}
	return c.Stats().MaxBytes
}

type Service struct {
	store      *database.Store
	archive    *archive.Service
	Cache      *Cache
	Queue      *Queue
	UploadsDir string

	bgMu     sync.Mutex
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgClosed bool
	bgWg     sync.WaitGroup

	cooldownMu         sync.Mutex
	failedCooldown     map[CacheKey]time.Time
	failedPasswordKeys map[CacheKey]struct{}
	nowFunc            func() time.Time

	hookMu                 sync.RWMutex
	firstPageThumbnailHook func(ctx context.Context, book database.Book, page1 []byte)
}

func NewService(ctx context.Context, dataDir string, store *database.Store, archives *archive.Service) (*Service, error) {
	maxBytes := store.Int64Setting(ctx, "kobo_cache_max_bytes", DefaultCacheMaxBytes)
	if gib := store.Int64Setting(ctx, "kobo_cache_max_gib", 0); gib > 0 && gib <= (1<<63-1)>>30 {
		maxBytes = gib << 30
	}
	cache, err := NewCache(filepath.Join(dataDir, "kobo-cache"), maxBytes)
	if err != nil {
		return nil, err
	}
	uploads := filepath.Join(dataDir, uploadsDirName)
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		return nil, err
	}
	queue := NewQueue(cache, store.Float64Setting(ctx, "kobo_convert_qps", DefaultConversionQPS))
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		store: store, archive: archives, Cache: cache, Queue: queue, UploadsDir: uploads,
		bgCtx: bgCtx, bgCancel: bgCancel,
		failedCooldown:     make(map[CacheKey]time.Time),
		failedPasswordKeys: make(map[CacheKey]struct{}),
	}, nil
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFunc != nil {
		return s.nowFunc().UTC()
	}
	return time.Now().UTC()
}

// SetFirstPageThumbnailHook registers an optional best-effort callback invoked
// after a comic KePub conversion commits successfully with the captured first
// page image bytes, avoiding any extra unpack of the source archive.
func (s *Service) SetFirstPageThumbnailHook(fn func(ctx context.Context, book database.Book, page1 []byte)) {
	if s == nil {
		return
	}
	s.hookMu.Lock()
	s.firstPageThumbnailHook = fn
	s.hookMu.Unlock()
}

func (s *Service) firstPageHook() func(ctx context.Context, book database.Book, page1 []byte) {
	if s == nil {
		return nil
	}
	s.hookMu.RLock()
	fn := s.firstPageThumbnailHook
	s.hookMu.RUnlock()
	return fn
}

const maxCachedComicCoverBytes = 16 << 20

// ReadCachedComicCover reads OEBPS/images/1.jpg or OEBPS/images/1.png from an already-cached
// .kepub.epub artifact in kobo-cache without opening the source archive or
// triggering conversion.
func (s *Service) ReadCachedComicCover(book database.Book, device database.KoboDevice) ([]byte, bool) {
	if s == nil || s.Cache == nil || book.ID == "" || archive.IsEPUB(book.Name) {
		return nil, false
	}
	file, ok := s.Cache.Get(ComicCacheKey(book, device))
	if !ok || file == "" {
		return nil, false
	}
	zr, err := zip.OpenReader(file)
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	for _, entry := range zr.File {
		if entry.Name != "OEBPS/images/1.jpg" && entry.Name != "OEBPS/images/1.png" {
			continue
		}
		data, err := readEPUBEntry(entry, maxCachedComicCoverBytes)
		if err != nil || len(data) == 0 {
			return nil, false
		}
		return data, true
	}
	return nil, false
}

func classifyPreconvertHardError(err error) (hard bool, passwordErr bool) {
	if err == nil {
		return false, false
	}
	// Never enter cooldown for transient cancellations, timeouts, queue shutdown, or transport failures.
	if errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrQueueClosed) ||
		errors.Is(err, ErrCacheCleared) ||
		errors.Is(err, archive.ErrRangeNotSupported) ||
		errors.Is(err, webdav.ErrRangeNotSupported) ||
		errors.Is(err, webdav.ErrAuthFailed) ||
		errors.Is(err, webdav.ErrNotFound) {
		return false, false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false, false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return false, false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return false, false
	}
	if errors.Is(err, archive.ErrArchivePasswordRequired) ||
		errors.Is(err, archive.ErrArchivePasswordInvalid) ||
		errors.Is(err, archive.ErrEncryptedRAR) ||
		errors.Is(err, archive.ErrEncryptedPDF) {
		return true, true
	}
	if errors.Is(err, ErrCacheTooLarge) ||
		errors.Is(err, archive.ErrPageTooLarge) ||
		errors.Is(err, archive.ErrInvalidZIP) ||
		errors.Is(err, archive.ErrUnsupportedZIP) ||
		errors.Is(err, archive.ErrInvalidRAR) ||
		errors.Is(err, archive.ErrSolidRAR) ||
		errors.Is(err, archive.ErrMultiVolumeRAR) ||
		errors.Is(err, archive.ErrUnsupportedRAR) ||
		errors.Is(err, archive.ErrInvalidPDF) ||
		errors.Is(err, archive.ErrInvalidEPUB) ||
		errors.Is(err, archive.ErrEPUBDRMUnsupported) ||
		errors.Is(err, archive.ErrEPUBReflowUnsupported) ||
		errors.Is(err, archive.ErrUnsupportedArchive) ||
		errors.Is(err, archive.ErrVirtualRemoteBook) ||
		errors.Is(err, image.ErrFormat) ||
		errors.Is(err, ErrComicHasNoPages) {
		return true, false
	}
	return false, false
}

func (s *Service) recordFailedCooldown(key CacheKey, passwordErr bool) {
	if s == nil {
		return
	}
	now := s.now()
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	if s.failedCooldown == nil {
		s.failedCooldown = make(map[CacheKey]time.Time)
	}
	if _, exists := s.failedCooldown[key]; !exists && len(s.failedCooldown) >= maxFailedCooldownEntries {
		for k, until := range s.failedCooldown {
			if !until.After(now) {
				delete(s.failedCooldown, k)
				delete(s.failedPasswordKeys, k)
			}
		}
		for len(s.failedCooldown) >= maxFailedCooldownEntries {
			var oldestKey CacheKey
			var oldestUntil time.Time
			first := true
			for k, until := range s.failedCooldown {
				if first || until.Before(oldestUntil) || (until.Equal(oldestUntil) &&
					(k.BookID < oldestKey.BookID || (k.BookID == oldestKey.BookID && k.ProfileHash < oldestKey.ProfileHash))) {
					oldestKey = k
					oldestUntil = until
					first = false
				}
			}
			if first {
				break
			}
			delete(s.failedCooldown, oldestKey)
			delete(s.failedPasswordKeys, oldestKey)
		}
	}
	s.failedCooldown[key] = now.Add(failedCooldownDuration)
	if passwordErr {
		if s.failedPasswordKeys == nil {
			s.failedPasswordKeys = make(map[CacheKey]struct{})
		}
		s.failedPasswordKeys[key] = struct{}{}
	} else {
		delete(s.failedPasswordKeys, key)
	}
}

// ClearCooldown removes a specific CacheKey from the background failure cooldown table.
func (s *Service) ClearCooldown(key CacheKey) {
	if s == nil {
		return
	}
	s.cooldownMu.Lock()
	delete(s.failedCooldown, key)
	delete(s.failedPasswordKeys, key)
	s.cooldownMu.Unlock()
}

// ClearBookCooldown removes all cooldown entries associated with bookID.
func (s *Service) ClearBookCooldown(bookID string) {
	if s == nil || bookID == "" {
		return
	}
	s.cooldownMu.Lock()
	for k := range s.failedCooldown {
		if k.BookID == bookID {
			delete(s.failedCooldown, k)
			delete(s.failedPasswordKeys, k)
		}
	}
	s.cooldownMu.Unlock()
}

func (s *Service) pruneAndInvalidateCooldowns(ctx context.Context) {
	if s == nil {
		return
	}
	now := s.now()
	s.cooldownMu.Lock()
	for k, until := range s.failedCooldown {
		if !until.After(now) {
			delete(s.failedCooldown, k)
			delete(s.failedPasswordKeys, k)
		}
	}
	hasPasswordCooldowns := len(s.failedPasswordKeys) > 0
	s.cooldownMu.Unlock()

	if !hasPasswordCooldowns || s.store == nil {
		return
	}
	latestPwAt, err := s.store.LatestArchivePasswordUpdatedAt(ctx)
	if err != nil || latestPwAt.IsZero() {
		return
	}
	s.cooldownMu.Lock()
	for k := range s.failedPasswordKeys {
		until, ok := s.failedCooldown[k]
		if !ok || latestPwAt.After(until.Add(-failedCooldownDuration)) {
			delete(s.failedCooldown, k)
			delete(s.failedPasswordKeys, k)
		}
	}
	s.cooldownMu.Unlock()
}

func (s *Service) isInFailedCooldown(key CacheKey) bool {
	if s == nil {
		return false
	}
	now := s.now()
	s.cooldownMu.Lock()
	defer s.cooldownMu.Unlock()
	until, ok := s.failedCooldown[key]
	if !ok {
		return false
	}
	if !until.After(now) {
		delete(s.failedCooldown, key)
		delete(s.failedPasswordKeys, key)
		return false
	}
	return true
}

func (s *Service) Stop() {
	s.bgMu.Lock()
	s.bgClosed = true
	cancel := s.bgCancel
	s.bgMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.Queue.Stop()
}

func (s *Service) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.bgWg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.Queue.Wait(ctx)
}

func (s *Service) Close() {
	s.Stop()
	s.bgWg.Wait()
	s.Queue.Close()
}

func (s *Service) deviceContext(ctx context.Context, deviceID string) (context.Context, database.KoboDevice, error) {
	device, err := s.store.KoboDeviceByID(ctx, deviceID)
	if err != nil {
		return nil, database.KoboDevice{}, err
	}
	user, err := s.store.UserByID(ctx, device.UserID)
	if err != nil {
		return nil, database.KoboDevice{}, err
	}
	if !user.Enabled {
		return nil, database.KoboDevice{}, sql.ErrNoRows
	}
	scope := user.Scope()
	if requested, ok := database.UserScopeFromContext(ctx); ok {
		scope.AllowNSFW = scope.AllowNSFW && requested.AllowNSFW
		scope.ShowNSFW = scope.ShowNSFW && requested.ShowNSFW
		// Preserve a narrower authenticated scope when the caller supplies one.
		if !requested.AllLibraries && !requested.IsAdmin {
			filtered := make([]string, 0, len(requested.AllowedLibraryIDs))
			for _, id := range requested.AllowedLibraryIDs {
				if scope.AllowsLibrary(id) {
					filtered = append(filtered, id)
				}
			}
			scope = intersectedScope(scope, filtered)
		}
		for id := range requested.HiddenLibraries {
			scope.HiddenLibraries[id] = struct{}{}
		}
	}
	return database.WithUserScope(ctx, scope), device, nil
}

// Build a scope with fresh library lookup state when restricting a whitelist.
func intersectedScope(scope database.UserScope, libraries []string) database.UserScope {
	return database.UserScope{UserID: scope.UserID, Username: scope.Username, AllowNSFW: scope.AllowNSFW,
		ShowNSFW: scope.ShowNSFW, AllowedLibraryIDs: libraries, HiddenLibraries: scope.HiddenLibraries}
}

func comicTitle(book database.Book) string {
	return database.StripArchiveExt(book.Name)
}

func comicCacheKeyWithVersion(book database.Book, bookVer string, device database.KoboDevice) CacheKey {
	revision := hashRevision(bookVer, comicTitle(book), "comic-kepub-v2")
	if ComicSplitsSpreads(device) {
		revision = hashRevision(revision, "comic-page-map-v2")
	}
	return CacheKey{BookID: book.ID, ProfileHash: ProfileHash(device), Revision: revision}
}

// ComicCacheKey returns the unified conversion cache key for a comic book and
// device profile. Series display metadata (title, authors, summary, language,
// sort number) is intentionally excluded so metadata edits never invalidate
// cached .kepub.epub artifacts on disk.
func ComicCacheKey(book database.Book, device database.KoboDevice) CacheKey {
	return comicCacheKeyWithVersion(book, archive.BookVersion(book), device)
}

// ComicDownloadFormat returns the Kobo DownloadUrls.Format value for a catalog book.
func ComicDownloadFormat(book database.Book) string {
	if !archive.IsEPUB(book.Name) {
		return "EPUB3FL"
	}
	if book.EPUBLayout == database.EPUBLayoutComic {
		return "EPUB3FL"
	}
	if archive.IsKEPUBFileName(book.Name) {
		return "KEPUB"
	}
	return "EPUB3"
}

func normalizeKoboAuthors(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, author := range raw {
		name := strings.TrimSpace(author)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func comicMetadataFingerprint(book database.Book, meta database.KoboSeriesMeta) string {
	authors := normalizeKoboAuthors(meta.Authors)
	authorsJSON, _ := json.Marshal(authors)
	return hashRevision(
		"kobo-meta-v2",
		strings.TrimSpace(meta.Title),
		string(authorsJSON),
		strings.TrimSpace(meta.Summary),
		strings.TrimSpace(meta.Language),
		strconv.FormatFloat(book.NumberSort, 'f', -1, 64),
		ComicDownloadFormat(book),
	)
}

// CachedComicPageMap maps generated pages (slice index + 1) to source pages.
func (s *Service) CachedComicPageMap(ctx context.Context, book database.Book, device database.KoboDevice) []int {
	return s.CachedComicPageMaps(ctx, []database.Book{book}, device, true)[book.ID]
}

// CachedComicPageMaps loads mappings for a sync page in one database query.
func (s *Service) CachedComicPageMaps(ctx context.Context, books []database.Book, device database.KoboDevice, backfill bool) map[string][]int {
	keys := make(map[string]CacheKey, len(books))
	names := make([]string, 0, len(books))
	for _, book := range books {
		if archive.IsEPUB(book.Name) {
			continue
		}
		if !ComicSplitsSpreads(device) && book.PageCount > 0 {
			continue
		}
		key := ComicCacheKey(book, device)
		name := key.filename()
		keys[name] = key
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	stored, _ := s.store.KoboComicPageMaps(ctx, names)
	maps := make(map[string][]int, len(keys))
	for name, key := range keys {
		pages := stored[name]
		if len(pages) == 0 {
			if file, ok := s.Cache.Get(key); ok {
				pages = readComicPageMap(file)
				if backfill && len(pages) > 0 {
					_ = s.store.SaveKoboComicPageMap(ctx, name, key.BookID, pages)
				}
			}
		}
		maps[key.BookID] = pages
	}
	return maps
}

func hashRevision(parts ...string) string {
	encoded, _ := json.Marshal(parts)
	hash := sha256.Sum256(encoded)
	return hex.EncodeToString(hash[:])
}

// EnqueueSyncedBooks queues only metadata-selected books. The job checks
// opt-in and visibility again immediately before opening the archive.
func (s *Service) EnqueueSyncedBooks(ctx context.Context, deviceID string) error {
	ctx, device, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return err
	}
	if _, err := ResolveModel(device); err != nil {
		return err
	}
	books, err := s.store.ListKoboSyncedBooksForDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	_, err = s.enqueueComics(ctx, device, books, false)
	return err
}

func (s *Service) autoPreconvertEnabled(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return false
	}
	raw, err := s.store.GetSetting(ctx, SettingAutoPreconvertEnabled)
	if err != nil {
		return true
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "false", "0":
		return false
	case "true", "1":
		return true
	default:
		if parsed, parseErr := strconv.ParseBool(trimmed); parseErr == nil {
			return parsed
		}
		return true
	}
}

func (s *Service) userScopedContext(ctx context.Context, userID string) (context.Context, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, sql.ErrNoRows
	}
	if requested, ok := database.UserScopeFromContext(ctx); ok && requested.UserID != userID {
		return nil, sql.ErrNoRows
	}
	user, err := s.store.UserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.Enabled {
		return nil, sql.ErrNoRows
	}
	scope := user.Scope()
	if requested, ok := database.UserScopeFromContext(ctx); ok {
		scope.AllowNSFW = scope.AllowNSFW && requested.AllowNSFW
		scope.ShowNSFW = scope.ShowNSFW && requested.ShowNSFW
		if !requested.AllLibraries && !requested.IsAdmin {
			filtered := make([]string, 0, len(requested.AllowedLibraryIDs))
			for _, id := range requested.AllowedLibraryIDs {
				if scope.AllowsLibrary(id) {
					filtered = append(filtered, id)
				}
			}
			scope = intersectedScope(scope, filtered)
		}
		for id := range requested.HiddenLibraries {
			scope.HiddenLibraries[id] = struct{}{}
		}
	}
	return database.WithUserScope(ctx, scope), nil
}

// TriggerSyncedWindowForUser asynchronously triggers sliding-window auto
// preconversion for all of userID's Kobo devices, bound to Service lifecycle.
func (s *Service) TriggerSyncedWindowForUser(userID string) {
	userID = strings.TrimSpace(userID)
	if s == nil || userID == "" {
		return
	}
	s.bgMu.Lock()
	if s.bgClosed || s.bgCtx == nil {
		s.bgMu.Unlock()
		return
	}
	bgCtx := s.bgCtx
	if !s.autoPreconvertEnabled(bgCtx) {
		s.bgMu.Unlock()
		return
	}
	s.bgWg.Add(1)
	s.bgMu.Unlock()
	go func() {
		defer s.bgWg.Done()
		s.EnqueueSyncedWindowForUser(bgCtx, userID)
	}()
}

// TriggerSyncedWindowForDevice asynchronously triggers sliding-window auto
// preconversion for a single Kobo device belonging to userID.
func (s *Service) TriggerSyncedWindowForDevice(userID, deviceID string) {
	userID = strings.TrimSpace(userID)
	deviceID = strings.TrimSpace(deviceID)
	if s == nil || userID == "" || deviceID == "" {
		return
	}
	s.bgMu.Lock()
	if s.bgClosed || s.bgCtx == nil {
		s.bgMu.Unlock()
		return
	}
	bgCtx := s.bgCtx
	if !s.autoPreconvertEnabled(bgCtx) {
		s.bgMu.Unlock()
		return
	}
	s.bgWg.Add(1)
	s.bgMu.Unlock()
	go func() {
		defer s.bgWg.Done()
		userCtx, err := s.userScopedContext(bgCtx, userID)
		if err != nil {
			return
		}
		s.EnqueueSyncedWindowForDevice(userCtx, deviceID)
	}()
}

// EnqueueSyncedWindowForUser schedules the unread-first sliding window (up to
// AutoPreconvertWindowSize comics and <= 50% of Cache.MaxBytes, guaranteeing at
// least the 1st unread comic) for every Kobo device owned by userID.
func (s *Service) EnqueueSyncedWindowForUser(ctx context.Context, userID string) int {
	if s == nil || s.store == nil || s.Queue == nil || s.Cache == nil || ctx.Err() != nil {
		return 0
	}
	if !s.autoPreconvertEnabled(ctx) {
		return 0
	}
	userCtx, err := s.userScopedContext(ctx, userID)
	if err != nil {
		return 0
	}
	devices, err := s.store.ListKoboDevices(userCtx)
	if err != nil || len(devices) == 0 {
		return 0
	}
	total := 0
	for _, device := range devices {
		if userCtx.Err() != nil {
			break
		}
		total += s.enqueueSyncedWindowForDevice(userCtx, device)
	}
	return total
}

// EnqueueSyncedWindowForDevice schedules the unread-first sliding window for a
// single Kobo device authorized under ctx's UserScope.
func (s *Service) EnqueueSyncedWindowForDevice(ctx context.Context, deviceID string) int {
	if s == nil || s.store == nil || s.Queue == nil || s.Cache == nil || strings.TrimSpace(deviceID) == "" || ctx.Err() != nil {
		return 0
	}
	if !s.autoPreconvertEnabled(ctx) {
		return 0
	}
	userCtx, device, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return 0
	}
	return s.enqueueSyncedWindowForDevice(userCtx, device)
}

func (s *Service) enqueueSyncedWindowForDevice(userCtx context.Context, device database.KoboDevice) int {
	if userCtx.Err() != nil {
		return 0
	}
	if _, err := ResolveModel(device); err != nil {
		return 0
	}
	books, err := s.store.ListKoboSyncedUnreadBooksOrderedForDevice(userCtx, device.ID)
	if err != nil || len(books) == 0 {
		return 0
	}

	s.pruneAndInvalidateCooldowns(userCtx)

	maxBudget := s.Cache.MaxBytes() / 2
	scope, _ := database.UserScopeFromContext(userCtx)
	skipRemoteMount := s.speculativeSkipRemoteMountBookSet(userCtx, books)
	selected := make([]database.Book, 0, AutoPreconvertWindowSize)
	windowCount := 0
	var totalBytes int64

	for _, b := range books {
		if !scope.DisplaysLibrary(b.LibraryID) {
			continue
		}
		if archive.IsEPUB(b.Name) || skipRemoteMount[b.ID] {
			continue
		}
		key := ComicCacheKey(b, device)
		if s.isInFailedCooldown(key) {
			continue
		}
		if windowCount >= AutoPreconvertWindowSize {
			break
		}
		size := max(b.Size, int64(0))
		if maxBudget > 0 && windowCount > 0 && totalBytes+size > maxBudget {
			break
		}
		windowCount++
		totalBytes += size
		if s.Cache.Has(key) {
			continue
		}
		selected = append(selected, b)
	}
	if len(selected) == 0 {
		return 0
	}
	enqueued, _ := s.enqueueComics(userCtx, device, selected, false)
	return enqueued
}

// EnqueueComics schedules the selected metadata records. An explicit selection
// may come from a manually requested preconversion of a user's list.
func (s *Service) EnqueueComics(ctx context.Context, deviceID string, books []database.Book, explicit bool) (int, error) {
	ctx, device, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return 0, err
	}
	if _, err := ResolveModel(device); err != nil {
		return 0, err
	}
	return s.enqueueComics(ctx, device, books, explicit)
}

func (s *Service) speculativeSkipRemoteMountBookSet(ctx context.Context, books []database.Book) map[string]bool {
	skip := make(map[string]bool)
	if s == nil || s.store == nil || len(books) == 0 {
		return skip
	}
	libs := make(map[string]database.Library)
	var unionLibIDs []string
	unionSeen := make(map[string]struct{})
	for _, b := range books {
		if b.LibraryID == "" {
			continue
		}
		lib, seen := libs[b.LibraryID]
		if !seen {
			loaded, err := s.store.LibraryBasic(ctx, b.LibraryID)
			if err != nil {
				// Fail closed on library lookup error for speculative preconvert.
				libs[b.LibraryID] = database.Library{ProviderType: database.ProviderRemoteMA}
				skip[b.ID] = true
				continue
			}
			lib = loaded
			libs[b.LibraryID] = lib
		}
		if lib.IsRemoteMount() {
			skip[b.ID] = true
			continue
		}
		if lib.EffectiveProvider() == database.ProviderUnion {
			if _, ok := unionSeen[lib.ID]; !ok {
				unionSeen[lib.ID] = struct{}{}
				unionLibIDs = append(unionLibIDs, lib.ID)
			}
		}
	}

	var mixedUnionBookIDs []string
	if len(unionLibIDs) > 0 {
		// Query member provider summaries directly without UserScope member pruning so
		// restricted sub-accounts (AllLibraries=false) still classify pure/mixed virtual unions.
		layersByUnion, err := s.store.UnionLibraryLayerProvidersMap(ctx, unionLibIDs)
		if err != nil {
			for _, b := range books {
				if _, isUnion := unionSeen[b.LibraryID]; isUnion {
					skip[b.ID] = true
				}
			}
			return skip
		}
		unionPureVirtual := make(map[string]bool, len(unionLibIDs))
		unionHasRemote := make(map[string]bool, len(unionLibIDs))
		for _, uid := range unionLibIDs {
			layers := layersByUnion[uid]
			hasEnabledPhysical := false
			hasRemote := false
			for _, layer := range layers {
				if layer.Enabled && database.IsPhysicalArchiveProvider(layer.ProviderType) {
					hasEnabledPhysical = true
				}
				if database.IsRemoteMountProvider(layer.ProviderType) {
					hasRemote = true
				}
			}
			if len(layers) > 0 && !hasEnabledPhysical {
				unionPureVirtual[uid] = true
			}
			if hasRemote {
				unionHasRemote[uid] = true
			}
		}
		for _, b := range books {
			if unionPureVirtual[b.LibraryID] {
				skip[b.ID] = true
				continue
			}
			if unionHasRemote[b.LibraryID] {
				mixedUnionBookIDs = append(mixedUnionBookIDs, b.ID)
			}
		}
	}
	if len(mixedUnionBookIDs) == 0 {
		return skip
	}
	byBook, err := s.store.UnionBookSourcesByIDs(ctx, mixedUnionBookIDs)
	if err != nil {
		for _, id := range mixedUnionBookIDs {
			skip[id] = true
		}
		return skip
	}
	for _, id := range mixedUnionBookIDs {
		srcs := byBook[id]
		if len(srcs) == 0 || database.IsRemoteMountProvider(srcs[0].ProviderType) {
			skip[id] = true
			continue
		}
		hasPhysical := false
		for _, src := range srcs {
			if database.IsPhysicalArchiveProvider(src.ProviderType) {
				hasPhysical = true
				break
			}
		}
		if !hasPhysical {
			skip[id] = true
		}
	}
	return skip
}

func (s *Service) enqueueComics(ctx context.Context, device database.KoboDevice, books []database.Book, explicit bool) (int, error) {
	scope, _ := database.UserScopeFromContext(ctx)
	var skipRemoteMount map[string]bool
	if !explicit {
		skipRemoteMount = s.speculativeSkipRemoteMountBookSet(ctx, books)
	}
	count := 0
	for _, book := range books {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if !scope.DisplaysLibrary(book.LibraryID) {
			continue
		}
		// EPUB/KEPUB books use direct passthrough streaming on Kobo; never enqueue implicit unpacking.
		if archive.IsEPUB(book.Name) {
			continue
		}
		// Never speculatively preconvert virtual remote mount books (or mixed-union volumes whose
		// winning enabled source is a remote mount / lacks physical replicas) during background Kobo sync.
		if !explicit && skipRemoteMount[book.ID] {
			continue
		}
		if explicit {
			s.ClearBookCooldown(book.ID)
		}
		if err := s.Queue.Enqueue(s.comicJob(ctx, device, book, explicit)); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// EnsureComic serves an explicit download for a visible comic. The returned
// file is held in the shared cache and may be evicted by subsequent jobs.
func (s *Service) EnsureComic(ctx context.Context, deviceID, bookID string) (string, error) {
	ctx, device, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return "", err
	}
	book, err := s.store.BookByID(ctx, bookID)
	if err != nil {
		return "", err
	}
	if scope, _ := database.UserScopeFromContext(ctx); !scope.DisplaysLibrary(book.LibraryID) {
		return "", sql.ErrNoRows
	}
	job := s.comicJob(ctx, device, book, true)
	convert := job.Convert
	job.Convert = func(ctx context.Context, out io.Writer, _ func(context.Context) error) error {
		// The background rate limits speculative reads. A device awaiting a
		// new download should advance at the archive provider's normal rate.
		return convert(ctx, out, context.Context.Err)
	}
	path, err := s.Queue.EnsureNow(ctx, job)
	if err == nil {
		s.ClearCooldown(job.Key)
	}
	return path, err
}

func (s *Service) comicJob(ctx context.Context, device database.KoboDevice, book database.Book, explicit bool) Job {
	key := ComicCacheKey(book, device)
	scope, _ := database.UserScopeFromContext(ctx)
	var capturedBook database.Book
	var capturedFirstPage []byte
	return Job{
		Key:      key,
		Explicit: explicit,
		OnResult: func(err error, taskExplicit bool) {
			page1 := capturedFirstPage
			convBook := capturedBook
			capturedFirstPage = nil
			if err == nil {
				s.ClearCooldown(key)
				if len(page1) > 0 {
					if hook := s.firstPageHook(); hook != nil {
						s.bgMu.Lock()
						baseCtx := s.bgCtx
						s.bgMu.Unlock()
						if baseCtx == nil {
							baseCtx = context.Background()
						}
						hookCtx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
						hook(hookCtx, convBook, page1)
						cancel()
					}
				}
				return
			}
			if !taskExplicit {
				if hard, pwErr := classifyPreconvertHardError(err); hard {
					s.recordFailedCooldown(key, pwErr)
				}
			}
		},
		Convert: func(ctx context.Context, out io.Writer, wait func(context.Context) error) error {
			capturedBook = database.Book{}
			capturedFirstPage = nil
			ctx = database.WithUserScope(ctx, scope)
			ctx, currentDevice, err := s.deviceContext(ctx, device.ID)
			if err != nil {
				return err
			}
			var currentBook database.Book
			if explicit {
				currentBook, err = s.store.BookByID(ctx, book.ID)
			} else {
				currentBook, err = s.store.KoboSyncedBookForDevice(ctx, device.ID, book.ID)
			}
			if err != nil {
				return err
			}
			if scope, _ := database.UserScopeFromContext(ctx); !scope.DisplaysLibrary(currentBook.LibraryID) {
				return sql.ErrNoRows
			}
			if ComicCacheKey(currentBook, currentDevice) != key {
				return errors.New("Kobo book or conversion profile changed")
			}
			model, err := ResolveModel(currentDevice)
			if err != nil {
				return err
			}
			source := func(ctx context.Context, beforePage func(context.Context) error, visit func(archive.ConversionPage) error) error {
				return s.archive.VisitConversionPages(ctx, currentBook, max(model.Width, model.Height), beforePage, visit)
			}
			var modified time.Time
			if currentBook.FileModifiedAt != nil {
				modified = *currentBook.FileModifiedAt
			}
			var author, language string
			if currentBook.SeriesID != "" {
				if metas, metaErr := s.store.KoboSeriesMetaByIDs(ctx, []string{currentBook.SeriesID}); metaErr == nil {
					if sm, ok := metas[currentBook.SeriesID]; ok {
						author = strings.Join(normalizeKoboAuthors(sm.Authors), ", ")
						language = strings.TrimSpace(sm.Language)
					}
				} else if ctx.Err() != nil {
					return ctx.Err()
				}
			}
			var onFirstPage func([]byte)
			if s.firstPageHook() != nil {
				onFirstPage = func(page1 []byte) {
					capturedBook = currentBook
					capturedFirstPage = page1
				}
			}
			return convertComicToKepubWithFirstPage(ctx, out, ComicMeta{
				ID:       currentBook.ID,
				Title:    comicTitle(currentBook),
				Author:   author,
				Language: language,
				Modified: modified,
			}, currentDevice, source, wait,
				func(pages []int) error {
					return s.store.SaveKoboComicPageMap(ctx, key.filename(), currentBook.ID, pages)
				}, onFirstPage)
		}}
}

type SyncPlan struct {
	PreviousPoint   string
	IDFormatVersion int
	Books           []database.Book
	Uploads         []UploadedBook
	Previous        []database.KoboEntitlement
	Active          []database.KoboEntitlement
	Changes         []database.KoboEntitlement
	Progress        map[string]database.BookReadProgress
	SeriesMeta      map[string]database.KoboSeriesMeta
	StateOnly       map[string]bool
}

// PlanSync calculates a delta from the device's last committed state using
// metadata only. CommitKoboSync advances its checkpoint with the delivered
// changes. A stale checkpoint causes the commit to fail.
func (s *Service) PlanSync(ctx context.Context, deviceID string) (SyncPlan, error) {
	ctx, device, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return SyncPlan{}, err
	}
	books, err := s.store.ListKoboSyncedBooksForDevice(ctx, deviceID)
	if err != nil {
		return SyncPlan{}, err
	}
	uploads, err := s.store.ListKoboUploadsForDevice(ctx, deviceID)
	if err != nil {
		return SyncPlan{}, err
	}
	previous, err := s.store.ListKoboEntitlements(ctx, deviceID)
	if err != nil {
		return SyncPlan{}, err
	}
	bookIDs := make([]string, 0, len(books))
	seriesIDs := make([]string, 0, len(books))
	for _, b := range books {
		bookIDs = append(bookIDs, b.ID)
		if b.SeriesID != "" {
			seriesIDs = append(seriesIDs, b.SeriesID)
		}
	}
	progress, err := s.store.KoboBookReadProgresses(ctx, bookIDs)
	if err != nil {
		return SyncPlan{}, err
	}
	seriesMeta, err := s.store.KoboSeriesMetaByIDs(ctx, seriesIDs)
	if err != nil {
		return SyncPlan{}, err
	}
	desired := make([]database.KoboEntitlement, 0, len(books)+len(uploads))
	for _, b := range books {
		key := ComicCacheKey(b, device)
		p := progress[b.ID]
		metaFP := comicMetadataFingerprint(b, seriesMeta[b.SeriesID])
		content := hashRevision(key.Revision, key.ProfileHash, metaFP)
		state := hashRevision(p.UpdatedAt.UTC().Format(time.RFC3339Nano))
		desired = append(desired, database.KoboEntitlement{DeviceID: deviceID, ItemID: b.ID,
			ItemType: "comic", Revision: content + ":" + state})
	}
	contentRevisions := make(map[string]string, len(previous))
	for _, e := range previous {
		if !e.IsRemoved {
			content, _, _ := strings.Cut(e.Revision, ":")
			contentRevisions[e.ItemType+":"+e.ItemID] = content
		}
	}
	uploadedBooks := make([]UploadedBook, 0, len(uploads))
	aliases := make([]database.KoboItemAlias, 0, len(books)+len(uploads))
	for _, b := range books {
		aliases = append(aliases, database.KoboItemAlias{ItemType: "comic", ItemID: b.ID})
	}
	for _, u := range uploads {
		aliases = append(aliases, database.KoboItemAlias{ItemType: "upload", ItemID: u.ID})
		uploadedBooks = append(uploadedBooks, s.UploadedBook(u))
		content := s.uploadContentRevision(u, contentRevisions["upload:"+u.ID])
		state := hashRevision(u.ReadingStateJSON)
		desired = append(desired, database.KoboEntitlement{DeviceID: deviceID, ItemID: u.ID, ItemType: "upload",
			Revision: content + ":" + state})
	}
	if err := s.store.EnsureKoboItemAliases(ctx, aliases); err != nil {
		return SyncPlan{}, err
	}

	changes := diffEntitlements(previous, desired)
	stateOnly := make(map[string]bool)
	for _, e := range changes {
		id := e.ItemType + ":" + e.ItemID
		content, _, _ := strings.Cut(e.Revision, ":")
		if !e.IsRemoved && content == contentRevisions[id] {
			stateOnly[id] = true
		}
	}
	return SyncPlan{
		PreviousPoint:   device.SyncPointJSON,
		IDFormatVersion: device.IDFormatVersion,
		Books:           books,
		Uploads:         uploadedBooks,
		Previous:        previous,
		Active:          desired,
		Changes:         changes,
		Progress:        progress,
		SeriesMeta:      seriesMeta,
		StateOnly:       stateOnly,
	}, nil
}

func diffEntitlements(previous, desired []database.KoboEntitlement) []database.KoboEntitlement {
	type itemKey struct{ kind, id string }
	old := make(map[itemKey]database.KoboEntitlement, len(previous))
	for _, e := range previous {
		old[itemKey{e.ItemType, e.ItemID}] = e
	}
	var changes []database.KoboEntitlement
	for _, e := range desired {
		key := itemKey{e.ItemType, e.ItemID}
		prev, exists := old[key]
		if !exists || prev.IsRemoved || prev.Revision != e.Revision {
			changes = append(changes, e)
		}
		delete(old, key)
	}
	for _, e := range old {
		if !e.IsRemoved {
			e.IsRemoved = true
			changes = append(changes, e)
		}
	}
	slices.SortFunc(changes, func(a, b database.KoboEntitlement) int {
		if n := strings.Compare(a.ItemType, b.ItemType); n != 0 {
			return n
		}
		return strings.Compare(a.ItemID, b.ItemID)
	})
	return changes
}

// MigrateLegacyBookVersions aligns on-disk Kobo KePub cache files, comic page
// maps, and committed entitlement revisions after startup book-version
// canonicalization. It is idempotent and returns immediately when oldVersions is
// empty or no Kobo devices exist.
func (s *Service) MigrateLegacyBookVersions(ctx context.Context, oldVersions map[string]string) error {
	if s == nil || s.store == nil || len(oldVersions) == 0 {
		return nil
	}
	devices, err := s.store.ListAllKoboDevices(ctx)
	if err != nil {
		return err
	}
	if len(devices) == 0 {
		return nil
	}

	type pageMapRename struct {
		oldCacheKey string
		newCacheKey string
	}
	type entitlementUpdate struct {
		deviceID    string
		itemID      string
		oldRevision string
		newRevision string
	}

	for _, device := range devices {
		if err := ctx.Err(); err != nil {
			return err
		}
		entitlements, err := s.store.ListKoboComicEntitlementsForDevice(ctx, device.ID)
		if err != nil {
			return err
		}
		if len(entitlements) == 0 {
			continue
		}

		var matched []database.KoboEntitlement
		var bookIDs []string
		for _, e := range entitlements {
			if oldVer, ok := oldVersions[e.ItemID]; ok && oldVer != "" {
				matched = append(matched, e)
				bookIDs = append(bookIDs, e.ItemID)
			}
		}
		if len(matched) == 0 {
			continue
		}

		booksByID, err := s.store.BooksByIDsRaw(ctx, bookIDs)
		if err != nil {
			return err
		}
		seriesIDs := make([]string, 0, len(booksByID))
		for _, b := range booksByID {
			if b.SeriesID != "" {
				seriesIDs = append(seriesIDs, b.SeriesID)
			}
		}
		seriesMeta, err := s.store.KoboSeriesMetaByIDs(ctx, seriesIDs)
		if err != nil {
			return err
		}

		var pageMapRenames []pageMapRename
		var entitlementUpdates []entitlementUpdate

		for _, e := range matched {
			if err := ctx.Err(); err != nil {
				return err
			}
			book, ok := booksByID[e.ItemID]
			if !ok {
				continue
			}
			oldVer := oldVersions[e.ItemID]
			oldKey := comicCacheKeyWithVersion(book, oldVer, device)
			newKey := ComicCacheKey(book, device)
			if oldKey == newKey {
				continue
			}

			if s.Cache != nil {
				if _, err := s.Cache.RenameKey(oldKey, newKey); err != nil {
					return err
				}
			}

			oldName := oldKey.filename()
			newName := newKey.filename()
			if oldName != newName {
				pageMapRenames = append(pageMapRenames, pageMapRename{
					oldCacheKey: oldName,
					newCacheKey: newName,
				})
			}

			if !e.IsRemoved {
				prevContent, prevState, cutOK := strings.Cut(e.Revision, ":")
				if cutOK {
					metaFP := comicMetadataFingerprint(book, seriesMeta[book.SeriesID])
					expectedOldContent := hashRevision(oldKey.Revision, newKey.ProfileHash, metaFP)
					if prevContent == expectedOldContent {
						newContent := hashRevision(newKey.Revision, newKey.ProfileHash, metaFP)
						entitlementUpdates = append(entitlementUpdates, entitlementUpdate{
							deviceID:    device.ID,
							itemID:      e.ItemID,
							oldRevision: e.Revision,
							newRevision: newContent + ":" + prevState,
						})
					}
				}
			}
		}

		if len(pageMapRenames) == 0 && len(entitlementUpdates) == 0 {
			continue
		}
		if err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
			if len(pageMapRenames) > 0 {
				updStmt, err := tx.PrepareContext(ctx, `UPDATE OR IGNORE kobo_comic_page_maps SET cache_key=? WHERE cache_key=?`)
				if err != nil {
					return err
				}
				defer updStmt.Close()
				delStmt, err := tx.PrepareContext(ctx, `DELETE FROM kobo_comic_page_maps WHERE cache_key=?`)
				if err != nil {
					return err
				}
				defer delStmt.Close()
				for _, r := range pageMapRenames {
					if _, err := updStmt.ExecContext(ctx, r.newCacheKey, r.oldCacheKey); err != nil {
						return err
					}
					if _, err := delStmt.ExecContext(ctx, r.oldCacheKey); err != nil {
						return err
					}
				}
			}
			if len(entitlementUpdates) > 0 {
				entStmt, err := tx.PrepareContext(ctx, `
UPDATE kobo_device_entitlements
SET revision=?
WHERE device_id=? AND item_type='comic' AND item_id=? AND is_removed=0 AND revision=?`)
				if err != nil {
					return err
				}
				defer entStmt.Close()
				for _, u := range entitlementUpdates {
					if _, err := entStmt.ExecContext(ctx, u.newRevision, u.deviceID, u.itemID, u.oldRevision); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}

	// Also migrate pre-warmed .kepub.epub artifacts and kobo_comic_page_maps rows
	// for books in oldVersions that belong to devices without committed entitlements yet
	// (uses idx_kobo_comic_page_maps_book via chunked WHERE book_id IN (...), zero table scan).
	oldBookIDs := make([]string, 0, len(oldVersions))
	for bookID, oldVer := range oldVersions {
		if bookID != "" && oldVer != "" {
			oldBookIDs = append(oldBookIDs, bookID)
		}
	}
	slices.Sort(oldBookIDs)
	pageMapsByBook, err := s.store.ListKoboComicPageMapCacheKeysByBookIDs(ctx, oldBookIDs)
	if err != nil {
		return err
	}
	if len(pageMapsByBook) == 0 {
		return nil
	}

	prewarmBookIDs := make([]string, 0, len(pageMapsByBook))
	for bookID := range pageMapsByBook {
		prewarmBookIDs = append(prewarmBookIDs, bookID)
	}
	slices.Sort(prewarmBookIDs)
	prewarmBooksByID, err := s.store.BooksByIDsRaw(ctx, prewarmBookIDs)
	if err != nil {
		return err
	}

	var prewarmRenames []pageMapRename
	seenOldKeys := make(map[string]struct{})
	for _, bookID := range prewarmBookIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		book, ok := prewarmBooksByID[bookID]
		if !ok {
			continue
		}
		oldVer := oldVersions[bookID]
		if oldVer == "" {
			continue
		}
		keySet := make(map[string]struct{}, len(pageMapsByBook[bookID]))
		for _, ck := range pageMapsByBook[bookID] {
			keySet[ck] = struct{}{}
		}
		for _, device := range devices {
			oldKey := comicCacheKeyWithVersion(book, oldVer, device)
			oldName := oldKey.filename()
			if _, exists := keySet[oldName]; !exists {
				continue
			}
			if _, dup := seenOldKeys[oldName]; dup {
				continue
			}
			newKey := ComicCacheKey(book, device)
			if oldKey == newKey {
				continue
			}
			seenOldKeys[oldName] = struct{}{}
			if s.Cache != nil {
				if _, err := s.Cache.RenameKey(oldKey, newKey); err != nil {
					return err
				}
			}
			newName := newKey.filename()
			if oldName != newName {
				prewarmRenames = append(prewarmRenames, pageMapRename{
					oldCacheKey: oldName,
					newCacheKey: newName,
				})
			}
		}
	}
	if len(prewarmRenames) > 0 {
		if err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
			updStmt, err := tx.PrepareContext(ctx, `UPDATE OR IGNORE kobo_comic_page_maps SET cache_key=? WHERE cache_key=?`)
			if err != nil {
				return err
			}
			defer updStmt.Close()
			delStmt, err := tx.PrepareContext(ctx, `DELETE FROM kobo_comic_page_maps WHERE cache_key=?`)
			if err != nil {
				return err
			}
			defer delStmt.Close()
			for _, r := range prewarmRenames {
				if _, err := updStmt.ExecContext(ctx, r.newCacheKey, r.oldCacheKey); err != nil {
					return err
				}
				if _, err := delStmt.ExecContext(ctx, r.oldCacheKey); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
