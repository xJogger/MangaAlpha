package bangumi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestBangumiArchiveMirrorFirstAndFallback(t *testing.T) {
	prevLoopback := allowLoopbackForTest.Swap(true)
	t.Cleanup(func() { allowLoopbackForTest.Store(prevLoopback) })

	prevTimeout := bangumiMirrorMetaTimeout
	bangumiMirrorMetaTimeout = 150 * time.Millisecond
	t.Cleanup(func() { bangumiMirrorMetaTimeout = prevTimeout })

	zipPath := filepath.Join(t.TempDir(), "dump.zip")
	writeSyntheticBangumiZip(t, zipPath)
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(sum[:])
	badZip := append([]byte("corrupt"), zipBytes[7:]...)

	tests := []struct {
		name             string
		mirrorMode       string // "ok", "500", "404", "timeout", "bad_sha"
		wantMirrorHits   int32
		wantUpstreamHits int32
	}{
		{"mirror happy path skips GitHub", "ok", 1, 0},
		{"mirror 500 falls back to GitHub", "500", 1, 1},
		{"mirror 404 falls back to GitHub", "404", 1, 1},
		{"mirror timeout falls back to GitHub", "timeout", 1, 1},
		{"mirror sha256 mismatch falls back to GitHub", "bad_sha", 1, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mirrorHits atomic.Int32
			var upstreamHits atomic.Int32

			var mirrorSrv, upstreamSrv *httptest.Server
			mirrorSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/latest.json":
					mirrorHits.Add(1)
					switch tc.mirrorMode {
					case "500":
						w.WriteHeader(http.StatusInternalServerError)
						return
					case "404":
						w.WriteHeader(http.StatusNotFound)
						return
					case "timeout":
						<-r.Context().Done()
						return
					}
					_ = json.NewEncoder(w).Encode(latestDumpMeta{
						Name:               "bgm-zh-2027-01-01.zip",
						BrowserDownloadURL: mirrorSrv.URL + "/dump.zip",
						CreatedAt:          "2027-01-01T00:00:00Z",
						Digest:             "sha256:" + zipSHA,
						Size:               int64(len(zipBytes)),
					})
				case "/dump.zip":
					body := zipBytes
					if tc.mirrorMode == "bad_sha" {
						body = badZip
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(body)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer mirrorSrv.Close()

			upstreamSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/latest.json":
					upstreamHits.Add(1)
					_ = json.NewEncoder(w).Encode(latestDumpMeta{
						Name:               "bgm-zh-2027-01-01.zip",
						BrowserDownloadURL: upstreamSrv.URL + "/dump.zip",
						CreatedAt:          "2027-01-01T00:00:00Z",
						Digest:             "sha256:" + zipSHA,
						Size:               int64(len(zipBytes)),
					})
				case "/dump.zip":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(zipBytes)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer upstreamSrv.Close()

			prevPrimary := chineseArchiveMetaURL
			prevMirror := chineseArchiveMirrorMetaURL
			chineseArchiveMetaURL = upstreamSrv.URL + "/latest.json"
			chineseArchiveMirrorMetaURL = mirrorSrv.URL + "/latest.json"
			t.Cleanup(func() {
				chineseArchiveMetaURL = prevPrimary
				chineseArchiveMirrorMetaURL = prevMirror
			})

			idx, err := NewArchiveIndex(t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer idx.Close()

			ctx, _, err := idx.beginOnlineUpdate(t.Context())
			if err != nil {
				t.Fatalf("beginOnlineUpdate: %v", err)
			}
			if err := idx.runOnlineUpdate(ctx, true, chineseArchiveMetaURL, mirrorSrv.Client()); err != nil {
				t.Fatalf("runOnlineUpdate: %v", err)
			}
			if !idx.Ready() {
				t.Fatal("archive index not ready after update")
			}
			if got := mirrorHits.Load(); got != tc.wantMirrorHits {
				t.Fatalf("mirrorHits = %d, want %d", got, tc.wantMirrorHits)
			}
			if got := upstreamHits.Load(); got != tc.wantUpstreamHits {
				t.Fatalf("upstreamHits = %d, want %d", got, tc.wantUpstreamHits)
			}
		})
	}
}

func TestBangumiArchiveCustomSourceSkipsMirror(t *testing.T) {
	prevLoopback := allowLoopbackForTest.Swap(true)
	t.Cleanup(func() { allowLoopbackForTest.Store(prevLoopback) })

	zipPath := filepath.Join(t.TempDir(), "dump.zip")
	writeSyntheticBangumiZip(t, zipPath)
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(zipBytes)
	zipSHA := hex.EncodeToString(sum[:])

	var mirrorHits atomic.Int32
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mirrorSrv.Close()

	var customSrv *httptest.Server
	customSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/custom.json":
			_ = json.NewEncoder(w).Encode(latestDumpMeta{
				Name:               "custom.zip",
				BrowserDownloadURL: customSrv.URL + "/dump.zip",
				CreatedAt:          "2027-01-01T00:00:00Z",
				Digest:             "sha256:" + zipSHA,
				Size:               int64(len(zipBytes)),
			})
		case "/dump.zip":
			_, _ = w.Write(zipBytes)
		}
	}))
	defer customSrv.Close()

	prevMirror := chineseArchiveMirrorMetaURL
	chineseArchiveMirrorMetaURL = mirrorSrv.URL + "/latest.json"
	t.Cleanup(func() { chineseArchiveMirrorMetaURL = prevMirror })

	idx, err := NewArchiveIndex(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	ctx, _, err := idx.beginOnlineUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.runOnlineUpdate(ctx, true, customSrv.URL+"/custom.json", customSrv.Client()); err != nil {
		t.Fatalf("custom runOnlineUpdate: %v", err)
	}
	if mirrorHits.Load() != 0 {
		t.Fatalf("custom archive source must never hit mirror, got %d hits", mirrorHits.Load())
	}
}
