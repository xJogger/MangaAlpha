package kobo

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type Service struct {
	store      *database.Store
	archive    *archive.Service
	Cache      *Cache
	Queue      *Queue
	UploadsDir string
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
	return &Service{store: store, archive: archives, Cache: cache, Queue: queue, UploadsDir: uploads}, nil
}

func (s *Service) Stop()                          { s.Queue.Stop() }
func (s *Service) Wait(ctx context.Context) error { return s.Queue.Wait(ctx) }
func (s *Service) Close()                         { s.Queue.Close() }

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

// ComicCacheKey returns the unified conversion cache key for a comic book and
// device profile. Series display metadata (title, authors, summary, language,
// sort number) is intentionally excluded so metadata edits never invalidate
// cached .kepub.epub artifacts on disk.
func ComicCacheKey(book database.Book, device database.KoboDevice) CacheKey {
	revision := hashRevision(archive.BookVersion(book), comicTitle(book), "comic-kepub-v2")
	if ComicSplitsSpreads(device) {
		revision = hashRevision(revision, "comic-page-map-v2")
	}
	return CacheKey{BookID: book.ID, ProfileHash: ProfileHash(device), Revision: revision}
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

func (s *Service) enqueueComics(ctx context.Context, device database.KoboDevice, books []database.Book, explicit bool) (int, error) {
	scope, _ := database.UserScopeFromContext(ctx)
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
	return s.Queue.EnsureNow(ctx, job)
}

func (s *Service) comicJob(ctx context.Context, device database.KoboDevice, book database.Book, explicit bool) Job {
	key := ComicCacheKey(book, device)
	scope, _ := database.UserScopeFromContext(ctx)
	return Job{Key: key, Convert: func(ctx context.Context, out io.Writer, wait func(context.Context) error) error {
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
		return convertComicToKepub(ctx, out, ComicMeta{
			ID:       currentBook.ID,
			Title:    comicTitle(currentBook),
			Author:   author,
			Language: language,
			Modified: modified,
		}, currentDevice, source, wait,
			func(pages []int) error {
				return s.store.SaveKoboComicPageMap(ctx, key.filename(), currentBook.ID, pages)
			})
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
