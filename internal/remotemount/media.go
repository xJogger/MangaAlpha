// On-demand virtual page/cover proxy with range-cache validation and zero cold-phase fetches.

package remotemount

// INVARIANT(§3.4, §5.1, §5.15)

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

// beginMediaFlight tracks an active media singleflight goroutine on m.wg under lifeMu
// so Manager.Close() waits for all in-flight upstream fetches to exit cleanly.
func (m *Manager) beginMediaFlight() (func(), bool) {
	m.lifeMu.Lock()
	if m.closed {
		m.lifeMu.Unlock()
		return nil, false
	}
	m.wg.Add(1)
	m.lifeMu.Unlock()
	return m.wg.Done, true
}

// doMediaFlight coalesces concurrent callers for key with two guarantees:
//  1. Reference-counted cancellation: if every waiting caller cancels (e.g. jump preemption),
//     the upstream HTTP context is canceled immediately to release pageSem and connections,
//     while surviving callers keep receiving the shared result.
//  2. Dynamic priority promotion: if a high-priority foreground caller joins a flight that
//     was initiated by low-priority background work, the in-flight DualChannelLimiter waiter
//     is atomically promoted from lowQueue to highQueue.
func (m *Manager) doMediaFlight(
	ctx context.Context,
	rt *accountRuntime,
	baseCtx context.Context,
	timeout time.Duration,
	key string,
	fn func(context.Context) (any, error),
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doneTrack, ok := m.beginMediaFlight()
	if !ok {
		return nil, context.Canceled
	}
	callerLow := netlimit.IsLowPriority(ctx)

	rt.mediaSFMu.Lock()
	if existing := rt.mediaFlights[key]; existing != nil {
		existing.waiters++
		needPromote := !callerLow && existing.lowPrio
		promoteFn := existing.promote
		rt.mediaSFMu.Unlock()
		doneTrack()
		if needPromote && promoteFn != nil {
			promoteFn()
		}
		return waitMediaFlight(ctx, rt, key, existing)
	}

	sfCtx, sfCancel := context.WithTimeout(baseCtx, timeout)
	if database.OptionalCacheWrites(ctx) {
		sfCtx = database.WithOptionalCacheWrites(sfCtx, m.logger)
	}
	sfCtx, promoteFn := netlimit.PropagatePriority(sfCtx, ctx)
	flight := &mediaFlight{
		done:    make(chan struct{}),
		waiters: 1,
		cancel:  sfCancel,
		promote: promoteFn,
		lowPrio: callerLow,
	}
	if rt.mediaFlights == nil {
		rt.mediaFlights = make(map[string]*mediaFlight)
	}
	rt.mediaFlights[key] = flight
	rt.mediaSFMu.Unlock()

	go func() {
		defer doneTrack()
		defer sfCancel()
		val, err := fn(sfCtx)
		rt.mediaSFMu.Lock()
		flight.val = val
		flight.err = err
		if rt.mediaFlights[key] == flight {
			delete(rt.mediaFlights, key)
		}
		close(flight.done)
		rt.mediaSFMu.Unlock()
	}()

	return waitMediaFlight(ctx, rt, key, flight)
}

func waitMediaFlight(ctx context.Context, rt *accountRuntime, key string, flight *mediaFlight) (any, error) {
	select {
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return flight.val, flight.err
	case <-ctx.Done():
		rt.mediaSFMu.Lock()
		flight.waiters--
		var cancelToRun context.CancelFunc
		if flight.waiters == 0 && rt.mediaFlights[key] == flight {
			delete(rt.mediaFlights, key)
			cancelToRun = flight.cancel
		}
		rt.mediaSFMu.Unlock()
		if cancelToRun != nil {
			cancelToRun()
		}
		return nil, ctx.Err()
	}
}

// ListVirtualPages returns the ordered virtual page list for a remote_ma or suwayomi book.
// On cache miss it singleflights a single upstream /pages (/manifest fallback) or Suwayomi
// fetchChapterPages call and backfills the lightweight zip_indexes summary row.
func (m *Manager) ListVirtualPages(ctx context.Context, lib database.Library, book database.Book) ([]VirtualPage, error) {
	if m == nil || m.store == nil {
		return nil, errors.New("remote mount manager is not initialized")
	}
	provider := lib.EffectiveProvider()
	if !database.IsRemoteMountProvider(provider) {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" {
		return nil, ErrAccountNotConfigured
	}

	ver := virtualBookVersion(book)
	memKey := book.ID + "\x00" + ver
	if cached, ok := m.getCachedVirtualPages(memKey); ok {
		return extractVirtualPages(cached), nil
	}

	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return nil, err
	}

	incomingChain := IncomingMountChainFromContext(ctx)
	sfKey := "list_pages:" + memKey
	if incomingChain != "" {
		sfKey += "\x00" + incomingChain
	}

	val, err := m.doMediaFlight(ctx, rt, WithIncomingMountChain(m.baseContext(), incomingChain), controlHTTPTimeout, sfKey, func(sfCtx context.Context) (any, error) {
		if incomingChain == "" {
			if cached, ok := m.getCachedVirtualPages(memKey); ok {
				return cached, nil
			}
		}

		started := time.Now()
		var cached []cachedVirtualPage

		switch provider {
		case database.ProviderRemoteMA:
			remoteBookID, ok := ExtractRemoteBookID(book.FileID)
			if !ok {
				return nil, fmt.Errorf("invalid remote_ma book file_id %q", book.FileID)
			}
			pages, fetchErr := m.maFetchBookPages(sfCtx, acct, rt, remoteBookID)
			if fetchErr != nil {
				return nil, fetchErr
			}
			cached = make([]cachedVirtualPage, 0, len(pages))
			for i, p := range pages {
				if p.Index <= 0 {
					p.Index = i + 1
				}
				cached = append(cached, cachedVirtualPage{page: p})
			}

		case database.ProviderSuwayomi:
			rawChID, ok := ExtractRemoteBookID(book.FileID)
			if !ok {
				return nil, fmt.Errorf("invalid suwayomi chapter file_id %q", book.FileID)
			}
			chID, convErr := strconv.Atoi(rawChID)
			if convErr != nil || chID <= 0 {
				return nil, fmt.Errorf("invalid suwayomi chapter id %q", rawChID)
			}
			pagePaths, fetchErr := m.suwayomiFetchChapterPages(sfCtx, acct, rt, chID)
			if fetchErr != nil {
				return nil, fetchErr
			}
			cached = make([]cachedVirtualPage, 0, len(pagePaths))
			for i, pPath := range pagePaths {
				trimmedPath := strings.TrimSpace(pPath)
				name := path.Base(trimmedPath)
				if name == "" || name == "." || name == "/" {
					name = fmt.Sprintf("%04d.jpg", i+1)
				}
				mime := mimeTypeFromName(name)
				if mime == "" {
					mime = "image/jpeg"
				}
				if mimeTypeFromName(name) == "" {
					name = fmt.Sprintf("%04d%s", i+1, extFromMimeType(mime))
				}
				cached = append(cached, cachedVirtualPage{
					page: VirtualPage{
						Index:     i + 1,
						Name:      name,
						MediaType: mime,
					},
					remotePath: trimmedPath,
				})
			}

		default:
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
		}

		if len(cached) > 0 {
			m.putCachedVirtualPages(memKey, cached)
			m.recordVirtualPageSummary(sfCtx, book.ID, ver, len(cached), time.Since(started))
			if m.cfg.hooks.OnBookPagesIndexed != nil {
				m.cfg.hooks.OnBookPagesIndexed(book.ID, len(cached))
			}
		}
		return cached, nil
	})
	if err != nil {
		return nil, err
	}
	cached, _ := val.([]cachedVirtualPage)
	return extractVirtualPages(cached), nil
}

// ReadVirtualPage streams a single 1-based page from local cache.TypeRange or fetches,
// validates, and caches it on demand from the pinned remote upstream.
func (m *Manager) ReadVirtualPage(ctx context.Context, lib database.Library, book database.Book, pageNum int) (VirtualPageData, error) {
	if m == nil || m.store == nil {
		return VirtualPageData{}, errors.New("remote mount manager is not initialized")
	}
	if pageNum < 1 {
		return VirtualPageData{}, fmt.Errorf("%w: %d", ErrInvalidPageNumber, pageNum)
	}
	provider := lib.EffectiveProvider()
	if !database.IsRemoteMountProvider(provider) {
		return VirtualPageData{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" {
		return VirtualPageData{}, ErrAccountNotConfigured
	}
	remoteBookID, ok := ExtractRemoteBookID(book.FileID)
	if !ok {
		return VirtualPageData{}, fmt.Errorf("invalid remote book file_id %q", book.FileID)
	}

	ver := virtualBookVersion(book)
	var keyPrefix string
	switch provider {
	case database.ProviderRemoteMA:
		keyPrefix = "rma"
	case database.ProviderSuwayomi:
		keyPrefix = "suwa"
	default:
		return VirtualPageData{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	rangeKey := virtualPageRangeKey(keyPrefix, lib.ID, remoteBookID, ver, pageNum)

	if m.cacheMgr != nil {
		if raw, hit, err := m.cacheMgr.Get(ctx, cache.TypeRange, rangeKey); err == nil && hit {
			if mediaType, vErr := validateRemoteImageData(raw); vErr == nil {
				return VirtualPageData{
					Data:      raw,
					MediaType: mediaType,
					FileName:  fmt.Sprintf("%04d%s", pageNum, extFromMimeType(mediaType)),
				}, nil
			}
		}
	}

	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return VirtualPageData{}, err
	}

	incomingChain := IncomingMountChainFromContext(ctx)
	sfKey := "read_page:" + rangeKey
	if incomingChain != "" {
		sfKey += "\x00" + incomingChain
	}

	val, err := m.doMediaFlight(ctx, rt, WithIncomingMountChain(m.baseContext(), incomingChain), mediaReadIdleTimeout+controlHTTPTimeout, sfKey, func(sfCtx context.Context) (any, error) {
		if incomingChain == "" && m.cacheMgr != nil {
			if raw, hit, err := m.cacheMgr.Get(sfCtx, cache.TypeRange, rangeKey); err == nil && hit {
				if mediaType, vErr := validateRemoteImageData(raw); vErr == nil {
					return VirtualPageData{
						Data:      raw,
						MediaType: mediaType,
						FileName:  fmt.Sprintf("%04d%s", pageNum, extFromMimeType(mediaType)),
					}, nil
				}
			}
		}

		release, semErr := rt.acquirePageSlot(sfCtx)
		if semErr != nil {
			return VirtualPageData{}, semErr
		}
		defer release()

		var (
			raw       []byte
			mediaType string
			fetchErr  error
		)
		switch provider {
		case database.ProviderRemoteMA:
			raw, mediaType, fetchErr = m.maFetchBookPageBytes(sfCtx, acct, rt, remoteBookID, pageNum)
		case database.ProviderSuwayomi:
			raw, mediaType, fetchErr = m.readSuwayomiPageBytes(sfCtx, acct, rt, lib, book, ver, pageNum)
		default:
			return VirtualPageData{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
		}
		if fetchErr != nil {
			return VirtualPageData{}, fetchErr
		}

		if m.cacheMgr != nil {
			maxBytes := m.rangeCacheMaxBytes(sfCtx)
			writeCtx, cancel := context.WithTimeout(m.baseContext(), 2*time.Second)
			writeCtx = database.WithOptionalCacheWrites(writeCtx, m.logger)
			putErr := m.cacheMgr.Put(writeCtx, cache.TypeRange, rangeKey, raw, maxBytes)
			cancel()
			if putErr != nil {
				if filtered := database.OptionalCacheWriteError(writeCtx, "put remote page cache", putErr); filtered != nil {
					m.logger.Warn("cache remote page failed", "key", rangeKey, "error", filtered)
				}
			}
		}

		return VirtualPageData{
			Data:      raw,
			MediaType: mediaType,
			FileName:  fmt.Sprintf("%04d%s", pageNum, extFromMimeType(mediaType)),
		}, nil
	})
	if err != nil {
		return VirtualPageData{}, err
	}
	data, _ := val.(VirtualPageData)
	return data, nil
}

func (m *Manager) readSuwayomiPageBytes(
	ctx context.Context,
	acct database.RemoteAccount,
	rt *accountRuntime,
	lib database.Library,
	book database.Book,
	ver string,
	pageNum int,
) ([]byte, string, error) {
	memKey := book.ID + "\x00" + ver
	if cached, ok := m.getCachedVirtualPages(memKey); ok {
		if pageNum > len(cached) {
			return nil, "", fmt.Errorf("%w: %d > %d", ErrInvalidPageNumber, pageNum, len(cached))
		}
		if pagePath := strings.TrimSpace(cached[pageNum-1].remotePath); pagePath != "" {
			raw, mime, _, _, _, err := m.suwayomiFetchMediaBytes(ctx, acct, rt, pagePath, "")
			return raw, mime, err
		}
	}

	// If the chapter has a known manga ID, sourceOrder, and pageCount > 0, try direct REST page path first.
	if book.PageCount > 0 {
		if pageNum > book.PageCount {
			return nil, "", fmt.Errorf("%w: %d > %d", ErrInvalidPageNumber, pageNum, book.PageCount)
		}
		if mangaID, ok := ExtractRemoteSeriesID(book.ParentCID); ok && strings.TrimSpace(book.PickCode) != "" {
			directPath := fmt.Sprintf("/api/v1/manga/%s/chapter/%s/page/%d",
				url.PathEscape(mangaID), url.PathEscape(strings.TrimSpace(book.PickCode)), pageNum-1)
			raw, mime, _, _, statusCode, err := m.suwayomiFetchMediaBytes(ctx, acct, rt, directPath, "")
			if err == nil {
				return raw, mime, nil
			}
			if statusCode != http.StatusNotFound {
				return nil, "", err
			}
		}
	}

	// Lazily resolve chapter pages via GraphQL fetchChapterPages once on first read.
	pages, err := m.ListVirtualPages(ctx, lib, book)
	if err != nil {
		return nil, "", err
	}
	if pageNum > len(pages) {
		return nil, "", fmt.Errorf("%w: %d > %d", ErrInvalidPageNumber, pageNum, len(pages))
	}
	cached, ok := m.getCachedVirtualPages(memKey)
	if !ok || pageNum > len(cached) || strings.TrimSpace(cached[pageNum-1].remotePath) == "" {
		return nil, "", fmt.Errorf("suwayomi page path unavailable for chapter %s page %d", book.FileID, pageNum)
	}
	raw, mime, _, _, _, err := m.suwayomiFetchMediaBytes(ctx, acct, rt, cached[pageNum-1].remotePath, "")
	return raw, mime, err
}

// FetchVirtualCover proxies and validates a series or book cover from the pinned remote upstream.
func (m *Manager) FetchVirtualCover(
	ctx context.Context,
	lib database.Library,
	seriesOrBook, remoteID, ifNoneMatch string,
) (VirtualCoverData, error) {
	if m == nil || m.store == nil {
		return VirtualCoverData{}, errors.New("remote mount manager is not initialized")
	}
	provider := lib.EffectiveProvider()
	if !database.IsRemoteMountProvider(provider) {
		return VirtualCoverData{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" {
		return VirtualCoverData{}, ErrAccountNotConfigured
	}
	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return VirtualCoverData{}, err
	}

	switch provider {
	case database.ProviderRemoteMA:
		return m.maFetchCoverBytes(ctx, acct, rt, seriesOrBook, remoteID, ifNoneMatch)
	case database.ProviderSuwayomi:
		thumbPath := m.resolveSuwayomiCoverPath(acct.ID, remoteID)
		if thumbPath == "" {
			return VirtualCoverData{}, errors.New("empty suwayomi cover target")
		}
		raw, mime, etag, notModified, _, fetchErr := m.suwayomiFetchMediaBytes(ctx, acct, rt, thumbPath, ifNoneMatch)
		if fetchErr != nil {
			return VirtualCoverData{}, fetchErr
		}
		if notModified {
			return VirtualCoverData{ETag: etag, NotModified: true}, nil
		}
		return VirtualCoverData{
			Data:        raw,
			ContentType: mime,
			ETag:        etag,
		}, nil
	default:
		return VirtualCoverData{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
}

func (m *Manager) resolveSuwayomiCoverPath(accountID, remoteID string) string {
	trimmed := strings.TrimSpace(remoteID)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return trimmed
	}
	mangaID := strings.TrimPrefix(trimmed, PrefixSuwayomiSeries)
	mangaID = strings.TrimSpace(mangaID)
	if mangaID == "" {
		return ""
	}
	if cachedPath := m.getSuwayomiThumbPath(accountID, mangaID); cachedPath != "" {
		return cachedPath
	}
	return "/api/v1/manga/" + url.PathEscape(mangaID) + "/thumbnail"
}

func (m *Manager) recordVirtualPageSummary(ctx context.Context, bookID, ver string, pageCount int, elapsed time.Duration) {
	if m == nil || m.store == nil || bookID == "" || pageCount <= 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	writeCtx = database.WithOptionalCacheWrites(writeCtx, m.logger)
	stopClose := context.AfterFunc(m.baseContext(), cancel)
	defer stopClose()
	defer cancel()
	if err := m.store.RecordArchiveIndexBuild(writeCtx, bookID, ver, "[]", pageCount, elapsed); err != nil {
		if filtered := database.OptionalCacheWriteError(writeCtx, "record virtual page summary", err); filtered != nil {
			m.logger.Warn("record virtual page summary failed", "book", bookID, "error", filtered)
		}
	}
}

func virtualPageRangeKey(prefix, libID, remoteBookID, ver string, pageNum int) string {
	return fmt.Sprintf("%s:%s:%s:%s:%d", prefix, libID, remoteBookID, ver, pageNum)
}

func extractVirtualPages(items []cachedVirtualPage) []VirtualPage {
	out := make([]VirtualPage, len(items))
	for i, item := range items {
		out[i] = item.page
	}
	return out
}

// UnlockVirtualBook proxies an encrypted-archive password verification request to an
// upstream MangaAlpha server under a per-account sliding-window rate limit (default 10/min),
// refreshing downstream zip_indexes.page_count without ever persisting passwords locally.
func (m *Manager) UnlockVirtualBook(
	ctx context.Context,
	lib database.Library,
	book database.Book,
	password string,
) (int, error) {
	if m == nil || m.store == nil {
		return 0, errors.New("remote mount manager is not initialized")
	}
	if !lib.Caps().SupportsUpstreamPasswordProxy {
		return 0, ErrUpstreamUnlockUnsupported
	}
	if database.IsEPUBFileName(book.Name) {
		return 0, ErrUpstreamEPUBUnsupported
	}
	if password == "" {
		return 0, ErrUpstreamPasswordRequired
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" {
		return 0, ErrAccountNotConfigured
	}
	if !strings.HasPrefix(strings.TrimSpace(book.FileID), PrefixRMABook) {
		return 0, ErrUpstreamUnlockUnsupported
	}
	remoteBookID, ok := ExtractRemoteBookID(book.FileID)
	if !ok {
		return 0, fmt.Errorf("invalid remote_ma book file_id %q", book.FileID)
	}

	acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
	if err != nil {
		return 0, err
	}
	if !rt.allowUnlockAttempt(time.Now(), m.cfg.unlockRateLimitPerMinute) {
		return 0, ErrUpstreamUnlockRateLimited
	}

	started := time.Now()
	pageCount, err := m.maUnlockBook(ctx, acct, rt, remoteBookID, password)
	if err != nil {
		return 0, err
	}

	ver := virtualBookVersion(book)
	m.deleteCachedVirtualPages(book.ID + "\x00" + ver)
	if pageCount <= 0 {
		if pages, listErr := m.ListVirtualPages(ctx, lib, book); listErr == nil && len(pages) > 0 {
			pageCount = len(pages)
		}
	}
	if pageCount > 0 {
		m.recordVirtualPageSummary(ctx, book.ID, ver, pageCount, time.Since(started))
		if m.cfg.hooks.OnBookPagesIndexed != nil {
			m.cfg.hooks.OnBookPagesIndexed(book.ID, pageCount)
		}
	}
	return pageCount, nil
}

type cancelOnClosePipeReader struct {
	r      *io.PipeReader
	cancel context.CancelFunc
}

func (c *cancelOnClosePipeReader) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func (c *cancelOnClosePipeReader) Close() error {
	c.cancel()
	return c.r.Close()
}

// OpenVirtualBookStream streams the downloadable archive for a virtual remote book:
//   - remote_ma: streams upstream /api/v1/books/{id}/file via PinnedOriginClient + idle timeout.
//   - suwayomi: streams a zip.Store CBZ via io.Pipe at low priority with cancellation cleanup.
func (m *Manager) OpenVirtualBookStream(
	ctx context.Context,
	lib database.Library,
	book database.Book,
) (VirtualBookStream, error) {
	if m == nil || m.store == nil {
		return VirtualBookStream{}, errors.New("remote mount manager is not initialized")
	}
	provider := lib.EffectiveProvider()
	if !lib.Caps().IsVirtualRemoteMount {
		return VirtualBookStream{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
	if strings.TrimSpace(lib.RemoteAccountID) == "" {
		return VirtualBookStream{}, ErrAccountNotConfigured
	}

	switch provider {
	case database.ProviderRemoteMA:
		remoteBookID, ok := ExtractRemoteBookID(book.FileID)
		if !ok {
			return VirtualBookStream{}, fmt.Errorf("invalid remote_ma book file_id %q", book.FileID)
		}
		acct, rt, err := m.loadAccountRuntime(ctx, lib.RemoteAccountID)
		if err != nil {
			return VirtualBookStream{}, err
		}
		stream, err := m.maOpenBookFileStream(ctx, acct, rt, remoteBookID, book.Name)
		if err != nil {
			return VirtualBookStream{}, err
		}
		if stream.ModTime.IsZero() {
			if book.FileModifiedAt != nil && !book.FileModifiedAt.IsZero() {
				stream.ModTime = book.FileModifiedAt.UTC()
			} else {
				stream.ModTime = book.UpdatedAt.UTC()
			}
		}
		return stream, nil

	case database.ProviderSuwayomi:
		return m.suwayomiOpenBookCBZStream(ctx, lib, book)

	default:
		return VirtualBookStream{}, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}
}

func (m *Manager) suwayomiOpenBookCBZStream(
	ctx context.Context,
	lib database.Library,
	book database.Book,
) (VirtualBookStream, error) {
	lowCtx := netlimit.WithLowPriority(ctx)
	pages, err := m.ListVirtualPages(lowCtx, lib, book)
	if err != nil {
		return VirtualBookStream{}, err
	}
	if len(pages) == 0 {
		return VirtualBookStream{}, ErrRemoteNotFound
	}
	doneTrack, ok := m.beginMediaFlight()
	if !ok {
		return VirtualBookStream{}, context.Canceled
	}

	streamCtx, streamCancel := context.WithCancel(lowCtx)
	stopClose := context.AfterFunc(m.baseContext(), streamCancel)
	pr, pw := io.Pipe()

	modTime := book.UpdatedAt.UTC()
	if book.FileModifiedAt != nil && !book.FileModifiedAt.IsZero() {
		modTime = book.FileModifiedAt.UTC()
	}

	go func() {
		defer doneTrack()
		defer stopClose()
		defer streamCancel()

		zw := zip.NewWriter(pw)
		for i := range pages {
			if err := streamCtx.Err(); err != nil {
				_ = zw.Close()
				_ = pw.CloseWithError(err)
				return
			}
			pageNum := i + 1
			pageData, readErr := m.ReadVirtualPage(streamCtx, lib, book, pageNum)
			if readErr != nil {
				_ = zw.Close()
				_ = pw.CloseWithError(readErr)
				return
			}
			hdr := &zip.FileHeader{
				Name:     fmt.Sprintf("%04d%s", pageNum, extFromMimeType(pageData.MediaType)),
				Method:   zip.Store,
				Modified: modTime,
			}
			entryWriter, wErr := zw.CreateHeader(hdr)
			if wErr != nil {
				_ = zw.Close()
				_ = pw.CloseWithError(wErr)
				return
			}
			if _, wErr = entryWriter.Write(pageData.Data); wErr != nil {
				_ = zw.Close()
				_ = pw.CloseWithError(wErr)
				return
			}
		}
		if err := zw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	fileName := strings.TrimSpace(book.Name)
	if fileName == "" {
		fileName = "chapter.cbz"
	} else if !strings.HasSuffix(strings.ToLower(fileName), ".cbz") {
		fileName += ".cbz"
	}
	return VirtualBookStream{
		Body:        &cancelOnClosePipeReader{r: pr, cancel: streamCancel},
		ContentType: "application/vnd.comicbook+zip",
		FileName:    fileName,
		Size:        -1,
		ModTime:     modTime,
	}, nil
}
