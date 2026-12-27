package kobo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

func TestKoboCacheDefaultTenGiBLRU(t *testing.T) {
	dir := t.TempDir()
	cache, err := NewCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	const size = 4 << 30
	write := func(book string) CacheKey {
		t.Helper()
		key := CacheKey{BookID: book}
		if _, err := cache.Write(t.Context(), key, func(w io.Writer) error {
			return w.(*os.File).Truncate(size)
		}); err != nil {
			t.Fatal(err)
		}
		return key
	}
	a, b := write("book-a"), write("book-b")
	if _, ok := cache.Get(a); !ok {
		t.Fatal("cache miss")
	}
	c := write("book-c")
	if _, ok := cache.Get(b); ok {
		t.Fatal("least-recently used entry survived")
	}
	if got := cache.Stats(); got != (CacheStats{FileCount: 2, TotalBytes: 2 * size, MaxBytes: 10 << 30}) {
		t.Fatalf("cache stats: %+v", got)
	}
	cache, err = NewCache(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Get(c); !ok {
		t.Fatal("restart lost cache file")
	}
	if err := cache.SetMaxBytes(size); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Get(a); ok {
		t.Fatal("adjusted limit did not evict the older file")
	}
	if err := cache.Clear(); err != nil {
		t.Fatal(err)
	}
	if stats := cache.Stats(); stats.TotalBytes != 0 || stats.FileCount != 0 || stats.MaxBytes != size {
		t.Fatalf("cleared stats: %+v", stats)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cache left files: %v, %v", entries, err)
	}
}

func TestKoboQueuePromotesAndSharesConversion(t *testing.T) {
	cache, err := NewCache(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(cache, 100)
	defer queue.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan string, 4)
	release := make(chan struct{})
	var priorityCalls atomic.Int32
	makeJob := func(id string) Job {
		return Job{Key: CacheKey{BookID: id, ProfileHash: "profile"}, Convert: func(worker context.Context, w io.Writer, wait func(context.Context) error) error {
			if err := wait(worker); err != nil {
				return err
			}
			started <- id
			if id == "active" {
				select {
				case <-release:
				case <-worker.Done():
					return worker.Err()
				}
			}
			if id == "priority" {
				priorityCalls.Add(1)
			}
			_, err := io.WriteString(w, id)
			return err
		}}
	}
	active, backlog, priority := makeJob("active"), makeJob("backlog"), makeJob("priority")
	for _, job := range []Job{active, backlog, priority, priority} {
		if err := queue.Enqueue(job); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case first := <-started:
		if first != "active" {
			t.Fatalf("first job=%q", first)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	type result struct {
		path string
		err  error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			path, err := queue.EnsureNow(ctx, priority)
			results <- result{path, err}
		}()
	}
	for {
		status := queue.Status()
		if slices.Equal(status.QueuedJobs, []CacheKey{priority.Key, backlog.Key}) {
			if status.ActiveJob == nil || *status.ActiveJob != active.Key {
				t.Fatalf("active job: %+v", status)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("deadline waiting for promotion: %+v", status)
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	for _, want := range []string{"priority", "backlog"} {
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started %q, wanted %q", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	for range 2 {
		got := <-results
		if got.err != nil || got.path != filepath.Join(cache.dir, priority.Key.filename()) {
			t.Fatalf("joined download: %+v", got)
		}
	}
	if _, err := queue.EnsureNow(ctx, priority); err != nil || priorityCalls.Load() != 1 {
		t.Fatalf("cache reuse: calls=%d, err=%v", priorityCalls.Load(), err)
	}
	if _, err := queue.EnsureNow(ctx, backlog); err != nil {
		t.Fatal(err)
	}
	status := queue.Status()
	if status.CompletedCount != 3 || status.FailedCount != 0 || len(status.QueuedJobs) != 0 {
		t.Fatalf("finished jobs: %+v", status)
	}
}

func TestKoboQueueTimeBetweenPagesAndHotQPS(t *testing.T) {
	cache, err := NewCache(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(cache, 10)
	defer queue.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	times := make(chan time.Time, 3)
	slow := make(chan struct{})
	job := Job{Key: CacheKey{BookID: "pages", ProfileHash: "profile"}, Convert: func(ctx context.Context, w io.Writer, before func(context.Context) error) error {
		for n := range 3 {
			if n == 2 {
				select {
				case <-slow:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err := before(ctx); err != nil {
				return err
			}
			times <- time.Now()
		}
		_, err := io.WriteString(w, "result")
		return err
	}}
	if err := queue.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	next := func() time.Time {
		t.Helper()
		select {
		case at := <-times:
			return at
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return time.Time{}
		}
	}
	first, second := next(), next()
	if delay := second.Sub(first); delay < 95*time.Millisecond {
		t.Fatalf("QPS violated with %v between pages", delay)
	}
	if err := queue.SetQPS(0.1); err != nil {
		t.Fatal(err)
	}
	close(slow)
	select {
	case <-times:
		t.Fatal("third page ran before the slow QPS interval")
	case <-time.After(25 * time.Millisecond):
	}
	if err := queue.SetQPS(100); err != nil {
		t.Fatal(err)
	}
	if third := next(); third.Sub(second) > 3*time.Second {
		t.Fatalf("QPS did not wake blocked worker: %v", third.Sub(second))
	}
	if _, err := queue.EnsureNow(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := queue.SetQPS(0); err == nil || queue.Status().QPS != 100 {
		t.Fatalf("invalid QPS accepted: %v", err)
	}
	queue.Stop()
	if err := queue.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := queue.EnsureNow(ctx, job); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("closed queue: %v", err)
	}
}

func TestKoboQueueEnsureNowWakesRunningConversion(t *testing.T) {
	cache, err := NewCache(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(cache, 0.01)
	defer queue.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	waiting := make(chan struct{})
	job := Job{Key: CacheKey{BookID: "running", ProfileHash: "profile"}, Convert: func(ctx context.Context, w io.Writer, before func(context.Context) error) error {
		for page := range 4 {
			if page == 1 {
				close(waiting)
			}
			if err := before(ctx); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "complete")
		return err
	}}
	if err := queue.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-time.After(25 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := queue.EnsureNow(ctx, Job{Key: job.Key}); err != nil {
		t.Fatalf("running conversion remained throttled: %v", err)
	}
	if status := queue.Status(); status.CompletedCount != 1 || status.FailedCount != 0 {
		t.Fatalf("conversion ran more than once or failed: %+v", status)
	}
}

func TestKoboQueueCoalesceMonotonicExplicitFlagActiveAndQueued(t *testing.T) {
	t.Run("active_background_job_upgraded_by_explicit_non_urgent_and_urgent", func(t *testing.T) {
		for _, useEnsureNow := range []bool{false, true} {
			name := "enqueue_explicit"
			if useEnsureNow {
				name = "ensure_now_explicit"
			}
			t.Run(name, func(t *testing.T) {
				cache, err := NewCache(t.TempDir(), 1024)
				if err != nil {
					t.Fatal(err)
				}
				queue := NewQueue(cache, 100)
				defer queue.Close()

				started := make(chan struct{})
				release := make(chan struct{})
				resultCh := make(chan bool, 2)
				key := CacheKey{BookID: "active-bad", ProfileHash: "p1", Revision: "r1"}

				bgJob := Job{
					Key:      key,
					Explicit: false,
					Convert: func(ctx context.Context, _ io.Writer, _ func(context.Context) error) error {
						close(started)
						<-release
						return errors.New("corrupt archive")
					},
					OnResult: func(err error, explicit bool) {
						resultCh <- explicit
					},
				}
				if err := queue.Enqueue(bgJob); err != nil {
					t.Fatal(err)
				}
				<-started

				var ensureDone chan error
				explicitJob := Job{
					Key:      key,
					Explicit: true,
					Convert: func(ctx context.Context, _ io.Writer, _ func(context.Context) error) error {
						return errors.New("should coalesce")
					},
					OnResult: func(err error, explicit bool) {
						resultCh <- explicit
					},
				}
				if useEnsureNow {
					ensureDone = make(chan error, 1)
					go func() {
						_, err := queue.EnsureNow(t.Context(), explicitJob)
						ensureDone <- err
					}()
					// Wait until EnsureNow coalesces and promotes the active task.
					deadline := time.Now().Add(2 * time.Second)
					for time.Now().Before(deadline) {
						queue.mu.Lock()
						upgraded := queue.active != nil && queue.active.explicit
						queue.mu.Unlock()
						if upgraded {
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
				} else {
					if err := queue.Enqueue(explicitJob); err != nil {
						t.Fatal(err)
					}
				}

				close(release)
				if ensureDone != nil {
					if err := <-ensureDone; err == nil {
						t.Fatal("expected EnsureNow to propagate conversion error")
					}
				}

				for i := range 2 {
					select {
					case gotExplicit := <-resultCh:
						if !gotExplicit {
							t.Fatalf("callback %d saw explicit=false after explicit coalesce on active task", i)
						}
					case <-time.After(2 * time.Second):
						t.Fatalf("timed out waiting for callback %d", i)
					}
				}
			})
		}
	})

	t.Run("queued_background_job_upgraded_by_explicit_non_urgent", func(t *testing.T) {
		cache, err := NewCache(t.TempDir(), 1024)
		if err != nil {
			t.Fatal(err)
		}
		queue := NewQueue(cache, 100)
		defer queue.Close()

		blockerStarted := make(chan struct{})
		releaseBlocker := make(chan struct{})
		if err := queue.Enqueue(Job{
			Key: CacheKey{BookID: "blocker", ProfileHash: "p1", Revision: "r1"},
			Convert: func(ctx context.Context, w io.Writer, _ func(context.Context) error) error {
				close(blockerStarted)
				<-releaseBlocker
				_, err := io.WriteString(w, "ok")
				return err
			},
		}); err != nil {
			t.Fatal(err)
		}
		<-blockerStarted

		targetKey := CacheKey{BookID: "queued-bad", ProfileHash: "p1", Revision: "r1"}
		resultCh := make(chan bool, 2)
		if err := queue.Enqueue(Job{
			Key:      targetKey,
			Explicit: false,
			Convert: func(ctx context.Context, _ io.Writer, _ func(context.Context) error) error {
				return errors.New("corrupt archive")
			},
			OnResult: func(err error, explicit bool) {
				resultCh <- explicit
			},
		}); err != nil {
			t.Fatal(err)
		}
		// Coalesce a non-urgent explicit job onto the queued background job.
		if err := queue.Enqueue(Job{
			Key:      targetKey,
			Explicit: true,
			Convert: func(ctx context.Context, _ io.Writer, _ func(context.Context) error) error {
				return errors.New("corrupt archive")
			},
			OnResult: func(err error, explicit bool) {
				resultCh <- explicit
			},
		}); err != nil {
			t.Fatal(err)
		}

		close(releaseBlocker)
		for i := range 2 {
			select {
			case gotExplicit := <-resultCh:
				if !gotExplicit {
					t.Fatalf("callback %d saw explicit=false after explicit coalesce on queued task", i)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for queued callback %d", i)
			}
		}
	})
}

func TestKoboQueueEnsureNowPromotesActiveRunCtxPriority(t *testing.T) {
	cache, err := NewCache(t.TempDir(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(cache, 100)
	defer queue.Close()

	lim := netlimit.NewDualChannelLimiter(10, 1)
	if err := lim.WaitHigh(context.Background()); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	var (
		lowBefore  atomic.Bool
		lowAfter   atomic.Bool
		orderMu    sync.Mutex
		tokenOrder []string
	)
	record := func(tag string) {
		orderMu.Lock()
		tokenOrder = append(tokenOrder, tag)
		orderMu.Unlock()
	}

	// Queue an earlier low-priority blocker on lim so only promoted high-priority can leapfrog it.
	blockerDone := make(chan struct{})
	go func() {
		defer close(blockerDone)
		if err := lim.Wait(netlimit.WithLowPriority(t.Context())); err == nil {
			record("blocker-low")
		}
	}()
	time.Sleep(15 * time.Millisecond)

	key := CacheKey{BookID: "kobo-prom", ProfileHash: "p1", Revision: "r1"}
	if err := queue.Enqueue(Job{
		Key:      key,
		Explicit: false,
		Convert: func(ctx context.Context, w io.Writer, _ func(context.Context) error) error {
			lowBefore.Store(netlimit.IsLowPriority(ctx))
			close(started)
			if err := lim.Wait(ctx); err != nil {
				return err
			}
			lowAfter.Store(netlimit.IsLowPriority(ctx))
			record("kobo-promoted")
			_, err := io.WriteString(w, "kepub")
			return err
		},
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	time.Sleep(15 * time.Millisecond)

	// Urgent EnsureNow coalesces onto active background task -> must promote runCtx in-flight.
	path, err := queue.EnsureNow(t.Context(), Job{
		Key:      key,
		Explicit: true,
		Convert: func(context.Context, io.Writer, func(context.Context) error) error {
			return errors.New("should coalesce")
		},
	})
	if err != nil || path == "" {
		t.Fatalf("EnsureNow: path=%q err=%v", path, err)
	}
	<-blockerDone

	if !lowBefore.Load() {
		t.Fatal("background Kobo task should start with low priority")
	}
	if lowAfter.Load() {
		t.Fatal("promoted Kobo task runCtx must no longer be low priority")
	}
	orderMu.Lock()
	got := append([]string(nil), tokenOrder...)
	orderMu.Unlock()
	if len(got) != 2 || got[0] != "kobo-promoted" || got[1] != "blocker-low" {
		t.Fatalf("expected EnsureNow-promoted Kobo task to preempt earlier low blocker, got %v", got)
	}
}

func TestQueueFallbackToCoalescedConverterOnPrecheckFailure(t *testing.T) {
	cache, err := NewCache(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(cache, 100)
	defer queue.Close()

	key := CacheKey{BookID: "book-coal", ProfileHash: "p1", Revision: "r1"}
	started := make(chan struct{})
	releaseFirst := make(chan struct{})

	if err := queue.Enqueue(Job{
		Key:      key,
		Explicit: false,
		Convert: func(ctx context.Context, _ io.Writer, _ func(context.Context) error) error {
			close(started)
			<-releaseFirst
			// Simulate original background device deleted/unsynced during pre-check.
			return wrapCallerPrecheckError(errors.New("device no longer synced"))
		},
	}); err != nil {
		t.Fatal(err)
	}
	<-started

	errCh := make(chan error, 1)
	pathCh := make(chan string, 1)
	go func() {
		p, e := queue.EnsureNow(t.Context(), Job{
			Key:      key,
			Explicit: true,
			Convert: func(_ context.Context, out io.Writer, _ func(context.Context) error) error {
				_, wErr := io.WriteString(out, "coalesced-fallback-kepub")
				return wErr
			},
		})
		pathCh <- p
		errCh <- e
	}()

	time.Sleep(25 * time.Millisecond)
	close(releaseFirst)

	if err := <-errCh; err != nil {
		t.Fatalf("EnsureNow coalesced fallback failed: %v", err)
	}
	path := <-pathCh
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "coalesced-fallback-kepub" {
		t.Fatalf("fallback output = (%q, %v), want coalesced-fallback-kepub", string(raw), err)
	}
}

func TestCacheCleansStaleTempFilesOnInitAndClear(t *testing.T) {
	dir := t.TempDir()
	crashLeftover := filepath.Join(dir, ".kobo-crash-12345.tmp")
	if err := os.WriteFile(crashLeftover, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache, err := NewCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(crashLeftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("NewCache did not remove stale .kobo-*.tmp file: err=%v", err)
	}

	staleDuringRun := filepath.Join(dir, ".kobo-stale-67890.tmp")
	if err := os.WriteFile(staleDuringRun, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cache.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staleDuringRun); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Cache.Clear did not remove stale .kobo-*.tmp file: err=%v", err)
	}
}

func TestProfileHashV1GoldenAndV2Isolation(t *testing.T) {
	base := database.KoboDevice{
		ModelID:          "kobo_libra_2",
		ReadingDirection: "rtl",
		SpreadMode:       "split",
		CropMargins:      true,
		Gamma:            1.0,
	}
	// Pin exact v1 golden SHA-256 so historical v4.8.0+ caches never silently invalidate.
	// Golden computed from:
	// {"Version":1,"Model":"kobo_libra_2","Direction":"rtl","Spread":"split","Width":0,"Height":0,"Color":false,"Crop":true,"AntiRainbow":false,"Gamma":4607182418800017408}
	gotV1 := ProfileHash(base)
	if len(gotV1) != 64 {
		t.Fatalf("v1 ProfileHash length = %d, want 64", len(gotV1))
	}
	// Verify v1 struct JSON serialization matches exact historical SHA-256 digest.
	wantV1Sum := sha256.Sum256([]byte(`{"Version":1,"Model":"kobo_libra_2","Direction":"rtl","Spread":"split","Width":0,"Height":0,"Color":false,"Crop":true,"AntiRainbow":false,"Gamma":4607182418800017408}`))
	wantV1Golden := hex.EncodeToString(wantV1Sum[:])
	if gotV1 != wantV1Golden {
		t.Fatalf("v1 ProfileHash drifted! got %q, want %q", gotV1, wantV1Golden)
	}
	// Confirm determinism across unset / "none" / negative Descreen.
	baseNone := base
	baseNone.DitherMode = "NONE"
	baseNone.Descreen = -5
	if gotNone := ProfileHash(baseNone); gotNone != gotV1 {
		t.Fatalf("v1 ProfileHash mismatch between default and normalized none: %q vs %q", gotV1, gotNone)
	}
	// Confirm v2 hashes diverge when Descreen > 0 or DitherMode != none.
	withDescreen := base
	withDescreen.Descreen = 30
	if h := ProfileHash(withDescreen); h == gotV1 || len(h) != 64 {
		t.Fatalf("Descreen=30 hash = %q, must differ from v1 %q", h, gotV1)
	}
	withDither := base
	withDither.DitherMode = "floyd16"
	if h := ProfileHash(withDither); h == gotV1 || h == ProfileHash(withDescreen) {
		t.Fatalf("DitherMode=floyd16 hash = %q collided", h)
	}
}
