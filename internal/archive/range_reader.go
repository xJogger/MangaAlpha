package archive

// INVARIANT(§3.4, §5.3)

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

const (
	downURLNegativeCacheTTL = 15 * time.Second
	maxDownURLNegativeCache = 2048
)

var (
	shared115RangeTransportOnce sync.Once
	shared115RangeTransportInst *http.Transport
	defaultDownURLCoord         = newDownURLCoordinator()
)

func newShared115RangeTransport() *http.Transport {
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.MaxIdleConns = 64
	tr.MaxIdleConnsPerHost = 16
	tr.IdleConnTimeout = 90 * time.Second
	tr.ResponseHeaderTimeout = 45 * time.Second
	return tr
}

func shared115RangeTransport() *http.Transport {
	shared115RangeTransportOnce.Do(func() {
		shared115RangeTransportInst = newShared115RangeTransport()
	})
	return shared115RangeTransportInst
}

type downURLNegEntry struct {
	err         error
	until       time.Time
	consecutive int
}

// downURLCoordinator serializes 115 download-URL refreshes via singleflight with
// bounded failure cooldown so concurrent Range reads never storm upstream APIs.
type downURLCoordinator struct {
	flight   sharedFlightGroup
	mu       sync.Mutex
	negCache map[string]downURLNegEntry
	nowFn    func() time.Time
}

func newDownURLCoordinator() *downURLCoordinator {
	return &downURLCoordinator{
		negCache: make(map[string]downURLNegEntry),
		nowFn:    time.Now,
	}
}

func (c *downURLCoordinator) now() time.Time {
	if c == nil {
		return time.Now()
	}
	c.mu.Lock()
	fn := c.nowFn
	c.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (c *downURLCoordinator) setNowFunc(fn func() time.Time) {
	c.mu.Lock()
	c.nowFn = fn
	c.mu.Unlock()
}

func (c *downURLCoordinator) checkNegative(key string) error {
	now := c.now()
	c.mu.Lock()
	entry, ok := c.negCache[key]
	if ok && !entry.until.IsZero() && !now.Before(entry.until) {
		delete(c.negCache, key)
		ok = false
	}
	c.mu.Unlock()
	if ok && !entry.until.IsZero() && now.Before(entry.until) {
		return entry.err
	}
	return nil
}

func (c *downURLCoordinator) recordFailure(key string, err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.negCache) >= maxDownURLNegativeCache {
		for k, v := range c.negCache {
			if !v.until.IsZero() && !now.Before(v.until) {
				delete(c.negCache, k)
			}
		}
		if len(c.negCache) >= maxDownURLNegativeCache {
			for k := range c.negCache {
				delete(c.negCache, k)
				break
			}
		}
	}
	entry := c.negCache[key]
	entry.consecutive++
	entry.err = err
	if isPermanentDownURLError(err) || entry.consecutive >= 2 {
		entry.until = now.Add(downURLNegativeCacheTTL)
	}
	c.negCache[key] = entry
}

func (c *downURLCoordinator) clearFailure(key string) {
	c.mu.Lock()
	delete(c.negCache, key)
	c.mu.Unlock()
}

func isPermanentDownURLError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no download url") ||
		strings.Contains(msg, "not configured") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "404") ||
		strings.Contains(msg, "403") ||
		strings.Contains(msg, "401")
}

type RemoteReaderAt struct {
	ctx       context.Context
	book      database.Book
	store     *database.Store
	client    *oneonefive.Client
	cache     *cache.Manager
	http      *http.Client
	logger    *slog.Logger
	coord     *downURLCoordinator
	lifecycle *serviceLifecycle

	// fetchDownURL optionally overrides client.DownloadURL in tests.
	fetchDownURL func(ctx context.Context, fileID, pickCode, userAgent string) (oneonefive.Download, error)

	blockSize int64
	maxBytes  int64
	ua        string
}

func NewRemoteReaderAt(
	ctx context.Context,
	book database.Book,
	store *database.Store,
	client *oneonefive.Client,
	cacheManager *cache.Manager,
	logger *slog.Logger,
) *RemoteReaderAt {
	return NewRemoteReaderAtWithBlockSize(
		ctx, book, store, client, cacheManager, logger,
		store.Int64Setting(ctx, "range_block_size", 1<<20),
	)
}

func NewRemoteReaderAtWithBlockSize(
	ctx context.Context,
	book database.Book,
	store *database.Store,
	client *oneonefive.Client,
	cacheManager *cache.Manager,
	logger *slog.Logger,
	blockSize int64,
) *RemoteReaderAt {
	if blockSize <= 0 {
		blockSize = 1 << 20
	}
	return &RemoteReaderAt{
		ctx:       ctx,
		book:      book,
		store:     store,
		client:    client,
		cache:     cacheManager,
		http:      &http.Client{Timeout: 90 * time.Second, Transport: shared115RangeTransport()},
		logger:    logger,
		coord:     defaultDownURLCoord,
		lifecycle: serviceLifecycleFromContext(ctx),
		blockSize: blockSize,
		maxBytes:  store.Int64Setting(ctx, "range_cache_max_bytes", 10<<30),
		ua:        oneonefive.UserAgent,
	}
}

func (r *RemoteReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.book.Size {
		return 0, io.EOF
	}
	requested := len(p)
	short := false
	if int64(len(p)) > r.book.Size-off {
		p = p[:r.book.Size-off]
		short = true
	}
	if r.blockSize <= 0 {
		r.blockSize = 1 << 20
	}
	written := 0
	for written < len(p) {
		absolute := off + int64(written)
		blockIndex := absolute / r.blockSize
		blockOffset := absolute % r.blockSize
		block, _, err := r.cache.GetOrLoad(
			r.ctx,
			cache.TypeRange,
			r.blockKey(blockIndex),
			r.maxBytes,
			func(ctx context.Context) ([]byte, error) { return r.fetchBlock(ctx, blockIndex) },
		)
		if err != nil {
			if !isTransportOrContextError(err) {
				err = wrapRemoteIOError(err)
			}
			return written, err
		}
		if blockOffset >= int64(len(block)) {
			return written, wrapRemoteIOError(fmt.Errorf(
				"115: short range block %d: got %d bytes, need offset %d: %w",
				blockIndex, len(block), blockOffset, io.ErrUnexpectedEOF,
			))
		}
		n := copy(p[written:], block[blockOffset:])
		written += n
	}
	if written < len(p) || short || written < requested {
		return written, io.EOF
	}
	return written, nil
}

func (r *RemoteReaderAt) blockKey(index int64) string {
	return fmt.Sprintf(
		"%s:%d:%s:%d:%d",
		r.book.FileID, r.book.Size, r.book.SHA1, r.blockSize, index,
	)
}

func drainAndCloseBody(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, body, 4096)
	_ = body.Close()
}

// fetchBlock streams fixed-size HTTP Range chunks on demand and wraps transport/cancel
// failures with wrapRemoteIOError so archive parsers never misclassify them as format errors.
func (r *RemoteReaderAt) fetchBlock(ctx context.Context, index int64) ([]byte, error) {
	start := index * r.blockSize
	end := min(start+r.blockSize-1, r.book.Size-1)
	expected := end - start + 1
	failedURL := ""
	for attempt := 0; attempt < 2; attempt++ {
		reportLoadProvider(ctx, database.Provider115)
		reportLoadStage(ctx, "", "正在向 115 网盘请求直链并拉取数据分块…")
		download, err := r.downloadURL(ctx, failedURL)
		if err != nil {
			return nil, wrapRemoteIOError(err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, download.URL, nil)
		if err != nil {
			return nil, wrapRemoteIOError(err)
		}
		request.Header.Set("User-Agent", download.UserAgent)
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		request.Header.Set("Accept-Encoding", "identity")
		started := time.Now()
		response, err := r.http.Do(request)
		if err != nil {
			return nil, wrapRemoteIOError(err)
		}
		if response.StatusCode == http.StatusOK {
			drainAndCloseBody(response.Body)
			return nil, ErrRangeNotSupported
		}
		if response.StatusCode == http.StatusUnauthorized ||
			response.StatusCode == http.StatusForbidden ||
			response.StatusCode == http.StatusNotFound ||
			response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			drainAndCloseBody(response.Body)
			failedURL = download.URL
			r.invalidateDownloadURL(ctx, download.URL)
			continue
		}
		if response.StatusCode != http.StatusPartialContent {
			status := response.StatusCode
			drainAndCloseBody(response.Body)
			return nil, wrapRemoteIOError(fmt.Errorf("range request returned HTTP %d", status))
		}
		data, readErr := readAllReporting(ctx, io.LimitReader(response.Body, expected+1))
		response.Body.Close()
		if readErr != nil {
			return nil, wrapRemoteIOError(readErr)
		}
		if int64(len(data)) != expected {
			return nil, wrapRemoteIOError(fmt.Errorf("range request returned %d bytes, expected %d", len(data), expected))
		}
		if err := r.store.RecordBookDownload(ctx, r.book, expected, time.Since(started)); err != nil && r.logger != nil {
			r.logger.Warn("record range download stats", "book", r.book.ID, "error", err)
		}
		if r.logger != nil {
			r.logger.Debug("range read", "file", r.book.FileID, "offset", start, "length", expected)
		}
		return data, nil
	}
	return nil, wrapRemoteIOError(errors.New("download URL remained invalid after refresh"))
}

func (r *RemoteReaderAt) lookupCachedDownloadURL(ctx context.Context, key string) (oneonefive.Download, bool, error) {
	var item oneonefive.Download
	var expireText string
	err := r.store.DB().QueryRowContext(ctx, `
SELECT url,user_agent,expire_at FROM downurl_cache WHERE cache_key=?`, key).
		Scan(&item.URL, &item.UserAgent, &expireText)
	if errors.Is(err, sql.ErrNoRows) {
		return oneonefive.Download{}, false, nil
	}
	if err != nil {
		return oneonefive.Download{}, false, err
	}
	expire, parseErr := time.Parse(time.RFC3339Nano, expireText)
	if parseErr == nil && time.Until(expire) > 30*time.Second && item.URL != "" {
		return item, true, nil
	}
	return oneonefive.Download{}, false, nil
}

func (r *RemoteReaderAt) coordinator() *downURLCoordinator {
	if r.coord != nil {
		return r.coord
	}
	return defaultDownURLCoord
}

func (r *RemoteReaderAt) downloadURL(ctx context.Context, failedURL string) (oneonefive.Download, error) {
	key, uaHash := r.downloadCacheKey()
	if item, ok, err := r.lookupCachedDownloadURL(ctx, key); err != nil {
		return oneonefive.Download{}, err
	} else if ok && (failedURL == "" || item.URL != failedURL) {
		return item, nil
	}

	coord := r.coordinator()
	flightKey := fmt.Sprintf("%p:%p:%s:%s", r.client, r.store, r.book.PickCode, uaHash)
	if negErr := coord.checkNegative(flightKey); negErr != nil {
		return oneonefive.Download{}, negErr
	}

	val, err := coord.flight.do(ctx, r.lifecycle, 30*time.Second, flightKey, func(dlCtx context.Context) (any, error) {
		// Re-check downurl_cache inside singleflight: another request may already have
		// refreshed the URL to a fresh link different from failedURL.
		if item, ok, err := r.lookupCachedDownloadURL(dlCtx, key); err != nil {
			return nil, err
		} else if ok && (failedURL == "" || item.URL != failedURL) {
			return item, nil
		}
		if negErr := coord.checkNegative(flightKey); negErr != nil {
			return nil, negErr
		}

		var (
			item oneonefive.Download
			err  error
		)
		if r.fetchDownURL != nil {
			item, err = r.fetchDownURL(dlCtx, r.book.FileID, r.book.PickCode, r.ua)
		} else if r.client != nil {
			item, err = r.client.DownloadURL(dlCtx, r.book.FileID, r.book.PickCode, r.ua)
		} else {
			err = errors.New("115 client is not configured")
		}
		if err != nil {
			coord.recordFailure(flightKey, err)
			return nil, err
		}
		coord.clearFailure(flightKey)

		ttl := time.Duration(r.store.Int64Setting(dlCtx, "downurl_ttl_seconds", 1200)) * time.Second
		if ttl < time.Minute {
			ttl = time.Minute
		}
		now := time.Now().UTC()
		_, err = r.store.DB().ExecContext(dlCtx, `
INSERT INTO downurl_cache(cache_key,pick_code,ua_hash,url,user_agent,expire_at,created_at)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(cache_key) DO UPDATE SET
 url=excluded.url,user_agent=excluded.user_agent,expire_at=excluded.expire_at,created_at=excluded.created_at`,
			key, r.book.PickCode, uaHash, item.URL, item.UserAgent,
			now.Add(ttl).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
		return item, database.OptionalCacheWriteError(dlCtx, "upsert downurl_cache", err)
	})
	if err != nil {
		return oneonefive.Download{}, err
	}
	return val.(oneonefive.Download), nil
}

func (r *RemoteReaderAt) invalidateDownloadURL(ctx context.Context, failedURL string) {
	key, _ := r.downloadCacheKey()
	if failedURL != "" {
		_, _ = r.store.DB().ExecContext(ctx, `DELETE FROM downurl_cache WHERE cache_key=? AND url=?`, key, failedURL)
		return
	}
	_, _ = r.store.DB().ExecContext(ctx, `DELETE FROM downurl_cache WHERE cache_key=?`, key)
}

func (r *RemoteReaderAt) downloadCacheKey() (string, string) {
	sum := sha256.Sum256([]byte(r.ua))
	uaHash := hex.EncodeToString(sum[:])
	return r.book.PickCode + ":" + uaHash, uaHash
}

func ParseContentRangeSize(value string) (int64, error) {
	parts := strings.Split(value, "/")
	if len(parts) != 2 {
		return 0, errors.New("invalid Content-Range")
	}
	return strconv.ParseInt(parts[1], 10, 64)
}
