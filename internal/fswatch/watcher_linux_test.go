//go:build linux

package fswatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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

func TestLinuxWatcherPendingMoveWDOwnershipAndSameNameRecreate(t *testing.T) {
	t.Parallel()
	// 1. Deterministic unit verification: IN_MOVED_FROM detaches old WDs, IN_IGNORED prunes them,
	//    recreating same path installs new WD, and expirePendingMoves neither removes new WD nor emits fake OpDelete.
	var mu sync.Mutex
	var events []Event
	w := &linuxWatcher{
		libraryID:    "lib-unit",
		providerType: database.ProviderLocal,
		rootPath:     t.TempDir(),
		tree:         newWatchTree(),
		pendingMoves: make(map[uint32]*pendingDirMove),
		inotifyFD:    -1,
		cb: WatcherCallbacks{
			OnEvent: func(ev Event) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			},
		},
	}
	w.tree.put(1, ".")
	w.tree.put(10, "Target")
	w.tree.put(11, "Target/Sub")
	w.tree.put(12, "Vanished")
	w.rootWD = 1

	// Move Target out (cookie 77) and Vanished out (cookie 88).
	w.handleEvent(1, unix.IN_MOVED_FROM|unix.IN_ISDIR, 77, "Target")
	w.handleEvent(1, unix.IN_MOVED_FROM|unix.IN_ISDIR, 88, "Vanished")
	if _, ok := w.tree.pathToWD["Target"]; ok {
		t.Fatal("IN_MOVED_FROM must detach Target from live tree immediately")
	}
	if _, ok := w.tree.pathToWD["Target/Sub"]; ok {
		t.Fatal("IN_MOVED_FROM must detach Target/Sub from live tree immediately")
	}

	// IN_IGNORED removes wd 11 from pendingMoves[77].subWDs.
	w.handleEvent(11, unix.IN_IGNORED, 0, "")
	if _, still := w.pendingMoves[77].subWDs[11]; still {
		t.Fatal("IN_IGNORED must remove wd from pendingMoves.subWDs")
	}

	// Same-name directory "Target" recreated with a new watch descriptor 20.
	w.tree.put(20, "Target")
	w.tree.put(21, "Target/NewSub")

	// Expire both pending moves after TTL.
	w.expirePendingMoves(time.Now().Add(linuxRenameCookieTTL + time.Second))

	// New Target (wd 20, 21) MUST remain intact in w.tree!
	if got, ok := w.tree.pathOf(20); !ok || got != "Target" {
		t.Fatalf("new Target wd 20 was clobbered on old cookie expiry: got=(%q, %v)", got, ok)
	}
	if got, ok := w.tree.pathOf(21); !ok || got != "Target/NewSub" {
		t.Fatalf("new Target/NewSub wd 21 was clobbered on old cookie expiry: got=(%q, %v)", got, ok)
	}
	// Events MUST contain OpDelete for Vanished, and MUST NOT contain fake OpDelete for replaced Target.
	mu.Lock()
	snap := append([]Event(nil), events...)
	mu.Unlock()
	sawVanishedDelete := false
	for _, ev := range snap {
		if ev.Op == OpDelete && ev.RelPath == "Target" {
			t.Fatalf("expirePendingMoves emitted fake OpDelete for replaced Target: %+v", snap)
		}
		if ev.Op == OpDelete && ev.IsDir && ev.RelPath == "Vanished" {
			sawVanishedDelete = true
		}
	}
	if !sawVanishedDelete {
		t.Fatalf("expected OpDelete for unreplaced Vanished dir, got %+v", snap)
	}

	// 2. Real inotify integration: move TargetDir outside root, immediately recreate TargetDir inside 1.5s window,
	//    wait past 1.5s expiry, and verify NO fake OpDelete + subsequent writes inside new TargetDir are still watched!
	parentTmp := t.TempDir()
	root := filepath.Join(parentTmp, "root")
	outside := filepath.Join(parentTmp, "outside")
	targetDir := filepath.Join(root, "TargetDir")
	if err := os.MkdirAll(filepath.Join(targetDir, "Sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	var liveMu sync.Mutex
	var liveEvents []Event
	evCh := make(chan Event, 128)
	lw, err := NewWatcher("lib-recreate", database.ProviderLocal, root, WatcherCallbacks{
		OnEvent: func(ev Event) {
			liveMu.Lock()
			liveEvents = append(liveEvents, ev)
			liveMu.Unlock()
			select {
			case evCh <- ev:
			default:
			}
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := lw.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lw.Close() }()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := lw.Stats(); !st.Initializing && st.WatchCount >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Move TargetDir outside root, then immediately recreate TargetDir within 1.5s cookie TTL.
	if err := os.Rename(targetDir, filepath.Join(outside, "TargetDir")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Wait past 1.5s cookie expiry (plus poll timeout 300ms).
	time.Sleep(linuxRenameCookieTTL + 450*time.Millisecond)

	// Write a comic inside the recreated TargetDir: its watch MUST still be alive!
	if err := os.WriteFile(filepath.Join(targetDir, "AfterExpiry.cbz"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	gotAfterExpiry := false
	timeout := time.After(2 * time.Second)
	for !gotAfterExpiry {
		select {
		case ev := <-evCh:
			if ev.Op == OpModify && !ev.IsDir && ev.RelPath == "TargetDir/AfterExpiry.cbz" {
				gotAfterExpiry = true
			}
		case <-timeout:
			liveMu.Lock()
			t.Fatalf("recreated TargetDir lost its watch after 1.5s expiry; events=%+v", liveEvents)
		}
	}
	liveMu.Lock()
	for _, ev := range liveEvents {
		if ev.Op == OpDelete && ev.IsDir && ev.RelPath == "TargetDir" {
			liveMu.Unlock()
			t.Fatalf("unexpected fake OpDelete for recreated TargetDir: %+v", liveEvents)
		}
	}
	liveMu.Unlock()
}

func TestLinuxWatcherInitConcurrentRenameRace(t *testing.T) {
	t.Parallel()
	// 1. Deterministic test of addSingleWatch renameGen + initRenameLog replay.
	root := t.TempDir()
	renamedAbs := filepath.Join(root, "DirB", "Sub")
	if err := os.MkdirAll(renamedAbs, 0o755); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()

	unitW := &linuxWatcher{
		libraryID:    "lib-init-unit",
		providerType: database.ProviderLocal,
		rootPath:     root,
		tree:         newWatchTree(),
		pendingMoves: make(map[uint32]*pendingDirMove),
		inotifyFD:    fd,
		initializing: true,
		ctx:          context.Background(),
	}
	// Simulate: rename occurred while addSingleWatch sampled gen=0 before InotifyAddWatch.
	unitW.mu.Lock()
	unitW.recordRenameLocked("DirA", "DirB")
	unitW.mu.Unlock()
	if len(unitW.initRenameLog) != 1 || len(unitW.pendingInitRewalk) != 1 || unitW.pendingInitRewalk[0] != "DirB" {
		t.Fatalf("unexpected init rename state: log=%+v rewalk=%+v", unitW.initRenameLog, unitW.pendingInitRewalk)
	}
	// Replay helper must rewrite "DirA/Sub" -> "DirB/Sub".
	if got := rewriteRelPrefix("DirA/Sub", unitW.initRenameLog[0].oldRel, unitW.initRenameLog[0].newRel); got != "DirB/Sub" {
		t.Fatalf("rewriteRelPrefix = %q, want DirB/Sub", got)
	}

	// 2. Live concurrent stress test under -race: rename directories WHILE initialRegisterLoop is walking!
	liveRoot := t.TempDir()
	for i := 0; i < 24; i++ {
		if err := os.MkdirAll(filepath.Join(liveRoot, fmt.Sprintf("InitDir%02d", i), "Child"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	evCh := make(chan Event, 256)
	lw, err := NewWatcher("lib-init-race", database.ProviderLocal, liveRoot, WatcherCallbacks{
		OnEvent: func(ev Event) {
			select {
			case evCh <- ev:
			default:
			}
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := lw.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lw.Close() }()

	// Immediately race directory renames against initialRegisterLoop!
	renames := []struct{ oldName, newName string }{
		{"InitDir02", "RenamedDir02"},
		{"InitDir10", "RenamedDir10"},
		{"InitDir18", "RenamedDir18"},
	}
	for _, rn := range renames {
		if err := os.Rename(filepath.Join(liveRoot, rn.oldName), filepath.Join(liveRoot, rn.newName)); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if !lw.Stats().Initializing {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if lw.Stats().Initializing {
		t.Fatalf("watcher stuck initializing: %+v", lw.Stats())
	}

	// Verify initRenameLog & pendingInitRewalk were cleared once initializing became false.
	impl := lw.(*linuxWatcher)
	impl.mu.Lock()
	logLen := len(impl.initRenameLog)
	rewalkLen := len(impl.pendingInitRewalk)
	impl.mu.Unlock()
	if logLen != 0 || rewalkLen != 0 {
		t.Fatalf("expected init rename buffers cleared after init, got log=%d rewalk=%d", logLen, rewalkLen)
	}

	// Write files inside every renamed directory's Child subdir and verify events carry the NEW paths!
	wantPaths := make(map[string]bool)
	for _, rn := range renames {
		rel := rn.newName + "/Child/Vol01.cbz"
		wantPaths[rel] = false
		if err := os.WriteFile(filepath.Join(liveRoot, rn.newName, "Child", "Vol01.cbz"), []byte("cbz"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	waitDeadline := time.After(3 * time.Second)
	for {
		allFound := true
		for _, seen := range wantPaths {
			if !seen {
				allFound = false
				break
			}
		}
		if allFound {
			break
		}
		select {
		case ev := <-evCh:
			if ev.Op == OpModify && !ev.IsDir {
				if _, ok := wantPaths[ev.RelPath]; ok {
					wantPaths[ev.RelPath] = true
				}
			}
		case <-waitDeadline:
			t.Fatalf("timed out waiting for writes under concurrently-renamed init dirs; found=%+v", wantPaths)
		}
	}
}

func TestLinuxWatcherCloseDoesNotMarkDegraded(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	subDir := filepath.Join(root, "SubA")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var onErrCalled atomic.Bool
	wCtx, wCancel := context.WithCancel(context.Background())
	lw := &linuxWatcher{
		libraryID:    "lib-close",
		providerType: "local_fs",
		rootPath:     root,
		ctx:          wCtx,
		cancel:       wCancel,
		tree:         newWatchTree(),
		pendingMoves: make(map[uint32]*pendingDirMove),
		cb: WatcherCallbacks{
			OnError: func(error) { onErrCalled.Store(true) },
		},
	}

	// Simulate normal shutdown cancellation occurring just before handleDirEvent attaches watches.
	wCancel()
	lw.handleDirEvent(unix.IN_CREATE|unix.IN_ISDIR, 0, "SubA")
	lw.handleDirEvent(unix.IN_MOVED_TO|unix.IN_ISDIR, 0, "SubA")

	st := lw.Stats()
	if st.Degraded || st.LastError != "" || onErrCalled.Load() {
		t.Fatalf("normal Close cancellation falsely marked watcher degraded: stats=%+v onErr=%v", st, onErrCalled.Load())
	}
}
