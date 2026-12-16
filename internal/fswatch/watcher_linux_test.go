//go:build linux

package fswatch

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestWatchTreeAtomicSubtreeRewrite(t *testing.T) {
	t.Parallel()
	tree := newWatchTree()
	tree.put(1, ".")
	tree.put(2, "OldDir")
	tree.put(3, "OldDir/Sub1")
	tree.put(4, "OldDir/Sub1/Deep")
	tree.put(5, "OldDirSibling")

	changed := tree.rewriteSubtree("OldDir", "NewDir")
	if changed != 3 {
		t.Fatalf("rewriteSubtree changed %d entries, want 3", changed)
	}
	wants := map[int32]string{
		1: ".",
		2: "NewDir",
		3: "NewDir/Sub1",
		4: "NewDir/Sub1/Deep",
		5: "OldDirSibling",
	}
	for wd, want := range wants {
		got, ok := tree.pathOf(wd)
		if !ok || got != want {
			t.Fatalf("pathOf(%d) = %q (ok=%v), want %q", wd, got, ok, want)
		}
		if backWD, ok := tree.pathToWD[want]; !ok || backWD != wd {
			t.Fatalf("pathToWD[%q] = %d (ok=%v), want %d", want, backWD, ok, wd)
		}
	}
	if _, exists := tree.pathToWD["OldDir"]; exists {
		t.Fatal("stale OldDir key still present in pathToWD")
	}
}

func TestLinuxWatcherInotifyCreateCloseWriteAndDirRename(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	seriesDir := filepath.Join(root, "SeriesOld")
	subDir := filepath.Join(seriesDir, "Arc1")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []Event
	evCh := make(chan Event, 64)

	w, err := NewWatcher("lib-linux", database.ProviderLocal, root, WatcherCallbacks{
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			select {
			case evCh <- ev:
			default:
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	if err := w.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Wait until background initial recursive watch finishes.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := w.Stats()
		if !st.Initializing && st.WatchCount >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := w.Stats(); st.Initializing || st.WatchCount < 3 {
		t.Fatalf("watcher did not finish initializing: %+v", st)
	}

	// 1. Open file for write without closing: IN_CREATE for regular file MUST NOT emit an event!
	openPath := filepath.Join(subDir, "Vol01.cbz")
	f, err := os.Create(openPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("partial-data")); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	select {
	case unexpected := <-evCh:
		_ = f.Close()
		t.Fatalf("ordinary file IN_CREATE unexpectedly emitted event before close: %+v", unexpected)
	case <-time.After(150 * time.Millisecond):
	}

	// Closing the file emits IN_CLOSE_WRITE -> OpModify.
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	waitForEvent := func(pred func(Event) bool, desc string) Event {
		t.Helper()
		timeout := time.After(2 * time.Second)
		for {
			select {
			case ev := <-evCh:
				if pred(ev) {
					return ev
				}
			case <-timeout:
				mu.Lock()
				snapshot := append([]Event(nil), events...)
				mu.Unlock()
				t.Fatalf("timed out waiting for %s; saw events=%+v", desc, snapshot)
			}
		}
	}
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpModify && !ev.IsDir && ev.RelPath == "SeriesOld/Arc1/Vol01.cbz"
	}, "IN_CLOSE_WRITE for SeriesOld/Arc1/Vol01.cbz")

	// 2. Rename parent directory SeriesOld -> SeriesNew:
	//    must notify both old & new prefixes AND atomically rewrite child Arc1 wd prefix!
	renamedDir := filepath.Join(root, "SeriesNew")
	if err := os.Rename(seriesDir, renamedDir); err != nil {
		t.Fatal(err)
	}
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpRename && ev.IsDir && ev.RelPath == "SeriesOld"
	}, "dir rename old prefix SeriesOld")
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpRename && ev.IsDir && ev.RelPath == "SeriesNew"
	}, "dir rename new prefix SeriesNew")

	// Write a new file inside the renamed child subdir: must resolve under SeriesNew/Arc1!
	if err := os.WriteFile(filepath.Join(renamedDir, "Arc1", "Vol02.cbz"), []byte("vol2"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpModify && !ev.IsDir && ev.RelPath == "SeriesNew/Arc1/Vol02.cbz"
	}, "child write under rewritten SeriesNew/Arc1 prefix")

	// 3. New directory created dynamically -> immediately watched and emits IsDir OpCreate.
	freshDir := filepath.Join(root, "FreshSeries")
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpCreate && ev.IsDir && ev.RelPath == "FreshSeries"
	}, "dynamic IN_CREATE|IN_ISDIR FreshSeries")
	if err := os.WriteFile(filepath.Join(freshDir, "Vol01.cbz"), []byte("fresh"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForEvent(func(ev Event) bool {
		return ev.Op == OpModify && !ev.IsDir && ev.RelPath == "FreshSeries/Vol01.cbz"
	}, "file inside dynamically created FreshSeries")
}
