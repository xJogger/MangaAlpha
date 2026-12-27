package kobo

import (
	"container/list"
	"context"
	"errors"
	"io"
	"math"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const DefaultConversionQPS = 1.0

var ErrQueueClosed = errors.New("Kobo conversion queue closed")

type Job struct {
	Key CacheKey
	// Explicit marks a user- or download-initiated request. Coalescing an
	// explicit job onto an existing queued or active task monotonically
	// upgrades the task so background-only failure cooldowns are suppressed.
	Explicit bool
	// Convert invokes waitPage before reading and processing each source page.
	Convert func(ctx context.Context, out io.Writer, waitPage func(context.Context) error) error
	// OnResult is optionally invoked after Convert and Cache.Write finish.
	// explicit is true if the original or any coalesced job had Explicit=true.
	OnResult func(err error, explicit bool)
}

type QueueStatus struct {
	ActiveJob      *CacheKey  `json:"activeJob"`
	QueuedJobs     []CacheKey `json:"queuedJobs"`
	CompletedCount uint64     `json:"completedCount"`
	FailedCount    uint64     `json:"failedCount"`
	QPS            float64    `json:"qps"`
}

type callerPrecheckError struct {
	err error
}

func (e callerPrecheckError) Error() string { return e.err.Error() }
func (e callerPrecheckError) Unwrap() error { return e.err }

func wrapCallerPrecheckError(err error) error {
	if err == nil {
		return nil
	}
	return callerPrecheckError{err: err}
}

func isCallerPrecheckError(err error) bool {
	var target callerPrecheckError
	return errors.As(err, &target)
}

type convertFunc func(ctx context.Context, out io.Writer, waitPage func(context.Context) error) error

type conversionTask struct {
	job             Job
	element         *list.Element
	done            chan struct{}
	urgent          chan struct{}
	promoted        bool                             // guarded by Queue.mu
	explicit        bool                             // guarded by Queue.mu, monotonic false -> true
	promotePriority func()                           // guarded by Queue.mu; upgrades in-flight runCtx priority
	converts        []convertFunc                    // guarded by Queue.mu; fallback converters from coalesced callers
	onResults       []func(err error, explicit bool) // guarded by Queue.mu
	path            string
	err             error
}

type Queue struct {
	cache  *Cache
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wakeup chan struct{}

	mu                sync.Mutex
	tasks             map[CacheKey]*conversionTask
	pending           list.List
	active            *conversionTask
	completed, failed uint64
	limiter           *rate.Limiter
	qpsChanged        chan struct{}
}

func NewQueue(cache *Cache, qps float64) *Queue {
	if !validQPS(qps) {
		qps = DefaultConversionQPS
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &Queue{
		cache: cache, ctx: ctx, cancel: cancel, done: make(chan struct{}), wakeup: make(chan struct{}, 1),
		tasks: make(map[CacheKey]*conversionTask), limiter: rate.NewLimiter(rate.Limit(qps), 1), qpsChanged: make(chan struct{}),
	}
	go q.run()
	return q
}

func validQPS(qps float64) bool {
	return qps > 0 && !math.IsInf(qps, 0)
}

func (q *Queue) SetQPS(qps float64) error {
	if !validQPS(qps) {
		return errors.New("Kobo conversion QPS must be finite and positive")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limiter.SetLimit(rate.Limit(qps))
	close(q.qpsChanged)
	q.qpsChanged = make(chan struct{})
	return nil
}

func (q *Queue) Enqueue(job Job) error {
	_, _, err := q.submit(job, false)
	return err
}

func (q *Queue) EnsureNow(ctx context.Context, job Job) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	task, path, err := q.submit(job, true)
	if task == nil {
		return path, err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-task.done:
		return task.path, task.err
	}
}

func (q *Queue) mergeExistingTaskLocked(task *conversionTask, job Job, urgent bool) func() {
	if job.Explicit {
		task.explicit = true
	}
	if job.OnResult != nil {
		task.onResults = append(task.onResults, job.OnResult)
	}
	if job.Convert != nil {
		if task.element != nil && (urgent || job.Explicit) {
			task.job = job
			task.converts = append([]convertFunc{job.Convert}, task.converts...)
		} else {
			task.converts = append(task.converts, job.Convert)
		}
	}
	if !urgent {
		return nil
	}
	promoteFn := task.promote()
	if task.element != nil {
		q.pending.MoveToFront(task.element)
	}
	return promoteFn
}

func (q *Queue) submit(job Job, urgent bool) (*conversionTask, string, error) {
	var promoteFn func()
	defer func() {
		if promoteFn != nil {
			promoteFn()
		}
	}()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ctx.Err() != nil {
		return nil, "", ErrQueueClosed
	}
	if task := q.tasks[job.Key]; task != nil {
		promoteFn = q.mergeExistingTaskLocked(task, job, urgent)
		return task, "", nil
	}
	if path, ok := q.cache.Get(job.Key); ok {
		return nil, path, nil
	}
	if job.Key.BookID == "" || job.Key.ProfileHash == "" || job.Convert == nil {
		return nil, "", errors.New("invalid Kobo conversion job")
	}
	task := &conversionTask{
		job:      job,
		done:     make(chan struct{}),
		urgent:   make(chan struct{}),
		explicit: job.Explicit,
		converts: []convertFunc{job.Convert},
	}
	if job.OnResult != nil {
		task.onResults = append(task.onResults, job.OnResult)
	}
	if urgent {
		promoteFn = task.promote()
		task.element = q.pending.PushFront(task)
	} else {
		task.element = q.pending.PushBack(task)
	}
	q.tasks[job.Key] = task
	select {
	case q.wakeup <- struct{}{}:
	default:
	}
	return task, "", nil
}

func (q *Queue) Status() QueueStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	status := QueueStatus{
		QueuedJobs: make([]CacheKey, 0, q.pending.Len()), CompletedCount: q.completed,
		FailedCount: q.failed, QPS: float64(q.limiter.Limit()),
	}
	if q.active != nil {
		key := q.active.job.Key
		status.ActiveJob = &key
	}
	for next := q.pending.Front(); next != nil; next = next.Next() {
		status.QueuedJobs = append(status.QueuedJobs, next.Value.(*conversionTask).job.Key)
	}
	return status
}

func (q *Queue) Stop() { q.cancel() }

func (q *Queue) Wait(ctx context.Context) error {
	select {
	case <-q.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (q *Queue) Close() {
	q.Stop()
	<-q.done
}

func (q *Queue) run() {
	defer close(q.done)
	for {
		q.mu.Lock()
		if q.ctx.Err() != nil {
			for _, task := range q.tasks {
				task.err = ErrQueueClosed
				close(task.done)
			}
			clear(q.tasks)
			q.pending.Init()
			q.mu.Unlock()
			return
		}
		next := q.pending.Front()
		if next == nil {
			q.mu.Unlock()
			select {
			case <-q.ctx.Done():
			case <-q.wakeup:
			}
			continue
		}
		task := q.pending.Remove(next).(*conversionTask)
		task.element, q.active = nil, task
		key := task.job.Key
		runCtx := q.ctx
		if !task.explicit && !task.promoted {
			var promoteFn func()
			runCtx, promoteFn = netlimit.WithPromotableLowPriority(runCtx)
			task.promotePriority = promoteFn
		}
		q.mu.Unlock()
		path, err := q.executeTask(runCtx, key, task)
		// Detach key from q.tasks before invoking callbacks so no concurrent submit can
		// coalesce onto this completed task, while keeping q.active set until callbacks
		// finish so Status() / <-task.done observe post-callback state consistently.
		q.mu.Lock()
		task.promotePriority = nil
		delete(q.tasks, key)
		explicit := task.explicit
		callbacks := task.onResults
		task.onResults = nil
		q.mu.Unlock()
		for _, fn := range callbacks {
			fn(err, explicit)
		}
		q.mu.Lock()
		q.active, task.path, task.err = nil, path, err
		if err != nil {
			q.failed++
		} else {
			q.completed++
		}
		close(task.done)
		q.mu.Unlock()
	}
}

func (q *Queue) executeTask(runCtx context.Context, key CacheKey, task *conversionTask) (string, error) {
	tried := 0
	var (
		path string
		err  error
	)
	for {
		q.mu.Lock()
		var convert convertFunc
		if tried < len(task.converts) {
			convert = task.converts[tried]
			tried++
		}
		q.mu.Unlock()
		if convert == nil {
			break
		}
		path, err = q.cache.Write(runCtx, key, func(out io.Writer) error {
			return convert(runCtx, out, func(ctx context.Context) error {
				return q.waitPage(ctx, task)
			})
		})
		if err == nil || runCtx.Err() != nil || !isCallerPrecheckError(err) {
			return path, err
		}
	}
	return path, err
}

func (t *conversionTask) promote() func() {
	if !t.promoted {
		t.promoted = true
		close(t.urgent)
	}
	fn := t.promotePriority
	t.promotePriority = nil
	return fn
}

func (q *Queue) waitPage(ctx context.Context, task *conversionTask) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		q.mu.Lock()
		if task.promoted {
			q.mu.Unlock()
			return ctx.Err()
		}
		now := time.Now()
		reservation := q.limiter.ReserveN(now, 1)
		delay := reservation.DelayFrom(now)
		if delay <= 0 {
			q.mu.Unlock()
			return ctx.Err()
		}
		// Only this worker consumes tokens. Reserve and release to calculate
		// the delay without leaving a reservation behind at an old QPS.
		reservation.CancelAt(now)
		changed := q.qpsChanged
		q.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-task.urgent:
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}
