package archive

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	defaultVolumePrefetchRemainingPages = 10
	maxVolumePrefetchRemainingPages     = 100
	volumePrefetchPermanentCooldown     = 15 * time.Minute
	volumePrefetchTransientCooldown     = 60 * time.Second
	maxVolumePrefetchFailures           = 1024
)

type volumeIndexBuilder func(context.Context, database.Book) ([]PageEntry, error)

type volumePrefetchJob struct {
	key        string
	book       database.Book
	pageNumber int
	totalPages int
}

// VolumeIndexPrefetcher builds only the next Book's archive index. It has one
// worker so remote index reads are globally serialized, and pending contains
// both queued and active jobs so repeated near-end page requests are merged.
type VolumeIndexPrefetcher struct {
	store      *database.Store
	buildIndex volumeIndexBuilder
	logger     *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	jobs   chan volumePrefetchJob
	wg     sync.WaitGroup

	mu       sync.Mutex
	pending  map[string]struct{}
	failures map[string]time.Time
	nowFn    func() time.Time
}

func newVolumeIndexPrefetcher(
	store *database.Store,
	buildIndex volumeIndexBuilder,
	logger *slog.Logger,
) *VolumeIndexPrefetcher {
	ctx, cancel := context.WithCancel(context.Background())
	prefetcher := &VolumeIndexPrefetcher{
		store: store, buildIndex: buildIndex, logger: logger,
		ctx: ctx, cancel: cancel, jobs: make(chan volumePrefetchJob, 64),
		pending:  make(map[string]struct{}),
		failures: make(map[string]time.Time),
		nowFn:    time.Now,
	}
	prefetcher.wg.Add(1)
	go prefetcher.worker()
	return prefetcher
}

func (p *VolumeIndexPrefetcher) now() time.Time {
	if p == nil {
		return time.Now()
	}
	p.mu.Lock()
	fn := p.nowFn
	p.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (p *VolumeIndexPrefetcher) setNowFunc(fn func() time.Time) {
	p.mu.Lock()
	p.nowFn = fn
	p.mu.Unlock()
}

func (p *VolumeIndexPrefetcher) isCoolingDown(nextKey string) bool {
	now := p.now()
	p.mu.Lock()
	until, ok := p.failures[nextKey]
	if ok && !now.Before(until) {
		delete(p.failures, nextKey)
		ok = false
	}
	p.mu.Unlock()
	return ok && now.Before(until)
}

func (p *VolumeIndexPrefetcher) recordFailure(nextKey string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	ttl := volumePrefetchTransientCooldown
	if isPermanentVolumePrefetchError(err) {
		ttl = volumePrefetchPermanentCooldown
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.failures) >= maxVolumePrefetchFailures {
		for k, until := range p.failures {
			if !now.Before(until) {
				delete(p.failures, k)
			}
		}
		if len(p.failures) >= maxVolumePrefetchFailures {
			for k := range p.failures {
				delete(p.failures, k)
				break
			}
		}
	}
	p.failures[nextKey] = now.Add(ttl)
}

func (p *VolumeIndexPrefetcher) clearFailure(nextKey string) {
	p.mu.Lock()
	delete(p.failures, nextKey)
	p.mu.Unlock()
}

func isPermanentVolumePrefetchError(err error) bool {
	return errors.Is(err, ErrSolidRAR) ||
		errors.Is(err, ErrUnsupportedArchive) ||
		errors.Is(err, ErrInvalidZIP) ||
		errors.Is(err, ErrInvalidRAR) ||
		errors.Is(err, ErrInvalidPDF) ||
		errors.Is(err, ErrInvalidEPUB) ||
		errors.Is(err, ErrUnsupportedZIP) ||
		errors.Is(err, ErrUnsupportedRAR) ||
		errors.Is(err, ErrEPUBReflowUnsupported) ||
		errors.Is(err, ErrMultiVolumeRAR) ||
		errors.Is(err, ErrEncryptedRAR) ||
		errors.Is(err, ErrEncryptedPDF) ||
		errors.Is(err, ErrEPUBDRMUnsupported) ||
		errors.Is(err, ErrArchivePasswordRequired) ||
		errors.Is(err, ErrArchivePasswordInvalid) ||
		errors.Is(err, ErrVirtualRemoteBook)
}

func (p *VolumeIndexPrefetcher) Trigger(
	book database.Book,
	pageNumber, totalPages int,
) {
	if pageNumber < 1 || totalPages < 1 || pageNumber > totalPages {
		return
	}
	key := book.ID + "\x00" + BookVersion(book)
	p.mu.Lock()
	if _, exists := p.pending[key]; exists {
		p.mu.Unlock()
		return
	}
	p.pending[key] = struct{}{}
	p.mu.Unlock()

	job := volumePrefetchJob{
		key: key, book: book, pageNumber: pageNumber, totalPages: totalPages,
	}
	select {
	case p.jobs <- job:
	case <-p.ctx.Done():
		p.finish(key)
	default:
		p.finish(key)
		p.logger.Warn("next volume index prefetch queue is full", "book", book.ID)
	}
}

func (p *VolumeIndexPrefetcher) Close() {
	p.cancel()
	p.wg.Wait()
}

func (p *VolumeIndexPrefetcher) worker() {
	defer p.wg.Done()
	for {
		select {
		case <-p.ctx.Done():
			return
		case job := <-p.jobs:
			p.process(job)
			p.finish(job.key)
		}
	}
}

func (p *VolumeIndexPrefetcher) process(job volumePrefetchJob) {
	if !p.store.BoolSetting(p.ctx, "volume_index_prefetch_enabled", false) {
		return
	}
	remaining := p.store.Int64Setting(
		p.ctx, "volume_index_prefetch_remaining_pages",
		defaultVolumePrefetchRemainingPages,
	)
	if remaining < 1 || remaining > maxVolumePrefetchRemainingPages {
		remaining = defaultVolumePrefetchRemainingPages
	}
	if job.totalPages-job.pageNumber > int(remaining) {
		return
	}

	next, err := p.store.NextBookInSeries(p.ctx, job.book)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) {
		return
	}
	if err != nil {
		p.logger.Warn(
			"next volume index prefetch could not resolve the next book",
			"book", job.book.ID,
		)
		return
	}

	// Zero implicit unpacking iron rule: never open a cold EPUB in background volume prefetch. INVARIANT(§5.1)
	if IsEPUB(next.Name) {
		indexed, idxErr := p.store.HasArchiveIndexVersion(p.ctx, next.ID, BookVersion(next))
		if idxErr != nil || !indexed {
			return
		}
		return
	}

	nextKey := next.ID + "\x00" + BookVersion(next)
	if p.isCoolingDown(nextKey) {
		return
	}

	ctx, cancel := context.WithTimeout(
		database.WithOptionalCacheWrites(netlimit.WithLowPriority(p.ctx), p.logger),
		10*time.Minute,
	)
	defer cancel()
	pages, err := p.buildIndex(ctx, next)
	if err != nil {
		p.recordFailure(nextKey, err)
		if errors.Is(err, ErrVirtualRemoteBook) {
			return
		}
		p.logger.Warn(
			"next volume index prefetch failed",
			"book", next.ID,
			"reason", volumePrefetchErrorReason(err),
		)
		return
	}
	p.clearFailure(nextKey)
	p.logger.Info(
		"next volume index prefetched",
		"current_book", job.book.ID,
		"next_book", next.ID,
		"pages", len(pages),
	)
}

func (p *VolumeIndexPrefetcher) finish(key string) {
	p.mu.Lock()
	delete(p.pending, key)
	p.mu.Unlock()
}

func volumePrefetchErrorReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, ErrRangeNotSupported):
		return "range_not_supported"
	case errors.Is(err, ErrUnsupportedArchive):
		return "unsupported_archive"
	case errors.Is(err, ErrInvalidZIP), errors.Is(err, ErrInvalidRAR), errors.Is(err, ErrInvalidPDF), errors.Is(err, ErrInvalidEPUB):
		return "invalid_archive"
	case errors.Is(err, ErrUnsupportedZIP), errors.Is(err, ErrUnsupportedRAR), errors.Is(err, ErrEPUBReflowUnsupported):
		return "unsupported_archive_feature"
	case errors.Is(err, ErrSolidRAR):
		return "solid_rar"
	case errors.Is(err, ErrEncryptedRAR), errors.Is(err, ErrEncryptedPDF), errors.Is(err, ErrEPUBDRMUnsupported),
		errors.Is(err, ErrArchivePasswordRequired), errors.Is(err, ErrArchivePasswordInvalid):
		return "encrypted_archive"
	case errors.Is(err, ErrMultiVolumeRAR):
		return "multi_volume_rar"
	case errors.Is(err, ErrVirtualRemoteBook):
		return "virtual_remote_book"
	default:
		return "index_build_failed"
	}
}
