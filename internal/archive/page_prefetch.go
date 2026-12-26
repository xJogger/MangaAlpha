package archive

// INVARIANT(§3.4)

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	maxPagePrefetchWorkers = 2
	pagePrefetchTimeout    = 15 * time.Second
)

type prefetchSession struct {
	anchorPage    int
	nextPage      int
	targetEndPage int
	startedAt     time.Time
	seq           uint64
	cancel        context.CancelFunc
}

type pagePrefetcher struct {
	ctx    context.Context
	cancel context.CancelFunc
	logger *slog.Logger
	read   func(context.Context, database.Book, int) (PageData, error)

	mu      sync.Mutex
	nextSeq uint64
	active  map[string]*prefetchSession
	workers sync.WaitGroup
}

func newPagePrefetcher(read func(context.Context, database.Book, int) (PageData, error)) *pagePrefetcher {
	ctx, cancel := context.WithCancel(context.Background())
	return &pagePrefetcher{
		ctx:    ctx,
		cancel: cancel,
		read:   read,
		active: make(map[string]*prefetchSession),
	}
}

// start schedules or updates a sliding-window background page prefetch for book.
//   - Sequential reads inside [anchorPage, targetEndPage] extend the window in place without canceling.
//   - Forward/backward jumps outside [anchorPage, targetEndPage] cancel the stale session immediately
//     and start a new window at afterPage+1.
//   - Switching books while all worker slots are occupied evicts and cancels the oldest session.
func (p *pagePrefetcher) start(book database.Book, afterPage, count int) bool {
	if p == nil || count <= 0 {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return false
	}

	desiredEnd := afterPage + count
	if existing, ok := p.active[book.ID]; ok {
		if afterPage >= existing.anchorPage && afterPage <= existing.targetEndPage {
			existing.anchorPage = afterPage
			if desiredEnd > existing.targetEndPage {
				existing.targetEndPage = desiredEnd
			}
			if existing.nextPage <= afterPage {
				existing.nextPage = afterPage + 1
			}
			return false
		}
		delete(p.active, book.ID)
		existing.cancel()
	} else if len(p.active) >= maxPagePrefetchWorkers {
		p.evictOldestLocked()
	}

	sessCtx, sessCancel := context.WithTimeout(
		database.WithOptionalCacheWrites(netlimit.WithLowPriority(p.ctx), p.logger),
		pagePrefetchTimeout,
	)
	p.nextSeq++
	sess := &prefetchSession{
		anchorPage:    afterPage,
		nextPage:      afterPage + 1,
		targetEndPage: desiredEnd,
		startedAt:     time.Now(),
		seq:           p.nextSeq,
		cancel:        sessCancel,
	}
	p.active[book.ID] = sess
	p.workers.Add(1)
	go func() {
		defer p.workers.Done()
		defer sessCancel()
		defer func() {
			p.mu.Lock()
			if p.active[book.ID] == sess {
				delete(p.active, book.ID)
			}
			p.mu.Unlock()
		}()
		for {
			if sessCtx.Err() != nil {
				return
			}
			p.mu.Lock()
			if p.active[book.ID] != sess {
				p.mu.Unlock()
				return
			}
			page := sess.nextPage
			end := sess.targetEndPage
			if page > end {
				p.mu.Unlock()
				return
			}
			sess.nextPage = page + 1
			p.mu.Unlock()

			result, err := p.read(sessCtx, book, page)
			if err != nil || (result.TotalPages > 0 && page >= result.TotalPages) {
				return
			}
		}
	}()
	return true
}

func (p *pagePrefetcher) evictOldestLocked() {
	var (
		oldestID   string
		oldestSess *prefetchSession
	)
	for id, sess := range p.active {
		if oldestSess == nil ||
			sess.startedAt.Before(oldestSess.startedAt) ||
			(sess.startedAt.Equal(oldestSess.startedAt) && sess.seq < oldestSess.seq) {
			oldestID = id
			oldestSess = sess
		}
	}
	if oldestSess != nil {
		delete(p.active, oldestID)
		oldestSess.cancel()
	}
}

// preemptIfOutside immediately cancels an active prefetch session for bookID when an
// interactive foreground read jumps outside [anchorPage, targetEndPage], and evicts
// the oldest session on cross-book reads when all prefetch slots are saturated.
func (p *pagePrefetcher) preemptIfOutside(bookID string, page int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if sess, ok := p.active[bookID]; ok {
		if page < sess.anchorPage || page > sess.targetEndPage {
			delete(p.active, bookID)
			sess.cancel()
		}
	} else if len(p.active) >= maxPagePrefetchWorkers {
		p.evictOldestLocked()
	}
	p.mu.Unlock()
}

func (p *pagePrefetcher) close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.cancel()
	for id, sess := range p.active {
		sess.cancel()
		delete(p.active, id)
	}
	p.mu.Unlock()
	p.workers.Wait()
}
