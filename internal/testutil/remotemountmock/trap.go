// In-process zero-page-fetch trap guard for remote mount contract tests.
// INVARIANT(§5.1)

package remotemountmock

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	headerMAInstanceID = "X-MA-Instance-ID"
	headerMAMountChain = "X-MA-Mount-Chain"
	maxMountChainHops  = 3

	trapBlockedBodyPrefix = "remote page fetch trap armed"
)

// RemotePageFetchTrapGuard tracks and optionally blocks upstream page, manifest,
// and chapter-page-fetch requests across MockUpstreamMangaAlpha and MockSuwayomiServer.
//
// A newly created guard starts disarmed so callers can use hit counters freely;
// call Arm() before cold sync/browse/OPDS/Kobo phases to hard-block any page or
// manifest fetch with HTTP 418 and record timestamped violations.
type RemotePageFetchTrapGuard struct {
	armed                 atomic.Bool
	pageFetchHits         atomic.Int64
	manifestHits          atomic.Int64
	fetchChapterPagesHits atomic.Int64
	suwayomiPageImageHits atomic.Int64
	coverFetchHits        atomic.Int64

	mu         sync.Mutex
	violations []string
}

// NewRemotePageFetchTrapGuard constructs a new concurrent-safe trap guard.
func NewRemotePageFetchTrapGuard() *RemotePageFetchTrapGuard {
	return &RemotePageFetchTrapGuard{}
}

// Arm enables violation recording and HTTP 418 blocking on all trapped page/manifest paths.
func (g *RemotePageFetchTrapGuard) Arm() {
	if g == nil {
		return
	}
	g.armed.Store(true)
}

// Disarm disables HTTP 418 blocking while continuing to count all upstream hits.
func (g *RemotePageFetchTrapGuard) Disarm() {
	if g == nil {
		return
	}
	g.armed.Store(false)
}

// IsArmed reports whether the guard is currently armed.
func (g *RemotePageFetchTrapGuard) IsArmed() bool {
	if g == nil {
		return false
	}
	return g.armed.Load()
}

// ResetCounts clears all recorded hit counters and violations without changing armed state.
func (g *RemotePageFetchTrapGuard) ResetCounts() {
	if g == nil {
		return
	}
	g.pageFetchHits.Store(0)
	g.manifestHits.Store(0)
	g.fetchChapterPagesHits.Store(0)
	g.suwayomiPageImageHits.Store(0)
	g.coverFetchHits.Store(0)
	g.mu.Lock()
	g.violations = nil
	g.mu.Unlock()
}

// PageFetchHits returns the total hits to remote_ma /api/v1/books/{id}/pages/{page}.
func (g *RemotePageFetchTrapGuard) PageFetchHits() int64 {
	if g == nil {
		return 0
	}
	return g.pageFetchHits.Load()
}

// ManifestHits returns the total hits to remote_ma /api/v1/books/{id}/pages and /manifest.
func (g *RemotePageFetchTrapGuard) ManifestHits() int64 {
	if g == nil {
		return 0
	}
	return g.manifestHits.Load()
}

// FetchChapterPagesHits returns the total hits to Suwayomi GraphQL fetchChapterPages mutation.
func (g *RemotePageFetchTrapGuard) FetchChapterPagesHits() int64 {
	if g == nil {
		return 0
	}
	return g.fetchChapterPagesHits.Load()
}

// SuwayomiPageImageHits returns the total hits to Suwayomi REST chapter page image endpoints.
func (g *RemotePageFetchTrapGuard) SuwayomiPageImageHits() int64 {
	if g == nil {
		return 0
	}
	return g.suwayomiPageImageHits.Load()
}

// CoverFetchHits returns the total hits to remote_ma and Suwayomi cover/thumbnail endpoints.
// Cover fetches never trigger the armed trap, but are counted for assertion visibility.
func (g *RemotePageFetchTrapGuard) CoverFetchHits() int64 {
	if g == nil {
		return 0
	}
	return g.coverFetchHits.Load()
}

// Violations returns a snapshot copy of all violations recorded while armed.
func (g *RemotePageFetchTrapGuard) Violations() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.violations)
}

// AssertZeroPageFetches fails the test if any remote page, manifest, or fetchChapterPages
// call occurred or any armed violation was recorded.
func (g *RemotePageFetchTrapGuard) AssertZeroPageFetches(t testing.TB) {
	t.Helper()
	if g == nil {
		return
	}
	pageHits := g.PageFetchHits()
	manifestHits := g.ManifestHits()
	fetchChHits := g.FetchChapterPagesHits()
	suwPageHits := g.SuwayomiPageImageHits()
	violations := g.Violations()
	if pageHits != 0 || manifestHits != 0 || fetchChHits != 0 || suwPageHits != 0 || len(violations) != 0 {
		var sb strings.Builder
		fmt.Fprintf(&sb,
			"remote page fetch trap violated: pageFetchHits=%d manifestHits=%d fetchChapterPagesHits=%d suwayomiPageImageHits=%d violations=%d",
			pageHits, manifestHits, fetchChHits, suwPageHits, len(violations),
		)
		for i, v := range violations {
			fmt.Fprintf(&sb, "\n  violation[%d]: %s", i, v)
		}
		t.Fatal(sb.String())
	}
}

func (g *RemotePageFetchTrapGuard) recordViolation(category, detail string) {
	entry := fmt.Sprintf("%s [%s] %s", time.Now().UTC().Format(time.RFC3339Nano), category, detail)
	g.mu.Lock()
	g.violations = append(g.violations, entry)
	g.mu.Unlock()
}

func (g *RemotePageFetchTrapGuard) interceptMAPageFetch(w http.ResponseWriter, r *http.Request) bool {
	if g == nil {
		return false
	}
	g.pageFetchHits.Add(1)
	if !g.armed.Load() {
		return false
	}
	detail := r.Method + " " + r.URL.RequestURI()
	g.recordViolation("ma_page_fetch", detail)
	writeTrapBlockedResponse(w, detail)
	return true
}

func (g *RemotePageFetchTrapGuard) interceptMAManifest(w http.ResponseWriter, r *http.Request) bool {
	if g == nil {
		return false
	}
	g.manifestHits.Add(1)
	if !g.armed.Load() {
		return false
	}
	detail := r.Method + " " + r.URL.RequestURI()
	g.recordViolation("ma_manifest", detail)
	writeTrapBlockedResponse(w, detail)
	return true
}

func (g *RemotePageFetchTrapGuard) interceptSuwayomiFetchChapterPages(w http.ResponseWriter, detail string) bool {
	if g == nil {
		return false
	}
	g.fetchChapterPagesHits.Add(1)
	if !g.armed.Load() {
		return false
	}
	g.recordViolation("suwayomi_fetch_chapter_pages", detail)
	writeTrapBlockedResponse(w, detail)
	return true
}

func (g *RemotePageFetchTrapGuard) interceptSuwayomiPageImage(w http.ResponseWriter, r *http.Request) bool {
	if g == nil {
		return false
	}
	g.suwayomiPageImageHits.Add(1)
	if !g.armed.Load() {
		return false
	}
	detail := r.Method + " " + r.URL.RequestURI()
	g.recordViolation("suwayomi_page_image", detail)
	writeTrapBlockedResponse(w, detail)
	return true
}

func (g *RemotePageFetchTrapGuard) recordCoverFetch() {
	if g == nil {
		return
	}
	g.coverFetchHits.Add(1)
}

func writeTrapBlockedResponse(w http.ResponseWriter, detail string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusTeapot)
	_, _ = fmt.Fprintf(w, "%s: %s\n", trapBlockedBodyPrefix, detail)
}

// MakeValidPNG encodes a deterministic, decodable PNG image with a complete IEND trailer.
func MakeValidPNG(width, height int, seed byte) []byte {
	if width <= 0 {
		width = 64
	}
	if height <= 0 {
		height = 96
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	s := int(seed)
	for y := range height {
		for x := range width {
			r := uint8((x*7 + s*13 + 32) % 256)
			g := uint8((y*5 + s*17 + 64) % 256)
			b := uint8(((x+y)*3 + s*29 + 128) % 256)
			if (x/8+y/8)%2 == 0 {
				r = uint8((int(r) + 40) % 256)
			}
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(fmt.Sprintf("remotemountmock: encode png (%dx%d): %v", width, height, err))
	}
	return buf.Bytes()
}

// MakeTruncatedPNG returns a PNG byte slice truncated before its IEND chunk trailer.
func MakeTruncatedPNG(width, height int) []byte {
	full := MakeValidPNG(width, height, 0x5A)
	if len(full) <= 16 {
		return full[:len(full)/2]
	}
	return full[:len(full)-12]
}
