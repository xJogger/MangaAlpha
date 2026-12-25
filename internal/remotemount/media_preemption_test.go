package remotemount

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

func remotemountRaceEnabled() bool {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return false
	}
	for _, s := range info.Settings {
		if s.Key == "-race" && s.Value == "true" {
			return true
		}
	}
	return false
}

func makePreemptionTestPNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.SetRGBA(0, 0, color.RGBA{R: r, G: g, B: b, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestRemoteMountJumpCancelCancelsUpstreamAndReleasesPageSem(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	validPNG := makePreemptionTestPNG(t, 30, 140, 210)
	var (
		page2Entered   = make(chan struct{}, 1)
		page2CanceledT = make(chan time.Time, 1)
		page2Canceled  atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-MA-Instance-ID", "up-preempt-cancel")
		if strings.HasSuffix(r.URL.Path, "/pages/2") {
			select {
			case page2Entered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			if page2Canceled.CompareAndSwap(false, true) {
				page2CanceledT <- time.Now()
			}
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pages/80") {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "PreemptMA", Kind: database.RemoteAccountKindMangaAlpha,
		BaseURL: srv.URL, AuthMode: database.RemoteAuthModeAPIKey, Secret: "preempt-key",
		RatePerSecond: 50,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_rm_preempt", Name: "PreemptLib", ProviderType: database.ProviderRemoteMA,
		RootCID: "remote_ma:" + acct.ID + ":L1", RemoteAccountID: acct.ID, RemoteTargetID: "L1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	book := database.Book{ID: "bk_preempt", LibraryID: lib.ID, FileID: PrefixRMABook + "BK_P", Name: "01.cbz", Size: 100}

	// Set MaxPageConcurrency=1 so if page 2 fails to release pageSem on cancel, page 80 will deadlock!
	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)),
		WithAllowLoopbackForTest(true),
		WithMaxPageConcurrency(1),
	)
	defer mgr.Close()

	pfCtx, pfCancel := context.WithCancel(netlimit.WithLowPriority(ctx))
	pfErrCh := make(chan error, 1)
	go func() {
		_, rErr := mgr.ReadVirtualPage(pfCtx, lib, book, 2)
		pfErrCh <- rErr
	}()

	select {
	case <-page2Entered:
	case <-time.After(2 * time.Second):
		t.Fatal("page 2 low-priority prefetch never reached upstream server")
	}

	// Simulate pagePrefetcher jump preemption canceling the sole caller of page 2.
	cancelAt := time.Now()
	pfCancel()

	select {
	case canceledAt := <-page2CanceledT:
		elapsed := canceledAt.Sub(cancelAt)
		limit := 20 * time.Millisecond
		if remotemountRaceEnabled() {
			limit = 100 * time.Millisecond
		}
		if elapsed >= limit {
			t.Fatalf("upstream page 2 HTTP cancel took %v, want < %v", elapsed, limit)
		}
	case <-time.After(time.Second):
		t.Fatal("canceling sole waiter did not cancel upstream HTTP request")
	}
	if err := <-pfErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled prefetch returned %v, want context.Canceled", err)
	}

	// With MaxPageConcurrency=1, page 80 can ONLY succeed promptly if page 2 released pageSem.
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	got80, err := mgr.ReadVirtualPage(readCtx, lib, book, 80)
	if err != nil || !bytes.Equal(got80.Data, validPNG) {
		t.Fatalf("foreground page 80 after preemption failed (pageSem leaked?): err=%v len=%d", err, len(got80.Data))
	}
}

func TestRemoteMountForegroundJoinsLowPriorityFlightAndPromotes(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)

	validPNG := makePreemptionTestPNG(t, 210, 60, 40)
	var (
		mu      sync.Mutex
		arrived []string
	)
	recordArrival := func(tag string) {
		mu.Lock()
		arrived = append(arrived, tag)
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-MA-Instance-ID", "up-promote-sf")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pages/1"):
			recordArrival("page-1-drain")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case strings.HasSuffix(r.URL.Path, "/pages/2"):
			recordArrival("page-2-low-blocker")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case strings.HasSuffix(r.URL.Path, "/pages/3"):
			recordArrival("page-3-promoted")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(validPNG)
		case strings.HasSuffix(r.URL.Path, "/pages"):
			recordArrival("list-promoted")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"number":1,"fileName":"01.png","mediaType":"image/png"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// rps=6 (~167ms/token). Drain initial burst so subsequent requests strictly queue on DualChannelLimiter.
	acct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "PromoteMA", Kind: database.RemoteAccountKindMangaAlpha,
		BaseURL: srv.URL, AuthMode: database.RemoteAuthModeAPIKey, Secret: "promote-key",
		RatePerSecond: 6,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_rm_promote", Name: "PromoteLib", ProviderType: database.ProviderRemoteMA,
		RootCID: "remote_ma:" + acct.ID + ":L1", RemoteAccountID: acct.ID, RemoteTargetID: "L1", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	book := database.Book{ID: "bk_promote", LibraryID: lib.ID, FileID: PrefixRMABook + "BK_PR", Name: "01.cbz", Size: 100}

	mgr := New(store, cacheMgr, slog.New(slog.NewTextHandler(io.Discard, nil)), WithAllowLoopbackForTest(true))
	defer mgr.Close()

	// Warm runtime and drain full bucket burst cleanly.
	_, rt, err := mgr.loadAccountRuntime(ctx, acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range rt.limiter.Burst() {
		if err := rt.limiter.WaitHigh(ctx); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	// 1. Enqueue low-priority page 2 FIRST into lowQueue.
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, rErr := mgr.ReadVirtualPage(netlimit.WithLowPriority(ctx), lib, book, 2); rErr != nil {
			t.Errorf("low page 2: %v", rErr)
		}
	}()
	time.Sleep(15 * time.Millisecond)

	// 2. Enqueue low-priority page 3 SECOND (behind page 2 in lowQueue).
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, rErr := mgr.ReadVirtualPage(netlimit.WithLowPriority(ctx), lib, book, 3); rErr != nil {
			t.Errorf("low page 3: %v", rErr)
		}
	}()
	time.Sleep(15 * time.Millisecond)

	// 3. Foreground high-priority caller joins page 3's in-flight singleflight -> MUST promote
	//    page 3 ahead of page 2 in DualChannelLimiter!
	fgData, err := mgr.ReadVirtualPage(ctx, lib, book, 3)
	if err != nil || !bytes.Equal(fgData.Data, validPNG) {
		t.Fatalf("foreground ReadVirtualPage(3): err=%v len=%d", err, len(fgData.Data))
	}
	wg.Wait()

	mu.Lock()
	gotOrder := append([]string(nil), arrived...)
	mu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "page-3-promoted" || gotOrder[1] != "page-2-low-blocker" {
		t.Fatalf("expected foreground join to promote page 3 ahead of earlier low-priority page 2, got order=%v", gotOrder)
	}

	// Also verify ListVirtualPages low-priority flight promotion ahead of an earlier low-priority waiter.
	for rt.limiter.HighWaiters() > 0 {
		time.Sleep(time.Millisecond)
	}
	// Drain any token refilled during previous step.
	drainCtx, drainCancel := context.WithTimeout(ctx, 5*time.Millisecond)
	_ = rt.limiter.WaitHigh(drainCtx)
	drainCancel()

	book2 := database.Book{ID: "bk_promote_list", LibraryID: lib.ID, FileID: PrefixRMABook + "BK_PR_LIST", Name: "02.cbz", Size: 100}
	mu.Lock()
	arrived = nil
	mu.Unlock()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, rErr := mgr.ReadVirtualPage(netlimit.WithLowPriority(ctx), lib, book2, 2); rErr != nil {
			t.Errorf("low blocker page 2: %v", rErr)
		}
	}()
	time.Sleep(15 * time.Millisecond)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, lErr := mgr.ListVirtualPages(netlimit.WithLowPriority(ctx), lib, book2); lErr != nil {
			t.Errorf("low ListVirtualPages: %v", lErr)
		}
	}()
	time.Sleep(15 * time.Millisecond)

	pages, err := mgr.ListVirtualPages(ctx, lib, book2)
	if err != nil || len(pages) != 1 {
		t.Fatalf("foreground ListVirtualPages: len=%d err=%v", len(pages), err)
	}
	wg.Wait()

	mu.Lock()
	gotListOrder := append([]string(nil), arrived...)
	mu.Unlock()
	if len(gotListOrder) != 2 || gotListOrder[0] != "list-promoted" || gotListOrder[1] != "page-2-low-blocker" {
		t.Fatalf("expected foreground join to promote ListVirtualPages ahead of earlier low-priority page 2, got order=%v", gotListOrder)
	}
}
