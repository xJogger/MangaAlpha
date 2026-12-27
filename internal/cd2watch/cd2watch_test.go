package cd2watch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func TestProtoDecodeSkipUnknownAndErrors(t *testing.T) {
	t.Parallel()

	// Build a CloudDrivePushMessage containing unknown fields of wire types 0, 1, 2, and 5.
	var payload []byte
	payload = appendVarintField(payload, 1, PushMessageTypeFileSystemChange)
	payload = appendVarintField(payload, 99, 123456) // unknown wire 0
	payload = appendTag(payload, 98, 1)              // unknown wire 1 (fixed64)
	payload = append(payload, 1, 2, 3, 4, 5, 6, 7, 8)
	payload = appendBytesField(payload, 97, []byte("ignored-extra-payload")) // unknown wire 2
	payload = appendTag(payload, 96, 5)                                      // unknown wire 5 (fixed32)
	payload = append(payload, 9, 10, 11, 12)
	payload = appendBytesField(payload, 5, EncodeFileSystemChange(FileSystemChange{
		ChangeType:  ChangeRename,
		IsDirectory: false,
		Path:        "/115/Manga/A/Vol1.cbz",
		NewPath:     "/115/Manga/B/Vol1.cbz",
	}))

	msg, err := DecodePushMessage(payload)
	if err != nil {
		t.Fatalf("DecodePushMessage: %v", err)
	}
	if msg.MessageType != PushMessageTypeFileSystemChange || msg.FileSystemChange == nil {
		t.Fatalf("unexpected msg: %+v", msg)
	}
	if msg.FileSystemChange.ChangeType != ChangeRename ||
		msg.FileSystemChange.Path != "/115/Manga/A/Vol1.cbz" ||
		msg.FileSystemChange.NewPath != "/115/Manga/B/Vol1.cbz" {
		t.Fatalf("unexpected FileSystemChange: %+v", msg.FileSystemChange)
	}

	// Wire type 3 (SGROUP) and 4 (EGROUP) MUST fail with ErrMalformedProto.
	if _, err := DecodePushMessage([]byte{(2 << 3) | 3}); !errors.Is(err, ErrMalformedProto) {
		t.Fatalf("wire type 3 error = %v, want ErrMalformedProto", err)
	}
	if _, err := DecodePushMessage([]byte{(2 << 3) | 4}); !errors.Is(err, ErrMalformedProto) {
		t.Fatalf("wire type 4 error = %v, want ErrMalformedProto", err)
	}

	// Negative / oversized length delimited field MUST fail with ErrMalformedProto.
	var badLen []byte
	badLen = appendTag(badLen, 3, 2)
	badLen = appendVarint(badLen, ^uint64(0))
	if _, err := DecodeFileSystemChange(badLen); !errors.Is(err, ErrMalformedProto) {
		t.Fatalf("oversized len error = %v, want ErrMalformedProto", err)
	}

	// Frame > 4 MiB MUST fail with ErrFrameTooLarge.
	hugeHeader := []byte{0x00, 0x00, 0x40, 0x00, 0x01} // 4 MiB + 1
	if _, _, err := DecodeGRPCWebFrame(hugeHeader); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("huge frame error = %v, want ErrFrameTooLarge", err)
	}

	// Trailers UNAUTHENTICATED (16) and PERMISSION_DENIED (7) produce Chinese Push Messages hint.
	for _, code := range []string{"16", "7"} {
		tFrame := EncodeGRPCWebTrailers(map[string]string{
			"grpc-status":  code,
			"grpc-message": "access%20denied",
		})
		decoded, _, err := DecodeGRPCWebFrame(tFrame)
		if err != nil || !decoded.IsTrailers {
			t.Fatalf("decode trailers: frame=%+v err=%v", decoded, err)
		}
		gErr := ParseGRPCStatusError(decoded.Trailers)
		if !IsAuthOrPermissionError(gErr) || !strings.Contains(gErr.Error(), "Push Messages") {
			t.Fatalf("status %s error = %v, want Push Messages permission hint", code, gErr)
		}
	}
}

func TestMatchCD2PathLongestPrefixAndPOSIX(t *testing.T) {
	t.Parallel()
	mappings := []database.CD2WatchMapping{
		{CD2Prefix: "/115/Manga", LibraryID: "lib-parent"},
		{CD2Prefix: "/115/Manga/Special", LibraryID: "lib-child"},
	}

	libID, rel, ok := MatchCD2Path(`\115\Manga\Special\Series1\Vol01.cbz`, mappings)
	if !ok || libID != "lib-child" || rel != "Series1/Vol01.cbz" {
		t.Fatalf("longest match = (%q, %q, %v), want (lib-child, Series1/Vol01.cbz, true)", libID, rel, ok)
	}
	libID, rel, ok = MatchCD2Path("/115/Manga/SpecialNotChild/Vol01.cbz", mappings)
	if !ok || libID != "lib-parent" || rel != "SpecialNotChild/Vol01.cbz" {
		t.Fatalf("prefix boundary match = (%q, %q, %v), want (lib-parent, SpecialNotChild/Vol01.cbz, true)", libID, rel, ok)
	}
	if _, _, ok := MatchCD2Path("/115/Manga/../Escape/Vol01.cbz", mappings); ok {
		t.Fatal("expected traversal path rejected")
	}
}

type stubCD2Store struct {
	mu    sync.Mutex
	cfg   database.CD2WatchConfig
	token string
	libs  []database.Library
}

func (s *stubCD2Store) GetCD2WatchConfig(_ context.Context) (database.CD2WatchConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg, nil
}

func (s *stubCD2Store) GetCD2WatchToken(_ context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, nil
}

func (s *stubCD2Store) LibrariesBasic(_ context.Context, _ bool) ([]database.Library, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]database.Library(nil), s.libs...), nil
}

type stubCD2Notifier struct {
	mu   sync.Mutex
	reqs []ingest.NotifyRequest
	ch   chan ingest.NotifyRequest
}

func (n *stubCD2Notifier) Notify(_ context.Context, req ingest.NotifyRequest) (ingest.NotifyReceipt, error) {
	n.mu.Lock()
	n.reqs = append(n.reqs, req)
	n.mu.Unlock()
	select {
	case n.ch <- req:
	default:
	}
	return ingest.NotifyReceipt{IngestID: "ing_cd2", Status: ingest.StatusQueued}, nil
}

func TestClientAndSubscriberPushStreamRenameIdleProbeAndReconnect(t *testing.T) {
	t.Parallel()
	const expectedToken = "test-cd2-bearer-token"

	var streamConnects atomic.Int32
	var sysInfoCalls atomic.Int32
	failNextProbe := atomic.Bool{}
	failNextProbe.Store(true) // First idle probe fails -> triggers stream kill & reconnect!

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			w.Header().Set("Grpc-Status", "16")
			w.Header().Set("Grpc-Message", "unauthenticated")
			w.WriteHeader(http.StatusOK)
			return
		}
		switch r.URL.Path {
		case endpointGetSystemInfo:
			sysInfoCalls.Add(1)
			if failNextProbe.Swap(false) {
				// Simulate dead backend during first idle probe.
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", grpcWebContentType)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(EncodeGRPCWebFrame(EncodeSystemInfo(CloudDriveSystemInfo{
				IsLogin:       true,
				UserName:      "tester",
				SystemReady:   true,
				SystemMessage: "ready",
			})))
			_, _ = w.Write(EncodeGRPCWebTrailers(map[string]string{"grpc-status": "0"}))

		case endpointGetMountPoints:
			w.Header().Set("Content-Type", grpcWebContentType)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(EncodeGRPCWebFrame(EncodeMountPointsResult([]MountPoint{
				{MountPoint: "/mnt/115", SourceDir: "/115/Manga", IsMounted: true, Name: "115"},
			})))
			_, _ = w.Write(EncodeGRPCWebTrailers(map[string]string{"grpc-status": "0"}))

		case endpointPushMessage:
			connNum := streamConnects.Add(1)
			flusher, ok := w.(http.Flusher)
			w.Header().Set("Content-Type", grpcWebContentType)
			w.WriteHeader(http.StatusOK)
			if ok {
				flusher.Flush()
			}
			if connNum == 1 {
				// Stay completely silent on first connection until the idle probe detects failure and cancels us.
				<-r.Context().Done()
				return
			}
			// Second connection pushes a RENAME event and a union-mapped event (must be rejected).
			_, _ = w.Write(EncodeGRPCWebFrame(EncodePushMessage(CloudDrivePushMessage{
				MessageType: PushMessageTypeFileSystemChange,
				FileSystemChange: &FileSystemChange{
					ChangeType:  ChangeRename,
					IsDirectory: false,
					Path:        "/115/Manga/SeriesOld/Vol01.cbz",
					NewPath:     "/115/Manga/SeriesNew/Vol01.cbz",
				},
			})))
			_, _ = w.Write(EncodeGRPCWebFrame(EncodePushMessage(CloudDrivePushMessage{
				MessageType: PushMessageTypeFileSystemChange,
				FileSystemChange: &FileSystemChange{
					ChangeType:  ChangeCreate,
					IsDirectory: false,
					Path:        "/union/Ignored/Vol01.cbz",
				},
			})))
			if ok {
				flusher.Flush()
			}
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Verify unary client GetSystemInfo & GetMountPoints (with second call succeeding).
	failNextProbe.Store(false)
	client, err := NewClient(srv.URL, expectedToken, false)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.CloseIdleConnections()
	info, err := client.GetSystemInfo(context.Background())
	if err != nil || !info.IsLogin || info.UserName != "tester" || !info.SystemReady {
		t.Fatalf("GetSystemInfo = %+v err=%v", info, err)
	}
	mounts, err := client.GetMountPoints(context.Background())
	if err != nil || len(mounts) != 1 || mounts[0].SourceDir != "/115/Manga" {
		t.Fatalf("GetMountPoints = %+v err=%v", mounts, err)
	}

	// 2. Verify Subscriber idle sideband probe kills zombie stream #1, reconnects to stream #2,
	//    splits RENAME into both old & new parent dirs, rejects union library, and notifies ingest!
	failNextProbe.Store(true)
	store := &stubCD2Store{
		cfg: database.CD2WatchConfig{
			Enabled: true,
			BaseURL: srv.URL,
			Mappings: []database.CD2WatchMapping{
				{CD2Prefix: "/115/Manga", LibraryID: "lib-115"},
				{CD2Prefix: "/union", LibraryID: "lib-union"},
			},
		},
		token: expectedToken,
		libs: []database.Library{
			{ID: "lib-115", Name: "115 Manga", ProviderType: database.Provider115, Enabled: true},
			{ID: "lib-union", Name: "Union", ProviderType: database.ProviderUnion, Enabled: true},
		},
	}
	notifier := &stubCD2Notifier{ch: make(chan ingest.NotifyRequest, 8)}

	sub := NewSubscriber(store, notifier, nil, SubscriberOptions{
		IdleProbeInterval: 60 * time.Millisecond,
		IdleProbeTimeout:  500 * time.Millisecond,
		ReconnectBackoffs: []time.Duration{20 * time.Millisecond},
		Coalescer: fswatch.CoalescerOptions{
			QuietWindow:           20 * time.Millisecond,
			MaxWindow:             60 * time.Millisecond,
			OneOneFiveQuietWindow: 40 * time.Millisecond,
			OneOneFiveMaxWindow:   80 * time.Millisecond,
		},
	})
	sub.Start()
	defer sub.Close()

	select {
	case req := <-notifier.ch:
		if req.Source != "clouddrive2" || req.LibraryID != "lib-115" {
			t.Fatalf("unexpected notify req: %+v", req)
		}
		if len(req.Paths) != 2 || req.Paths[0] != "SeriesNew" || req.Paths[1] != "SeriesOld" {
			t.Fatalf("expected RENAME split into [SeriesNew SeriesOld], got %v", req.Paths)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for CD2 subscriber event after idle-probe reconnect (connects=%d, probes=%d, status=%+v)",
			streamConnects.Load(), sysInfoCalls.Load(), sub.Status())
	}

	if streamConnects.Load() < 2 {
		t.Fatalf("expected >= 2 stream connections after idle probe failure, got %d", streamConnects.Load())
	}
	st := sub.Status()
	if !st.Connected || st.ReconnectCount < 1 || st.EventsReceived < 1 {
		t.Fatalf("unexpected final status: %+v", st)
	}
}

func TestSubscriberConcurrentReloadAndCloseNoOrphanStreamLeak(t *testing.T) {
	t.Parallel()
	const token = "cd2-reload-race-token"

	var activeStreams atomic.Int32
	var totalStreams atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != endpointPushMessage {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		activeStreams.Add(1)
		totalStreams.Add(1)
		defer activeStreams.Add(-1)

		w.Header().Set("Content-Type", grpcWebContentType)
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	store := &stubCD2Store{
		cfg: database.CD2WatchConfig{
			Enabled: true,
			BaseURL: srv.URL,
			Mappings: []database.CD2WatchMapping{
				{CD2Prefix: "/115/Manga", LibraryID: "lib-115"},
			},
		},
		token: token,
		libs: []database.Library{
			{ID: "lib-115", Name: "115 Manga", ProviderType: database.Provider115, Enabled: true},
		},
	}

	sub := NewSubscriber(store, &stubCD2Notifier{ch: make(chan ingest.NotifyRequest, 4)}, nil, SubscriberOptions{
		IdleProbeInterval: 10 * time.Second,
		IdleProbeTimeout:  500 * time.Millisecond,
		ReconnectBackoffs: []time.Duration{20 * time.Millisecond},
	})
	sub.Start()

	// Phase 1: Concurrent Reload() burst under -race must serialize and leave at most 1 live generation.
	var reloadWG sync.WaitGroup
	for i := 0; i < 8; i++ {
		reloadWG.Add(1)
		go func() {
			defer reloadWG.Done()
			for j := 0; j < 6; j++ {
				sub.Reload()
				_ = sub.Status()
			}
		}()
	}
	reloadWG.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if activeStreams.Load() <= 1 && totalStreams.Load() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cur := activeStreams.Load(); cur > 1 {
		t.Fatalf("orphan stream leak after concurrent Reload(): activeStreams=%d (want <= 1)", cur)
	}

	// Phase 2: Concurrent Reload() racing directly with Close() must exit every stream cleanly.
	var closeWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			for j := 0; j < 4; j++ {
				sub.Reload()
			}
		}()
	}
	closeWG.Add(2)
	go func() {
		defer closeWG.Done()
		time.Sleep(2 * time.Millisecond)
		sub.Close()
	}()
	go func() {
		defer closeWG.Done()
		time.Sleep(3 * time.Millisecond)
		sub.Close()
	}()
	closeWG.Wait()
	sub.Close()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if activeStreams.Load() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if remaining := activeStreams.Load(); remaining != 0 {
		t.Fatalf("orphan stream leak after Close(): activeStreams=%d (totalStreams=%d)", remaining, totalStreams.Load())
	}
	if totalStreams.Load() == 0 {
		t.Fatal("expected at least one stream connection during concurrent Reload stress test")
	}
}

func TestClientRejects3xxRedirectWithoutLeakingAuthorizationOrQuery(t *testing.T) {
	t.Parallel()
	const secretToken = "cd2-no-redirect-secret"
	var trapHits atomic.Int32
	trapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trapHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer trapSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", trapSrv.URL+"/hijacked?secret_query=never_leak_me")
		w.WriteHeader(http.StatusFound)
	}))
	defer redirSrv.Close()

	cli, err := NewClient(redirSrv.URL, secretToken, false)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer cli.CloseIdleConnections()

	if _, err := cli.GetSystemInfo(context.Background()); err == nil {
		t.Fatal("expected GetSystemInfo to reject 302 redirect")
	} else {
		if !strings.Contains(err.Error(), "302") || !strings.Contains(err.Error(), "https://") {
			t.Fatalf("unexpected unary redirect error: %v", err)
		}
		if strings.Contains(err.Error(), "never_leak_me") {
			t.Fatalf("unary redirect error leaked Location query string: %v", err)
		}
	}

	if err := cli.SubscribePushMessages(context.Background(), nil, nil); err == nil {
		t.Fatal("expected SubscribePushMessages to reject 302 redirect")
	} else {
		if !strings.Contains(err.Error(), "302") || !strings.Contains(err.Error(), "https://") {
			t.Fatalf("unexpected stream redirect error: %v", err)
		}
		if strings.Contains(err.Error(), "never_leak_me") {
			t.Fatalf("stream redirect error leaked Location query string: %v", err)
		}
	}

	if hits := trapHits.Load(); hits != 0 {
		t.Fatalf("redirect target was unexpectedly hit %d times (Authorization leak risk!)", hits)
	}
}

func TestClientValidatesContentTypeRejectsEmpty200AndPreservesAuthCode16(t *testing.T) {
	t.Parallel()
	var mode atomic.Int32 // 1=grpc-status-16-no-ct, 2=text/html, 3=missing-ct, 4=empty-200-grpc-ct, 5=empty-with-status0-trailer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 1:
			w.Header().Set("Grpc-Status", "16")
			w.Header().Set("Grpc-Message", "unauthenticated")
			w.WriteHeader(http.StatusOK)
		case 2:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>nginx error</html>"))
		case 3:
			w.WriteHeader(http.StatusOK)
		case 4:
			w.Header().Set("Content-Type", grpcWebContentType)
			w.WriteHeader(http.StatusOK)
		case 5:
			w.Header().Set("Content-Type", grpcWebContentType)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(EncodeGRPCWebTrailers(map[string]string{"grpc-status": "0"}))
		}
	}))
	defer srv.Close()

	cli, err := NewClient(srv.URL, "tok", false)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.CloseIdleConnections()

	// 1. Grpc-Status: 16 without Content-Type preserves auth error + Push Messages Chinese hint.
	mode.Store(1)
	if _, err := cli.GetSystemInfo(context.Background()); !IsAuthOrPermissionError(err) || !strings.Contains(err.Error(), "Push Messages") {
		t.Fatalf("unary Grpc-Status 16 err = %v, want auth error with hint", err)
	}
	if err := cli.SubscribePushMessages(context.Background(), nil, nil); !IsAuthOrPermissionError(err) || !strings.Contains(err.Error(), "Push Messages") {
		t.Fatalf("stream Grpc-Status 16 err = %v, want auth error with hint", err)
	}

	// 2. text/html Content-Type rejected for both unary & stream.
	mode.Store(2)
	if _, err := cli.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "Content-Type") {
		t.Fatalf("unary text/html err = %v, want Content-Type error", err)
	}
	if err := cli.SubscribePushMessages(context.Background(), nil, nil); err == nil || !strings.Contains(err.Error(), "Content-Type") {
		t.Fatalf("stream text/html err = %v, want Content-Type error", err)
	}

	// 3. Missing Content-Type rejected.
	mode.Store(3)
	if _, err := cli.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "Content-Type") {
		t.Fatalf("unary missing Content-Type err = %v, want Content-Type error", err)
	}

	// 4. Empty HTTP 200 with valid grpc-web Content-Type but zero frames and no grpc-status:0 rejected!
	mode.Store(4)
	if _, err := cli.GetSystemInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "空 HTTP 200") {
		t.Fatalf("unary empty 200 err = %v, want empty 200 error", err)
	}
	if err := cli.SubscribePushMessages(context.Background(), nil, nil); err == nil || !strings.Contains(err.Error(), "空 HTTP 200") {
		t.Fatalf("stream empty 200 err = %v, want empty 200 error", err)
	}

	// 5. Valid grpc-status: 0 trailer frame (no data frame) accepted cleanly.
	mode.Store(5)
	if _, err := cli.GetMountPoints(context.Background()); err != nil {
		t.Fatalf("unary grpc-status:0 empty mount points err = %v, want nil", err)
	}
	if err := cli.SubscribePushMessages(context.Background(), nil, nil); err != nil {
		t.Fatalf("stream grpc-status:0 clean close err = %v, want nil", err)
	}
}

func TestSubscriberBackoffEscalatesOnEmptyDropAndResetsAfterValidFrame(t *testing.T) {
	t.Parallel()
	var timesMu sync.Mutex
	var connectTimes []time.Time
	var connCount atomic.Int32
	doneCh := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != endpointPushMessage {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		n := connCount.Add(1)
		timesMu.Lock()
		connectTimes = append(connectTimes, time.Now())
		timesMu.Unlock()

		w.Header().Set("Content-Type", grpcWebContentType)
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if n <= 3 {
			// Immediate empty 200 close: onConnected fires, but stream is NOT healthy -> backoff MUST escalate!
			return
		}
		if n == 4 {
			// Push a valid PushMessage frame -> marks stream healthy -> next backoff resets to backoffs[0]!
			_, _ = w.Write(EncodeGRPCWebFrame(EncodePushMessage(CloudDrivePushMessage{
				MessageType: PushMessageTypeFileSystemChange,
				FileSystemChange: &FileSystemChange{
					ChangeType:  ChangeCreate,
					IsDirectory: false,
					Path:        "/115/Manga/S1/Vol01.cbz",
				},
			})))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}
		if n == 5 {
			select {
			case <-doneCh:
			default:
				close(doneCh)
			}
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	store := &stubCD2Store{
		cfg: database.CD2WatchConfig{
			Enabled: true,
			BaseURL: srv.URL,
			Mappings: []database.CD2WatchMapping{
				{CD2Prefix: "/115/Manga", LibraryID: "lib-115"},
			},
		},
		token: "tok",
		libs: []database.Library{
			{ID: "lib-115", Name: "115", ProviderType: database.Provider115, Enabled: true},
		},
	}
	sub := NewSubscriber(store, &stubCD2Notifier{ch: make(chan ingest.NotifyRequest, 8)}, nil, SubscriberOptions{
		IdleProbeInterval: 5 * time.Second,
		IdleProbeTimeout:  500 * time.Millisecond,
		ReconnectBackoffs: []time.Duration{25 * time.Millisecond, 120 * time.Millisecond, 260 * time.Millisecond},
	})
	sub.Start()
	defer sub.Close()

	select {
	case <-doneCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for 5 stream attempts; got %d", connCount.Load())
	}

	timesMu.Lock()
	ts := append([]time.Time(nil), connectTimes...)
	timesMu.Unlock()
	if len(ts) < 5 {
		t.Fatalf("expected >= 5 connect timestamps, got %d", len(ts))
	}
	gap12 := ts[1].Sub(ts[0]) // attempt 0 -> 25ms
	gap23 := ts[2].Sub(ts[1]) // attempt 1 -> 120ms (must NOT have reset to 25ms!)
	gap34 := ts[3].Sub(ts[2]) // attempt 2 -> 260ms (must NOT have reset!)
	gap45 := ts[4].Sub(ts[3]) // after valid frame on conn 4 -> reset to 25ms!

	if gap23 < 90*time.Millisecond {
		t.Fatalf("backoff reset prematurely on immediate drop: gap12=%v gap23=%v (want >= 90ms)", gap12, gap23)
	}
	if gap34 < 200*time.Millisecond {
		t.Fatalf("backoff failed to escalate on 3rd immediate drop: gap34=%v (want >= 200ms)", gap34)
	}
	if gap45 > 120*time.Millisecond {
		t.Fatalf("backoff failed to reset after receiving valid PushMessage frame: gap45=%v (want ~25ms)", gap45)
	}
}

type stubCD2Resolver struct {
	ips []string
}

func (r *stubCD2Resolver) LookupIPAddr(_ context.Context, _ string) ([]net.IPAddr, error) {
	out := make([]net.IPAddr, 0, len(r.ips))
	for _, raw := range r.ips {
		addr := netip.MustParseAddr(raw)
		out = append(out, net.IPAddr{IP: addr.AsSlice(), Zone: addr.Zone()})
	}
	return out, nil
}

func TestClientStreamResponseHeaderTimeoutPreventsHangingConnecting(t *testing.T) {
	t.Parallel()

	// 1. Default NewClient configures a bounded ResponseHeaderTimeout on the shared transport.
	defaultCli, err := NewClient("http://127.0.0.1:19798", "tok", false)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer defaultCli.CloseIdleConnections()
	if defaultCli.transport.ResponseHeaderTimeout != defaultStreamResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", defaultCli.transport.ResponseHeaderTimeout, defaultStreamResponseHeaderTimeout)
	}

	// 2. Black-box: server stalls before writing HTTP response headers -> streamClient fails fast instead of hanging.
	releaseSrv := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-releaseSrv:
		}
	}))
	defer func() {
		close(releaseSrv)
		srv.Close()
	}()

	cli, err := newClientWithOptions(srv.URL, "tok", false, 120*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("newClientWithOptions: %v", err)
	}
	defer cli.CloseIdleConnections()

	started := time.Now()
	err = cli.SubscribePushMessages(t.Context(), func() {
		t.Error("onConnected must not fire when response headers never arrive")
	}, nil)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("expected ResponseHeaderTimeout error, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "timeout") {
		t.Fatalf("expected timeout error awaiting response headers, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("SubscribePushMessages hung for %v, expected bounded ResponseHeaderTimeout", elapsed)
	}
}

func TestClientNetguardBlocksMetadataNonCanonicalAndDNSRebinding(t *testing.T) {
	t.Parallel()

	// 1. Metadata, link-local, non-canonical IPv4, and IPv4-mapped IPv6 are unconditionally blocked.
	blockedURLs := []string{
		"http://169.254.169.254",
		"http://169.254.169.254:80",
		"http://[fe80::1]:19798",
		"http://100.100.100.200:80",
		"http://[fd00:ec2::254]:80",
		"http://metadata.google.internal",
		"http://127.1:19798",
		"http://0177.0.0.1:19798",
		"http://2130706433:19798",
		"http://[::ffff:127.0.0.1]:19798",
		"http://[::ffff:169.254.169.254]:80",
	}
	for _, raw := range blockedURLs {
		if _, err := ValidateBaseURL(raw); !errors.Is(err, netguard.ErrSSRFBlocked) {
			t.Errorf("ValidateBaseURL(%q) = %v, want netguard.ErrSSRFBlocked", raw, err)
		}
		if _, err := NewClient(raw, "tok", false); !errors.Is(err, netguard.ErrSSRFBlocked) {
			t.Errorf("NewClient(%q) = %v, want netguard.ErrSSRFBlocked", raw, err)
		}
	}

	// 2. Legitimate LAN and canonical loopback CD2 endpoints remain allowed.
	allowedURLs := []string{
		"http://127.0.0.1:19798",
		"http://localhost:19798",
		"http://[::1]:19798",
		"http://192.168.1.50:19798",
		"http://10.0.0.5:19798",
		"http://172.16.0.5:19798",
		"http://100.64.0.5:19798",
		"http://cd2.local:19798",
	}
	for _, raw := range allowedURLs {
		if _, err := ValidateBaseURL(raw); err != nil {
			t.Errorf("ValidateBaseURL(%q) unexpectedly failed: %v", raw, err)
		}
	}

	// 3. DNS rebinding to cloud metadata / link-local is blocked at dial time.
	for _, badIP := range []string{"169.254.169.254", "fe80::1", "100.100.100.200", "fd00:ec2::254"} {
		cli, err := newClientWithOptions("http://cd2.local:19798", "tok", false, 2*time.Second, &stubCD2Resolver{ips: []string{badIP}})
		if err != nil {
			t.Fatalf("newClientWithOptions(%s): %v", badIP, err)
		}
		if _, err := cli.GetSystemInfo(t.Context()); !errors.Is(err, netguard.ErrSSRFBlocked) {
			t.Errorf("DNS rebinding to %s: GetSystemInfo err = %v, want netguard.ErrSSRFBlocked", badIP, err)
		}
		cli.CloseIdleConnections()
	}
}
