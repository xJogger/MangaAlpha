package archive

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

func TestPagePrefetchSlidingWindowPreemptionAndEviction(t *testing.T) {
	type readEvent struct {
		book string
		page int
	}

	t.Run("sequential read extends window without canceling", func(t *testing.T) {
		gate := make(chan struct{})
		started := make(chan readEvent, 16)
		var (
			mu    sync.Mutex
			pages []int
		)
		p := newPagePrefetcher(func(ctx context.Context, book database.Book, page int) (PageData, error) {
			if !netlimit.IsLowPriority(ctx) {
				t.Errorf("prefetch read must carry netlimit.WithLowPriority")
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > pagePrefetchTimeout {
				t.Error("prefetch work has no bounded deadline")
			}
			started <- readEvent{book.ID, page}
			if page == 4 {
				select {
				case <-gate:
				case <-ctx.Done():
					return PageData{}, ctx.Err()
				}
			}
			mu.Lock()
			pages = append(pages, page)
			mu.Unlock()
			return PageData{TotalPages: 20}, nil
		})
		t.Cleanup(p.close)

		book := database.Book{ID: "seq-book"}
		if !p.start(book, 3, 2) {
			t.Fatal("expected initial prefetch to start")
		}
		select {
		case ev := <-started:
			if ev != (readEvent{"seq-book", 4}) {
				t.Fatalf("unexpected first prefetch: %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("page 4 prefetch did not start")
		}
		// Duplicate and sequential next-page turns inside [3, 5] must extend in place without restarting.
		if p.start(book, 3, 2) {
			t.Fatal("duplicate sequential prefetch should coalesce")
		}
		if p.start(book, 4, 2) {
			t.Fatal("sequential turn to page 4 inside [3, 5] should extend without canceling")
		}
		close(gate)

		for _, wantPage := range []int{5, 6} {
			select {
			case ev := <-started:
				if ev.page != wantPage {
					t.Fatalf("expected extended page %d, got %+v", wantPage, ev)
				}
			case <-time.After(time.Second):
				t.Fatalf("extended page %d was not prefetched", wantPage)
			}
		}
		p.close()
		mu.Lock()
		got := append([]int(nil), pages...)
		mu.Unlock()
		if len(got) != 3 || got[0] != 4 || got[1] != 5 || got[2] != 6 {
			t.Fatalf("expected pages [4 5 6], got %v", got)
		}
		if p.start(book, 3, 2) {
			t.Fatal("prefetch accepted after shutdown")
		}
	})

	t.Run("forward and backward jumps cancel stale window immediately", func(t *testing.T) {
		started := make(chan readEvent, 16)
		canceled := make(chan readEvent, 16)
		p := newPagePrefetcher(func(ctx context.Context, book database.Book, page int) (PageData, error) {
			started <- readEvent{book.ID, page}
			<-ctx.Done()
			canceled <- readEvent{book.ID, page}
			return PageData{}, ctx.Err()
		})
		t.Cleanup(p.close)

		book := database.Book{ID: "jump-book"}
		if !p.start(book, 1, 4) {
			t.Fatal("expected initial prefetch to start")
		}
		if ev := <-started; ev.page != 2 {
			t.Fatalf("expected page 2, got %+v", ev)
		}

		// Jump forward to page 80 (outside [1, 5]): must cancel page 2 in < 10ms and start page 81.
		jumpAt := time.Now()
		if !p.start(book, 80, 4) {
			t.Fatal("expected forward jump to spawn new session")
		}
		select {
		case ev := <-canceled:
			if ev.page != 2 {
				t.Fatalf("expected page 2 canceled, got %+v", ev)
			}
			if elapsed := time.Since(jumpAt); elapsed > 20*time.Millisecond {
				t.Fatalf("forward jump cancel took %v, want < 20ms", elapsed)
			}
		case <-time.After(time.Second):
			t.Fatal("stale page 2 was not canceled on forward jump")
		}
		if ev := <-started; ev.page != 81 {
			t.Fatalf("expected page 81 after forward jump, got %+v", ev)
		}

		// Jump backward to page 10 (outside [80, 84]): must cancel page 81 and start page 11.
		if !p.start(book, 10, 2) {
			t.Fatal("expected backward jump to spawn new session")
		}
		select {
		case ev := <-canceled:
			if ev.page != 81 {
				t.Fatalf("expected page 81 canceled, got %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("stale page 81 was not canceled on backward jump")
		}
		if ev := <-started; ev.page != 11 {
			t.Fatalf("expected page 11 after backward jump, got %+v", ev)
		}

		p.close()
		if len(p.active) != 0 {
			t.Fatalf("expected 0 active sessions after close, got %d", len(p.active))
		}
	})

	t.Run("cross-book switch evicts oldest active session", func(t *testing.T) {
		started := make(chan readEvent, 16)
		canceled := make(chan readEvent, 16)
		p := newPagePrefetcher(func(ctx context.Context, book database.Book, page int) (PageData, error) {
			started <- readEvent{book.ID, page}
			<-ctx.Done()
			canceled <- readEvent{book.ID, page}
			return PageData{}, ctx.Err()
		})
		t.Cleanup(p.close)

		if !p.start(database.Book{ID: "book-1"}, 1, 2) {
			t.Fatal("book-1 should start")
		}
		<-started
		if !p.start(database.Book{ID: "book-2"}, 1, 2) {
			t.Fatal("book-2 should start")
		}
		<-started

		// Starting book-3 when 2/2 slots are occupied must evict and cancel book-1 (oldest).
		if !p.start(database.Book{ID: "book-3"}, 1, 2) {
			t.Fatal("book-3 should evict oldest book and start")
		}
		select {
		case ev := <-canceled:
			if ev.book != "book-1" {
				t.Fatalf("expected oldest book-1 evicted, got %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("oldest book-1 was not evicted")
		}
		select {
		case ev := <-started:
			if ev.book != "book-3" {
				t.Fatalf("expected book-3 started, got %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("book-3 did not start")
		}

		p.mu.Lock()
		activeCount := len(p.active)
		_, has2 := p.active["book-2"]
		_, has3 := p.active["book-3"]
		p.mu.Unlock()
		if activeCount != maxPagePrefetchWorkers || !has2 || !has3 {
			t.Fatalf("unexpected active slots: count=%d has2=%v has3=%v", activeCount, has2, has3)
		}

		p.close()
		if len(p.active) != 0 {
			t.Fatalf("expected empty active map after close, got %d", len(p.active))
		}
	})

	t.Run("cross-book foreground ReadPage evicts oldest active session without calling Prefetch", func(t *testing.T) {
		started := make(chan readEvent, 16)
		canceled := make(chan readEvent, 16)
		p := newPagePrefetcher(func(ctx context.Context, book database.Book, page int) (PageData, error) {
			started <- readEvent{book.ID, page}
			<-ctx.Done()
			canceled <- readEvent{book.ID, page}
			return PageData{}, ctx.Err()
		})
		t.Cleanup(p.close)

		if !p.start(database.Book{ID: "book-a"}, 1, 2) {
			t.Fatal("book-a should start")
		}
		<-started
		if !p.start(database.Book{ID: "book-b"}, 1, 2) {
			t.Fatal("book-b should start")
		}
		<-started

		// Foreground ReadPage on a 3rd book (e.g. Android/incognito with updateProgress=false)
		// calls preemptIfOutside without calling Prefetch -> must evict oldest book-a immediately.
		p.preemptIfOutside("book-c", 1)
		select {
		case ev := <-canceled:
			if ev.book != "book-a" {
				t.Fatalf("expected oldest book-a evicted on cross-book ReadPage, got %+v", ev)
			}
		case <-time.After(time.Second):
			t.Fatal("oldest book-a was not evicted on cross-book ReadPage")
		}
		p.mu.Lock()
		activeCount := len(p.active)
		_, hasA := p.active["book-a"]
		_, hasB := p.active["book-b"]
		p.mu.Unlock()
		if activeCount != 1 || hasA || !hasB {
			t.Fatalf("unexpected active slots after cross-book ReadPage eviction: count=%d hasA=%v hasB=%v", activeCount, hasA, hasB)
		}
	})
}
