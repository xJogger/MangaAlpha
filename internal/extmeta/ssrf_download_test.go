package extmeta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/netguard"
)

func TestCheckRemoteUpdateSecondaryHeadPreservesAssetNameAndDigest(t *testing.T) {
	ctx := t.Context()

	var currentETag = `"etag-v2"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/release":
			w.Header().Set("Content-Type", "application/json")
			// Intentionally omit updated_at, created_at, published_at, and size to force secondary HEAD.
			_, _ = w.Write([]byte(`{
				"tag_name": "rolling",
				"assets": [{
					"name": "starlight-catalog.sqlite.zst",
					"size": 0,
					"browser_download_url": "` + "http://" + r.Host + `/dl/starlight-catalog.sqlite.zst",
					"digest": "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
				}]
			}`))
		case "/dl/starlight-catalog.sqlite.zst":
			w.Header().Set("ETag", currentETag)
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newSafeHTTPClient("", 5*time.Second, safeClientOptions{allowLoopbackForTest: true})
	defer client.CloseIdleConnections()

	const wantDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	// 1. ETag changed -> HasUpdate=true, AssetName & Digest from release API preserved.
	info, err := CheckRemoteUpdate(
		ctx, client, "", srv.URL+"/api/release", "starlight-catalog.sqlite.zst",
		`"etag-v1"`, "", 2048, "",
	)
	if err != nil {
		t.Fatalf("CheckRemoteUpdate changed failed: %v", err)
	}
	if !info.HasUpdate || info.ETag != `"etag-v2"` || info.Size != 4096 {
		t.Fatalf("unexpected secondary HEAD result: %+v", info)
	}
	if info.AssetName != "starlight-catalog.sqlite.zst" {
		t.Fatalf("AssetName = %q, want %q", info.AssetName, "starlight-catalog.sqlite.zst")
	}
	if info.Digest != wantDigest {
		t.Fatalf("Digest = %q, want %q", info.Digest, wantDigest)
	}

	// 2. ETag unchanged -> HasUpdate=false, AssetName & Digest still preserved.
	same, err := CheckRemoteUpdate(
		ctx, client, "", srv.URL+"/api/release", "starlight-catalog.sqlite.zst",
		`"etag-v2"`, "", 4096, "",
	)
	if err != nil {
		t.Fatalf("CheckRemoteUpdate up_to_date failed: %v", err)
	}
	if same.HasUpdate || same.Reason != "up_to_date" {
		t.Fatalf("expected up_to_date, got %+v", same)
	}
	if same.AssetName != "starlight-catalog.sqlite.zst" || same.Digest != wantDigest {
		t.Fatalf("metadata lost on up_to_date HEAD: asset=%q digest=%q", same.AssetName, same.Digest)
	}
}

func TestDownloadAndDecompressNilClientUsesStreamingSafeClientAndIdleWatchdog(t *testing.T) {
	// 1. Default factory must create a streaming SafeDownloadClient (Timeout == 0) with SSRF guard.
	defaultClient, err := newDefaultDownloadClient()
	if err != nil {
		t.Fatalf("newDefaultDownloadClient: %v", err)
	}
	defer defaultClient.CloseIdleConnections()
	if defaultClient.Timeout != 0 {
		t.Fatalf("default download client Timeout = %v, want 0", defaultClient.Timeout)
	}
	if resp, err := defaultClient.Get("http://127.0.0.1/forbidden.sqlite"); !errors.Is(err, ErrSSRFBlocked) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("expected ErrSSRFBlocked for loopback on default download client, got %v", err)
	}
	if resp, err := defaultClient.Get("http://0177.0.0.1/forbidden.sqlite"); !errors.Is(err, ErrSSRFBlocked) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("expected ErrSSRFBlocked for non-canonical IPv4 on default download client, got %v", err)
	}

	// Override default factory (allow loopback) and idle timeout for fast deterministic tests.
	origFactory := newDefaultDownloadClient
	origIdle := downloadIdleTimeout
	newDefaultDownloadClient = func() (*http.Client, error) {
		return netguard.NewSafeDownloadClientWithOptions("", netguard.WithAllowLoopbackForTest(true))
	}
	downloadIdleTimeout = 120 * time.Millisecond
	t.Cleanup(func() {
		newDefaultDownloadClient = origFactory
		downloadIdleTimeout = origIdle
	})

	payload := append([]byte(sqliteFileMagic), bytes.Repeat([]byte("starlight-entry-"), 64)...)
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	t.Run("slow_continuous_download_succeeds_with_nil_client", func(t *testing.T) {
		const parts = 6
		partSize := len(payload) / parts
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			w.Header().Set("ETag", `"stream-v1"`)
			w.WriteHeader(http.StatusOK)
			for i := range parts {
				start := i * partSize
				end := start + partSize
				if i == parts-1 {
					end = len(payload)
				}
				if i > 0 {
					select {
					case <-time.After(45 * time.Millisecond):
					case <-r.Context().Done():
						return
					}
				}
				_, _ = w.Write(payload[start:end])
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer srv.Close()

		dest := filepath.Join(t.TempDir(), "catalog.sqlite")
		res, err := DownloadAndDecompressToFile(t.Context(), nil, srv.URL+"/catalog.sqlite", "none", dest, nil)
		if err != nil {
			t.Fatalf("DownloadAndDecompressToFile slow continuous stream failed: %v", err)
		}
		if res.SHA256 != wantHex || res.DownloadSHA256 != wantHex || res.ETag != `"stream-v1"` {
			t.Fatalf("unexpected download result: %+v", res)
		}
		gotBytes, err := os.ReadFile(dest)
		if err != nil {
			t.Fatalf("read dest: %v", err)
		}
		if !bytes.Equal(gotBytes, payload) {
			t.Fatalf("downloaded payload mismatch: got %d bytes, want %d", len(gotBytes), len(payload))
		}
	})

	t.Run("stalled_download_aborts_on_idle_timeout_with_nil_client", func(t *testing.T) {
		handlerDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer close(handlerDone)
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(sqliteFileMagic))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		}))
		defer srv.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "stalled.sqlite")
		_, err := DownloadAndDecompressToFile(t.Context(), nil, srv.URL+"/stalled.sqlite", "none", dest, nil)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded on stalled stream, got %v", err)
		}
		if desc := DescribeError(err); !strings.Contains(desc, "超时") {
			t.Fatalf("expected timeout user description, got %q", desc)
		}
		if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
			t.Fatalf("stalled download must not leave dest file behind: %v", statErr)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatalf("stalled download left temp files behind: %v", entries)
		}
		select {
		case <-handlerDone:
		case <-time.After(2 * time.Second):
			t.Fatal("stalled server handler was not canceled")
		}
	})
}
