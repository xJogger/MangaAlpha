package cd2watch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/fswatch"
	"github.com/xJogger/fake-komga-115/internal/ingest"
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
