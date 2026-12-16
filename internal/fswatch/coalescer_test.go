package fswatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestNormalizeEventTargetUnifiedFilters(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		ev            Event
		wantOK        bool
		wantDir       string
		wantRecursive bool
	}{
		{"ignored @eaDir", Event{LibraryID: "lib1", RelPath: "Series/@eaDir/Vol1.cbz", Op: OpCreate}, false, "", false},
		{"ignored @recycle", Event{LibraryID: "lib1", RelPath: "@recycle/Series/Vol1.cbz", Op: OpCreate}, false, "", false},
		{"ignored #recycle", Event{LibraryID: "lib1", RelPath: "#recycle/Vol1.cbz", Op: OpDelete}, false, "", false},
		{"ignored hidden dotdir", Event{LibraryID: "lib1", RelPath: ".sync/Vol1.cbz", Op: OpCreate}, false, "", false},
		{"ignored .part temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.part", Op: OpCreate}, false, "", false},
		{"ignored .!qb temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.!qb", Op: OpModify}, false, "", false},
		{"ignored .crdownload temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.crdownload", Op: OpCreate}, false, "", false},
		{"ignored .downloading temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.downloading", Op: OpCreate}, false, "", false},
		{"ignored .aria2 temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.aria2", Op: OpCreate}, false, "", false},
		{"ignored .filepart temp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.filepart", Op: OpCreate}, false, "", false},
		{"ignored .syncthing.tmp", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.syncthing.tmp", Op: OpCreate}, false, "", false},
		{"ignored .baiduyun.p.downloading", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz.baiduyun.p.downloading", Op: OpCreate}, false, "", false},
		{"ignored non-comic create", Event{LibraryID: "lib1", RelPath: "Series/cover.jpg", Op: OpCreate}, false, "", false},
		{"ignored non-comic modify", Event{LibraryID: "lib1", RelPath: "Series/readme.txt", Op: OpModify}, false, "", false},
		{"ignored secondary rar part2", Event{LibraryID: "lib1", RelPath: "Series/Vol1.part2.rar", Op: OpCreate}, false, "", false},
		{"accepted rar part1", Event{LibraryID: "lib1", RelPath: "Series/Vol1.part1.rar", Op: OpCreate}, true, "Series", false},
		{"accepted cbz create", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz", Op: OpCreate}, true, "Series", false},
		{"accepted epub modify", Event{LibraryID: "lib1", RelPath: "Books/Novel.kepub.epub", Op: OpModify}, true, "Books", false},
		{"accepted pdf at root", Event{LibraryID: "lib1", RelPath: "Standalone.pdf", Op: OpCreate}, true, ".", false},
		{"delete non-comic file folds to parent", Event{LibraryID: "lib1", RelPath: "Series/old_file", Op: OpDelete}, true, "Series", false},
		{"rename file folds to parent", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz", Op: OpRename}, true, "Series", false},
		{"windows maybe-dir delete non-comic targets path recursively", Event{LibraryID: "lib1", RelPath: "Series/Sub", Op: OpDelete, MaybeDir: true}, true, "Series/Sub", true},
		{"windows maybe-dir delete comic folds to parent", Event{LibraryID: "lib1", RelPath: "Series/Vol1.cbz", Op: OpDelete, MaybeDir: true}, true, "Series", false},
		{"dir create targets dir recursively", Event{LibraryID: "lib1", RelPath: "NewSeries", Op: OpCreate, IsDir: true}, true, "NewSeries", true},
		{"traversal rejected", Event{LibraryID: "lib1", RelPath: "../escape/Vol1.cbz", Op: OpCreate}, false, "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, rec, ok := NormalizeEventTarget(tc.ev)
			if ok != tc.wantOK || dir != tc.wantDir || rec != tc.wantRecursive {
				t.Fatalf("NormalizeEventTarget = (%q, %v, %v), want (%q, %v, %v)",
					dir, rec, ok, tc.wantDir, tc.wantRecursive, tc.wantOK)
			}
		})
	}
}

func TestEventCoalescerAdaptiveWindowsAndChunking(t *testing.T) {
	t.Parallel()
	type batch struct {
		libID     string
		dirs      []string
		recursive bool
		at        time.Time
	}
	var mu sync.Mutex
	var batches []batch
	gotCh := make(chan struct{}, 16)

	c := NewEventCoalescer(func(_ context.Context, libraryID string, relDirs []string, recursive bool) {
		mu.Lock()
		batches = append(batches, batch{libID: libraryID, dirs: slices.Clone(relDirs), recursive: recursive, at: time.Now()})
		mu.Unlock()
		select {
		case gotCh <- struct{}{}:
		default:
		}
	}, CoalescerOptions{
		QuietWindow:           40 * time.Millisecond,
		MaxWindow:             150 * time.Millisecond,
		OneOneFiveQuietWindow: 180 * time.Millisecond,
		OneOneFiveMaxWindow:   350 * time.Millisecond,
		MaxBatchPaths:         100,
	})
	defer c.Close()

	// Enqueue 105 local directories -> must chunk into 100 + 5.
	start := time.Now()
	for i := 0; i < 105; i++ {
		if !c.Add(Event{
			LibraryID:    "lib-local",
			ProviderType: database.ProviderLocal,
			RelPath:      fmt.Sprintf("Series_%03d/Vol1.cbz", i),
			Op:           OpCreate,
		}) {
			t.Fatalf("expected event %d accepted", i)
		}
	}
	// Also enqueue 115 event at the same time; it must wait for the wider 115 quiet window.
	c.Add(Event{
		LibraryID:    "lib-115",
		ProviderType: database.Provider115,
		RelPath:      "CloudSeries/Vol1.cbz",
		Op:           OpCreate,
	})

	deadline := time.After(2 * time.Second)
	for {
		mu.Lock()
		n := len(batches)
		mu.Unlock()
		if n >= 3 {
			break
		}
		select {
		case <-gotCh:
		case <-deadline:
			t.Fatalf("timed out waiting for coalesced batches; got %d", n)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	localTotal := 0
	var localAt, cloudAt time.Time
	for _, b := range batches {
		if len(b.dirs) > 100 {
			t.Fatalf("batch exceeded 100 paths: %d", len(b.dirs))
		}
		if b.libID == "lib-local" {
			localTotal += len(b.dirs)
			if localAt.IsZero() {
				localAt = b.at
			}
		} else if b.libID == "lib-115" {
			cloudAt = b.at
		}
	}
	if localTotal != 105 {
		t.Fatalf("localTotal = %d, want 105", localTotal)
	}
	if cloudAt.Sub(start) < 150*time.Millisecond {
		t.Fatalf("115 batch flushed too early (%v), expected >= 150ms wide window", cloudAt.Sub(start))
	}
	if !cloudAt.After(localAt) {
		t.Fatalf("expected 115 batch (%v) after local batch (%v)", cloudAt, localAt)
	}
}

func TestEventCoalescerStabilityDeferralNoError(t *testing.T) {
	t.Parallel()
	var probes atomic.Int32
	flushed := make(chan []string, 2)

	c := NewEventCoalescer(func(_ context.Context, _ string, relDirs []string, _ bool) {
		flushed <- relDirs
	}, CoalescerOptions{
		QuietWindow:      25 * time.Millisecond,
		MaxWindow:        60 * time.Millisecond,
		StabilityDelay:   30 * time.Millisecond,
		StabilityMaxWait: 5 * time.Second,
		StabilityProbe: func(_ context.Context, _, _ string) bool {
			// Busy for the first 3 probes, then stable.
			return probes.Add(1) <= 3
		},
	})
	defer c.Close()

	c.Add(Event{
		LibraryID:    "lib-win",
		ProviderType: database.ProviderLocal,
		RelPath:      "ActiveSeries/Vol1.cbz",
		Op:           OpModify,
	})

	select {
	case dirs := <-flushed:
		if len(dirs) != 1 || dirs[0] != "ActiveSeries" {
			t.Fatalf("flushed dirs = %v, want [ActiveSeries]", dirs)
		}
		if got := probes.Load(); got != 4 {
			t.Fatalf("stability probes = %d, want 4", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for deferred batch after stability settled (probes=%d)", probes.Load())
	}
}

func TestLocalStabilityTrackerZeroByteAndGrowing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seriesDir := filepath.Join(root, "SeriesA")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(seriesDir, "Vol01.cbz")
	// 1. 0-byte file -> busy
	if err := os.WriteFile(cbzPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(10 * time.Second)
	tracker := NewLocalStabilityTracker(0, func() time.Time { return now })

	if !tracker.ProbeDir(context.Background(), root, "SeriesA") {
		t.Fatal("expected 0-byte comic to report busy=true")
	}

	// 2. Growing from 0 -> 10 bytes -> busy
	if err := os.WriteFile(cbzPath, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !tracker.ProbeDir(context.Background(), root, "SeriesA") {
		t.Fatal("expected growing comic to report busy=true")
	}

	// 3. Stable at 10 bytes -> not busy
	if tracker.ProbeDir(context.Background(), root, "SeriesA") {
		t.Fatal("expected stabilized comic to report busy=false")
	}
}
