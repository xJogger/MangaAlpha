//go:build linux

package fswatch

// INVARIANT(§2.6)

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

const (
	linuxInotifyMask uint32 = unix.IN_CLOSE_WRITE |
		unix.IN_MOVED_TO |
		unix.IN_MOVED_FROM |
		unix.IN_CREATE |
		unix.IN_DELETE |
		unix.IN_DELETE_SELF |
		unix.IN_MOVE_SELF |
		unix.IN_ONLYDIR

	linuxRenameCookieTTL = 1500 * time.Millisecond
)

type pendingDirMove struct {
	oldRel  string
	movedAt time.Time
	subWDs  map[int32]string // wd -> suffix relative to oldRel ("" or "/...")
}

type initRenameOp struct {
	gen    uint64
	oldRel string
	newRel string
}

func rewriteRelPrefix(rel, oldPrefix, newPrefix string) string {
	if oldPrefix == "" || oldPrefix == "." || newPrefix == "" || newPrefix == "." || oldPrefix == newPrefix {
		return rel
	}
	if rel == oldPrefix {
		return newPrefix
	}
	if strings.HasPrefix(rel, oldPrefix+"/") {
		return newPrefix + rel[len(oldPrefix):]
	}
	return rel
}

// watchTree tracks bidirectional wd <-> relative-path mappings and atomic subtree
// prefix rewrites during directory renames.
type watchTree struct {
	wdToPath map[int32]string
	pathToWD map[string]int32
}

func newWatchTree() *watchTree {
	return &watchTree{
		wdToPath: make(map[int32]string),
		pathToWD: make(map[string]int32),
	}
}

func (t *watchTree) put(wd int32, rel string) {
	if oldRel, ok := t.wdToPath[wd]; ok && oldRel != rel {
		if t.pathToWD[oldRel] == wd {
			delete(t.pathToWD, oldRel)
		}
	}
	if oldWD, ok := t.pathToWD[rel]; ok && oldWD != wd {
		delete(t.wdToPath, oldWD)
	}
	t.wdToPath[wd] = rel
	t.pathToWD[rel] = wd
}

func (t *watchTree) removeWD(wd int32) (string, bool) {
	rel, ok := t.wdToPath[wd]
	if !ok {
		return "", false
	}
	delete(t.wdToPath, wd)
	if t.pathToWD[rel] == wd {
		delete(t.pathToWD, rel)
	}
	return rel, true
}

func (t *watchTree) pathOf(wd int32) (string, bool) {
	rel, ok := t.wdToPath[wd]
	return rel, ok
}

func (t *watchTree) count() int {
	return len(t.wdToPath)
}

// rewriteSubtree atomically updates every wd under oldPrefix (including oldPrefix itself)
// to point to the corresponding path under newPrefix.
func (t *watchTree) rewriteSubtree(oldPrefix, newPrefix string) int {
	if oldPrefix == "" || oldPrefix == "." || newPrefix == "" || newPrefix == "." || oldPrefix == newPrefix {
		return 0
	}
	type pair struct {
		wd     int32
		oldRel string
		newRel string
	}
	var updates []pair
	prefixSlash := oldPrefix + "/"
	for wd, rel := range t.wdToPath {
		if rel == oldPrefix {
			updates = append(updates, pair{wd: wd, oldRel: rel, newRel: newPrefix})
		} else if strings.HasPrefix(rel, prefixSlash) {
			updates = append(updates, pair{wd: wd, oldRel: rel, newRel: newPrefix + rel[len(oldPrefix):]})
		}
	}
	for _, u := range updates {
		if t.pathToWD[u.oldRel] == u.wd {
			delete(t.pathToWD, u.oldRel)
		}
	}
	for _, u := range updates {
		t.wdToPath[u.wd] = u.newRel
		t.pathToWD[u.newRel] = u.wd
	}
	return len(updates)
}

// detachSubtree removes all entries equal to or below prefix from the live tree
// and returns their wd -> suffix (relative to prefix) ownership map.
func (t *watchTree) detachSubtree(prefix string) map[int32]string {
	if prefix == "" || prefix == "." {
		return nil
	}
	prefixSlash := prefix + "/"
	detached := make(map[int32]string)
	for wd, rel := range t.wdToPath {
		if rel == prefix {
			detached[wd] = ""
		} else if strings.HasPrefix(rel, prefixSlash) {
			detached[wd] = rel[len(prefix):]
		}
	}
	for wd := range detached {
		t.removeWD(wd)
	}
	return detached
}

// removeSubtree deletes all entries equal to or below prefix and returns their wds.
func (t *watchTree) removeSubtree(prefix string) []int32 {
	if prefix == "" || prefix == "." {
		return nil
	}
	prefixSlash := prefix + "/"
	var removed []int32
	for wd, rel := range t.wdToPath {
		if rel == prefix || strings.HasPrefix(rel, prefixSlash) {
			removed = append(removed, wd)
		}
	}
	for _, wd := range removed {
		t.removeWD(wd)
	}
	return removed
}

type devIno struct {
	dev uint64
	ino uint64
}

type linuxWatcher struct {
	libraryID    string
	providerType string
	rootPath     string
	cb           WatcherCallbacks
	logger       *slog.Logger

	mu                sync.Mutex
	tree              *watchTree
	rootWD            int32
	watchLimit        int
	active            bool
	initializing      bool
	degraded          bool
	lastError         string
	lastOverflow      time.Time
	pendingMoves      map[uint32]*pendingDirMove
	renameGen         uint64
	initRenameLog     []initRenameOp
	pendingInitRewalk []string

	inotifyFD int
	wakeR     int
	wakeW     int

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	stop   sync.Once
}

// NewWatcher creates a zero-CGO Linux inotify directory tree watcher.
func NewWatcher(libraryID, providerType, rootPath string, cb WatcherCallbacks, logger *slog.Logger) (Watcher, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cleanRoot, err := filepath.Abs(strings.TrimSpace(rootPath))
	if err != nil {
		return nil, err
	}
	cleanRoot = filepath.Clean(cleanRoot)
	info, err := os.Stat(cleanRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, localfs.ErrNotDirectory
	}
	return &linuxWatcher{
		libraryID:    libraryID,
		providerType: providerType,
		rootPath:     cleanRoot,
		cb:           cb,
		logger:       logger,
		tree:         newWatchTree(),
		pendingMoves: make(map[uint32]*pendingDirMove),
		inotifyFD:    -1,
		wakeR:        -1,
		wakeW:        -1,
	}, nil
}

func readLinuxMaxUserWatches() int {
	raw, err := os.ReadFile("/proc/sys/fs/inotify/max_user_watches")
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func (w *linuxWatcher) Start(parentCtx context.Context) error {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("inotify_init1: %w", err)
	}
	var pipeFDs [2]int
	if err := unix.Pipe2(pipeFDs[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("pipe2: %w", err)
	}

	limit := readLinuxMaxUserWatches()
	ctx, cancel := context.WithCancel(parentCtx)

	w.mu.Lock()
	w.inotifyFD = fd
	w.wakeR = pipeFDs[0]
	w.wakeW = pipeFDs[1]
	w.watchLimit = limit
	w.ctx = ctx
	w.cancel = cancel
	w.active = true
	w.initializing = true
	w.degraded = false
	w.lastError = ""
	w.mu.Unlock()

	// Start event reader and asynchronous recursive watch registration in background
	// so server startup is never blocked by large directory trees.
	w.wg.Add(2)
	go w.eventLoop()
	go w.initialRegisterLoop()
	return nil
}

func (w *linuxWatcher) Close() error {
	w.stop.Do(func() {
		w.mu.Lock()
		cancel := w.cancel
		wakeW := w.wakeW
		w.active = false
		w.initializing = false
		w.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if wakeW >= 0 {
			var b [1]byte
			_, _ = unix.Write(wakeW, b[:])
		}
		w.wg.Wait()

		w.mu.Lock()
		if w.inotifyFD >= 0 {
			_ = unix.Close(w.inotifyFD)
			w.inotifyFD = -1
		}
		if w.wakeR >= 0 {
			_ = unix.Close(w.wakeR)
			w.wakeR = -1
		}
		if w.wakeW >= 0 {
			_ = unix.Close(w.wakeW)
			w.wakeW = -1
		}
		w.mu.Unlock()
	})
	return nil
}

func (w *linuxWatcher) Stats() WatcherStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WatcherStats{
		Active:       w.active,
		Initializing: w.initializing,
		WatchCount:   w.tree.count(),
		WatchLimit:   w.watchLimit,
		Degraded:     w.degraded,
		LastError:    w.lastError,
	}
}

func (w *linuxWatcher) wakePoll() {
	w.mu.Lock()
	wakeW := w.wakeW
	w.mu.Unlock()
	if wakeW >= 0 {
		var b [1]byte
		_, _ = unix.Write(wakeW, b[:])
	}
}

func (w *linuxWatcher) initialRegisterLoop() {
	defer w.wg.Done()
	finishedClean := false
	defer func() {
		if !finishedClean {
			w.mu.Lock()
			w.initializing = false
			w.initRenameLog = nil
			w.pendingInitRewalk = nil
			w.mu.Unlock()
		}
	}()
	if err := w.addWatchRecursive(w.rootPath, ".", true); err != nil {
		if w.ctx.Err() != nil {
			return
		}
		w.failAndStop(err)
		return
	}
	for {
		if w.ctx.Err() != nil {
			return
		}
		w.mu.Lock()
		if len(w.pendingInitRewalk) == 0 {
			w.initializing = false
			w.initRenameLog = nil
			w.pendingInitRewalk = nil
			finishedClean = true
			w.mu.Unlock()
			return
		}
		batch := w.pendingInitRewalk
		w.pendingInitRewalk = nil
		w.mu.Unlock()

		for _, rel := range batch {
			if w.ctx.Err() != nil {
				return
			}
			absDir, err := localfs.ResolveSafePath(w.rootPath, rel)
			if err != nil {
				continue
			}
			if err := w.addWatchRecursive(absDir, rel, false); err != nil {
				if w.ctx.Err() != nil {
					return
				}
				w.failAndStop(err)
				return
			}
		}
	}
}

func (w *linuxWatcher) recordRenameLocked(oldRel, newRel string) {
	if oldRel == "" || newRel == "" || oldRel == newRel {
		return
	}
	w.renameGen++
	if w.initializing {
		w.initRenameLog = append(w.initRenameLog, initRenameOp{
			gen:    w.renameGen,
			oldRel: oldRel,
			newRel: newRel,
		})
		for i, pending := range w.pendingInitRewalk {
			w.pendingInitRewalk[i] = rewriteRelPrefix(pending, oldRel, newRel)
		}
		if !slices.Contains(w.pendingInitRewalk, newRel) {
			w.pendingInitRewalk = append(w.pendingInitRewalk, newRel)
		}
	}
}

func (w *linuxWatcher) failAndStop(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) && w.ctx != nil && w.ctx.Err() != nil {
		return
	}
	w.mu.Lock()
	if w.degraded {
		w.mu.Unlock()
		return
	}
	w.degraded = true
	w.active = false
	w.initializing = false
	w.lastError = err.Error()
	cancel := w.cancel
	w.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	w.wakePoll()
	if w.cb.OnError != nil {
		w.cb.OnError(err)
	}
}

func (w *linuxWatcher) enospcError() error {
	w.mu.Lock()
	limit := w.watchLimit
	count := w.tree.count()
	w.mu.Unlock()
	msg := fmt.Sprintf(
		"Linux inotify 监听目录数已达系统上限（ENOSPC，当前 fs.inotify.max_user_watches=%d，已挂 %d 个目录），已自动停止残缺监听实例以避免漏扫。请调大系统限制：Linux 执行 sysctl -w fs.inotify.max_user_watches=524288；群晖（Synology）/威联通（QNAP）请在计划任务或开机脚本中执行 sysctl -w fs.inotify.max_user_watches=524288。",
		limit, count,
	)
	w.logger.Warn("inotify max_user_watches limit reached; stopping incomplete watcher",
		"library_id", w.libraryID, "watch_count", count, "watch_limit", limit)
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelWarn,
		Component:     "fswatch",
		Stage:         "watch_register",
		Action:        "enospc",
		Code:          "INOTIFY_ENOSPC",
		CorrelationID: w.libraryID,
		Detail:        msg,
		Meta: map[string]any{
			"watchCount": count,
			"watchLimit": limit,
		},
	})
	return errors.New(msg)
}

func (w *linuxWatcher) addSingleWatch(absDir, relDir string, isRoot bool) error {
	if w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	w.mu.Lock()
	gen := w.renameGen
	w.mu.Unlock()

	wdInt, err := unix.InotifyAddWatch(w.inotifyFD, absDir, linuxInotifyMask)
	if err != nil {
		if errors.Is(err, unix.ENOSPC) {
			return w.enospcError()
		}
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.EACCES) {
			if isRoot {
				return fmt.Errorf("无法监听书库根目录：%w", err)
			}
			return nil
		}
		return err
	}
	wd := int32(wdInt)
	w.mu.Lock()
	if !isRoot && w.renameGen != gen {
		for _, op := range w.initRenameLog {
			if op.gen > gen {
				relDir = rewriteRelPrefix(relDir, op.oldRel, op.newRel)
			}
		}
	}
	for _, pm := range w.pendingMoves {
		delete(pm.subWDs, wd)
	}
	w.tree.put(wd, relDir)
	if isRoot {
		w.rootWD = wd
	}
	w.mu.Unlock()
	return nil
}

func (w *linuxWatcher) addWatchRecursive(startAbs, startRel string, isRoot bool) error {
	type dirItem struct {
		abs string
		rel string
	}
	visited := make(map[devIno]struct{})
	queue := []dirItem{{abs: startAbs, rel: startRel}}
	first := true

	for len(queue) > 0 {
		if w.ctx.Err() != nil {
			return w.ctx.Err()
		}
		cur := queue[0]
		queue = queue[1:]

		var st unix.Stat_t
		if err := unix.Stat(cur.abs, &st); err != nil {
			if first && isRoot {
				return fmt.Errorf("无法访问书库根目录：%w", err)
			}
			first = false
			continue
		}
		key := devIno{dev: uint64(st.Dev), ino: uint64(st.Ino)} //nolint:unconvert // Stat_t.Dev is uint32 on linux/mips
		if _, seen := visited[key]; seen {
			first = false
			continue
		}
		visited[key] = struct{}{}

		if err := w.addSingleWatch(cur.abs, cur.rel, first && isRoot); err != nil {
			return err
		}
		first = false

		entries, err := os.ReadDir(cur.abs)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
				continue
			}
			continue
		}
		for _, de := range entries {
			name := de.Name()
			if localfs.IsIgnoredSystemName(name) {
				continue
			}
			isDir := de.IsDir()
			childAbs := filepath.Join(cur.abs, name)
			if !isDir && !de.Type().IsRegular() {
				if info, sErr := os.Stat(childAbs); sErr == nil && info.IsDir() {
					isDir = true
				}
			}
			if !isDir {
				continue
			}
			childRel := name
			if cur.rel != "" && cur.rel != "." {
				childRel = cur.rel + "/" + name
			}
			queue = append(queue, dirItem{abs: childAbs, rel: childRel})
		}
	}
	return nil
}

func (w *linuxWatcher) eventLoop() {
	defer w.wg.Done()
	buf := make([]byte, 64*1024)

	for w.ctx.Err() == nil {
		timeoutMs := -1
		w.mu.Lock()
		if len(w.pendingMoves) > 0 {
			timeoutMs = 300
		}
		w.mu.Unlock()

		pollFDs := []unix.PollFd{
			{Fd: int32(w.inotifyFD), Events: unix.POLLIN},
			{Fd: int32(w.wakeR), Events: unix.POLLIN},
		}
		_, err := unix.Poll(pollFDs, timeoutMs)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if w.ctx.Err() != nil {
				return
			}
			w.failAndStop(fmt.Errorf("inotify poll failed: %w", err))
			return
		}
		if w.ctx.Err() != nil {
			return
		}
		if pollFDs[1].Revents&unix.POLLIN != 0 {
			var drain [64]byte
			_, _ = unix.Read(w.wakeR, drain[:])
			if w.ctx.Err() != nil {
				return
			}
		}
		if pollFDs[0].Revents&unix.POLLIN != 0 {
			for w.ctx.Err() == nil {
				n, rErr := unix.Read(w.inotifyFD, buf)
				if rErr != nil {
					if errors.Is(rErr, unix.EAGAIN) || errors.Is(rErr, unix.EWOULDBLOCK) || errors.Is(rErr, unix.EINTR) {
						break
					}
					if w.ctx.Err() != nil {
						return
					}
					w.failAndStop(fmt.Errorf("inotify read failed: %w", rErr))
					return
				}
				if n <= 0 {
					break
				}
				w.processBuffer(buf[:n])
			}
		}
		w.expirePendingMoves(time.Now())
	}
}

func (w *linuxWatcher) processBuffer(raw []byte) {
	const headerSize = int(unsafe.Sizeof(unix.InotifyEvent{}))
	offset := 0
	for offset+headerSize <= len(raw) {
		ev := (*unix.InotifyEvent)(unsafe.Pointer(&raw[offset]))
		nameLen := int(ev.Len)
		if nameLen < 0 || offset+headerSize+nameLen > len(raw) {
			break
		}
		var name string
		if nameLen > 0 {
			nameBytes := raw[offset+headerSize : offset+headerSize+nameLen]
			if nul := bytes.IndexByte(nameBytes, 0); nul >= 0 {
				nameBytes = nameBytes[:nul]
			}
			name = string(nameBytes)
		}
		offset += headerSize + nameLen
		w.handleEvent(ev.Wd, ev.Mask, ev.Cookie, name)
	}
}

func (w *linuxWatcher) handleEvent(wd int32, mask, cookie uint32, name string) {
	if mask&unix.IN_Q_OVERFLOW != 0 {
		w.handleOverflow()
		return
	}

	if mask&unix.IN_IGNORED != 0 {
		w.mu.Lock()
		w.tree.removeWD(wd)
		for _, pm := range w.pendingMoves {
			delete(pm.subWDs, wd)
		}
		w.mu.Unlock()
		return
	}

	w.mu.Lock()
	dirRel, ok := w.tree.pathOf(wd)
	isRootWD := wd == w.rootWD
	w.mu.Unlock()
	if !ok {
		return
	}

	if mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
		if isRootWD {
			w.failAndStop(errors.New("书库根目录已被移动或删除，已停止本地实时监听。"))
		}
		return
	}

	if name == "" {
		return
	}
	childRel := name
	if dirRel != "" && dirRel != "." {
		childRel = path.Join(dirRel, name)
	}
	if IsIgnoredPath(childRel) {
		return
	}

	isDir := mask&unix.IN_ISDIR != 0
	if isDir {
		w.handleDirEvent(mask, cookie, childRel)
		return
	}
	w.handleFileEvent(mask, childRel)
}

func (w *linuxWatcher) attachSubtreeWatch(childRel string) bool {
	absDir, err := localfs.ResolveSafePath(w.rootPath, childRel)
	if err != nil {
		return true
	}
	if err := w.addWatchRecursive(absDir, childRel, false); err != nil {
		if !errors.Is(err, context.Canceled) && (w.ctx == nil || w.ctx.Err() == nil) {
			w.failAndStop(err)
		}
		return false
	}
	return true
}

func (w *linuxWatcher) handleDirEvent(mask, cookie uint32, childRel string) {
	switch {
	case mask&unix.IN_CREATE != 0:
		if !w.attachSubtreeWatch(childRel) {
			return
		}
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpCreate,
			IsDir:        true,
		})

	case mask&unix.IN_MOVED_FROM != 0:
		if cookie != 0 {
			w.mu.Lock()
			subWDs := w.tree.detachSubtree(childRel)
			w.pendingMoves[cookie] = &pendingDirMove{
				oldRel:  childRel,
				movedAt: time.Now(),
				subWDs:  subWDs,
			}
			w.mu.Unlock()
			return
		}
		w.removeSubtreeWatches(childRel)
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpDelete,
			IsDir:        true,
		})

	case mask&unix.IN_MOVED_TO != 0:
		var matched *pendingDirMove
		var hadMatch bool
		reattachedCount := 0
		if cookie != 0 {
			w.mu.Lock()
			matched, hadMatch = w.pendingMoves[cookie]
			if hadMatch {
				delete(w.pendingMoves, cookie)
				for wd, suffix := range matched.subWDs {
					w.tree.put(wd, childRel+suffix)
					reattachedCount++
				}
				w.recordRenameLocked(matched.oldRel, childRel)
			}
			w.mu.Unlock()
		}
		if hadMatch {
			if reattachedCount == 0 && !w.attachSubtreeWatch(childRel) {
				return
			}
			// Parent directory renamed within watched tree: both old and new subtrees notified.
			w.emitEvent(Event{
				LibraryID:    w.libraryID,
				ProviderType: w.providerType,
				RelPath:      matched.oldRel,
				Op:           OpRename,
				IsDir:        true,
			})
			w.emitEvent(Event{
				LibraryID:    w.libraryID,
				ProviderType: w.providerType,
				RelPath:      childRel,
				Op:           OpRename,
				IsDir:        true,
			})
			return
		}
		// Directory moved into the watched root from outside: attach watches recursively.
		if !w.attachSubtreeWatch(childRel) {
			return
		}
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpCreate,
			IsDir:        true,
		})

	case mask&unix.IN_DELETE != 0:
		w.removeSubtreeWatches(childRel)
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpDelete,
			IsDir:        true,
		})
	}
}

func (w *linuxWatcher) handleFileEvent(mask uint32, childRel string) {
	// Ordinary file IN_CREATE MUST NOT trigger ingest: wait for IN_CLOSE_WRITE or IN_MOVED_TO.
	switch {
	case mask&unix.IN_CLOSE_WRITE != 0:
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpModify,
			IsDir:        false,
		})
	case mask&unix.IN_MOVED_TO != 0:
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpCreate,
			IsDir:        false,
		})
	case mask&(unix.IN_MOVED_FROM|unix.IN_DELETE) != 0:
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      childRel,
			Op:           OpDelete,
			IsDir:        false,
		})
	}
}

func (w *linuxWatcher) expirePendingMoves(now time.Time) {
	type expiredMove struct {
		oldRel      string
		wdsToRemove []int32
		emitDelete  bool
	}
	var expired []expiredMove
	w.mu.Lock()
	fd := w.inotifyFD
	for cookie, pm := range w.pendingMoves {
		if now.Sub(pm.movedAt) >= linuxRenameCookieTTL {
			delete(w.pendingMoves, cookie)
			var wds []int32
			for wd := range pm.subWDs {
				if _, live := w.tree.wdToPath[wd]; !live {
					wds = append(wds, wd)
				}
			}
			_, replaced := w.tree.pathToWD[pm.oldRel]
			expired = append(expired, expiredMove{
				oldRel:      pm.oldRel,
				wdsToRemove: wds,
				emitDelete:  !replaced,
			})
		}
	}
	w.mu.Unlock()

	for _, item := range expired {
		if fd >= 0 {
			for _, wd := range item.wdsToRemove {
				_, _ = unix.InotifyRmWatch(fd, uint32(wd))
			}
		}
		if item.emitDelete {
			w.emitEvent(Event{
				LibraryID:    w.libraryID,
				ProviderType: w.providerType,
				RelPath:      item.oldRel,
				Op:           OpDelete,
				IsDir:        true,
			})
		}
	}
}

func (w *linuxWatcher) removeSubtreeWatches(prefix string) {
	w.mu.Lock()
	wds := w.tree.removeSubtree(prefix)
	fd := w.inotifyFD
	w.mu.Unlock()
	if fd < 0 {
		return
	}
	for _, wd := range wds {
		_, _ = unix.InotifyRmWatch(fd, uint32(wd))
	}
}

func (w *linuxWatcher) handleOverflow() {
	now := time.Now()
	w.mu.Lock()
	if !w.lastOverflow.IsZero() && now.Sub(w.lastOverflow) < OverflowMinInterval {
		w.mu.Unlock()
		return
	}
	w.lastOverflow = now
	w.mu.Unlock()

	w.logger.Warn("inotify event queue overflow; scheduling root fallback refresh", "library_id", w.libraryID)
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelWarn,
		Component:     "fswatch",
		Stage:         "watch_event",
		Action:        "overflow",
		Code:          "INOTIFY_Q_OVERFLOW",
		CorrelationID: w.libraryID,
		Detail:        "inotify event queue overflow; scheduled root fallback refresh",
	})
	if w.cb.OnOverflow != nil {
		w.cb.OnOverflow()
	}
}

func (w *linuxWatcher) emitEvent(ev Event) {
	if w.cb.OnEvent != nil {
		w.cb.OnEvent(ev)
	}
}
