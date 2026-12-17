package fswatch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

const (
	DefaultQuietWindow      = 2500 * time.Millisecond
	DefaultMaxWindow        = 12 * time.Second
	OneOneFiveQuietWindow   = 8 * time.Second
	OneOneFiveMaxWindow     = 25 * time.Second
	DefaultStabilityDelay   = 2500 * time.Millisecond
	DefaultStabilityMaxWait = 30 * time.Minute
	DefaultMaxBatchPaths    = 100
	OverflowMinInterval     = 60 * time.Second
)

var ErrWatchUnsupportedPlatform = errors.New("native filesystem watching is not supported on this platform")

// Op classifies a normalized filesystem change event fed into EventCoalescer.
type Op int

const (
	OpCreate Op = iota
	OpModify
	OpDelete
	OpRename
)

func (o Op) String() string {
	switch o {
	case OpCreate:
		return "create"
	case OpModify:
		return "modify"
	case OpDelete:
		return "delete"
	case OpRename:
		return "rename"
	default:
		return "unknown"
	}
}

// Event represents a single raw filesystem or remote push event for a physical library.
type Event struct {
	LibraryID    string
	ProviderType string // database.ProviderLocal, ProviderWebDAV, Provider115
	RelPath      string // library-relative slash path ("." for root)
	Op           Op
	IsDir        bool
	MaybeDir     bool // true when OS does not indicate file vs dir (e.g., Windows delete/rename-old)
}

// WatcherCallbacks receives normalized events and health notifications from an OS watcher.
type WatcherCallbacks struct {
	OnEvent    func(Event)
	OnOverflow func()
	OnError    func(err error)
}

// WatcherStats reports live diagnostics for a single OS watcher instance.
type WatcherStats struct {
	Active       bool   `json:"active"`
	Initializing bool   `json:"initializing"`
	WatchCount   int    `json:"watchCount"`
	WatchLimit   int    `json:"watchLimit,omitempty"`
	Degraded     bool   `json:"degraded"`
	LastError    string `json:"lastError,omitempty"`
}

// Watcher is implemented per operating system (Linux inotify, Windows ReadDirectoryChanges).
type Watcher interface {
	Start(ctx context.Context) error
	Close() error
	Stats() WatcherStats
}

// SinkFunc receives debounced, chunked (<= 100 paths) directory refreshes for a single library.
type SinkFunc func(ctx context.Context, libraryID string, relDirs []string, recursive bool)

// StabilityProbeFunc performs a zero-unpack check on a directory before flushing.
// Returning busy=true defers the directory by StabilityDelay (up to StabilityMaxWait)
// without counting as an error or consuming retries.
type StabilityProbeFunc func(ctx context.Context, libraryID, relDir string) (busy bool)

// CoalescerOptions configures timing windows and optional stability probing for EventCoalescer.
type CoalescerOptions struct {
	QuietWindow           time.Duration
	MaxWindow             time.Duration
	OneOneFiveQuietWindow time.Duration
	OneOneFiveMaxWindow   time.Duration
	StabilityDelay        time.Duration
	StabilityMaxWait      time.Duration
	MaxBatchPaths         int
	StabilityProbe        StabilityProbeFunc
	NowFunc               func() time.Time
}

var tempDownloadSuffixes = []string{
	".baiduyun.p.downloading",
	".syncthing.tmp",
	".crdownload",
	".downloading",
	".filepart",
	".part",
	".tmp",
	".!qb",
	".aria2",
}

// IsTempDownloadFile reports whether name ends with a known downloader/sync temporary suffix.
func IsTempDownloadFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, suffix := range tempDownloadSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

// IsIgnoredPath reports whether any path segment matches localfs.IsIgnoredSystemName
// (hidden dotfiles, @eaDir, @recycle, #recycle, $RECYCLE.BIN, __MACOSX, etc.).
func IsIgnoredPath(relPath string) bool {
	norm := strings.Trim(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"), "/")
	if norm == "" || norm == "." {
		return false
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if localfs.IsIgnoredSystemName(seg) {
			return true
		}
	}
	return false
}

// IsSupportedComicFile matches the comic archive formats indexed by scanner & ingest
// (.cbz, .zip, .cbr, .rar excluding multi-part secondary volumes, .pdf, .epub).
func IsSupportedComicFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	if strings.HasSuffix(lower, ".cbz") || strings.HasSuffix(lower, ".zip") ||
		strings.HasSuffix(lower, ".pdf") || strings.HasSuffix(lower, ".epub") {
		return true
	}
	if !strings.HasSuffix(lower, ".cbr") && !strings.HasSuffix(lower, ".rar") {
		return false
	}
	return !isSecondaryRARVolume(lower)
}

func isSecondaryRARVolume(name string) bool {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	idx := strings.LastIndex(stem, ".part")
	if idx < 0 {
		return false
	}
	numStr := strings.TrimPrefix(stem[idx:], ".part")
	if numStr == "" {
		return false
	}
	vol, err := strconv.Atoi(numStr)
	return err == nil && vol > 1
}

func normalizeRelPath(raw string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if s == "" || s == "." || s == "/" {
		return ".", true
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", false
		}
	}
	cleaned := strings.Trim(path.Clean("/"+s), "/")
	if cleaned == "" || cleaned == "." {
		return ".", true
	}
	return cleaned, true
}

func parentRelDir(relPath string) string {
	if relPath == "" || relPath == "." {
		return "."
	}
	dir := path.Dir(relPath)
	if dir == "" || dir == "." || dir == "/" {
		return "."
	}
	return strings.Trim(dir, "/")
}

// NormalizeEventTarget applies the unified 3A pre-filter rules shared across local fswatch,
// watch-agent, and cd2watch, returning the target directory and recursive flag (ok=false to drop).
func NormalizeEventTarget(ev Event) (relDir string, recursive bool, ok bool) {
	if strings.TrimSpace(ev.LibraryID) == "" {
		return "", false, false
	}
	rel, valid := normalizeRelPath(ev.RelPath)
	if !valid {
		return "", false, false
	}
	if IsIgnoredPath(rel) {
		return "", false, false
	}
	if rel == "." {
		return ".", ev.IsDir || ev.MaybeDir, true
	}
	base := path.Base(rel)
	if IsTempDownloadFile(base) {
		return "", false, false
	}
	if ev.IsDir {
		return rel, true, true
	}
	switch ev.Op {
	case OpCreate, OpModify:
		if !IsSupportedComicFile(base) {
			return "", false, false
		}
		return parentRelDir(rel), false, true
	case OpDelete, OpRename:
		// When OS does not distinguish deleted/renamed-away file vs directory (Windows),
		// fold known comic files to parent dir, and treat non-comic names as potential
		// directories so deleted series subtrees are cleaned up without scanning the root. INVARIANT(§2.6)
		if ev.MaybeDir && !IsSupportedComicFile(base) {
			return rel, true, true
		}
		return parentRelDir(rel), false, true
	default:
		return "", false, false
	}
}

type coalesceKey struct {
	libraryID string
	relDir    string
}

type coalesceDir struct {
	relDir             string
	recursive          bool
	firstSeen          time.Time
	stabilityHardLimit time.Time
}

type libraryWindow struct {
	libraryID    string
	providerType string
	dueAt        time.Time
	maxDeadline  time.Time
	dirs         map[string]*coalesceDir
}

type deferredItem struct {
	key          coalesceKey
	providerType string
	dir          *coalesceDir
	dueAt        time.Time
}

// EventCoalescer provides the unified 3A filtering, per-provider adaptive debouncing,
// active-write deferral, and bounded-batch (<= 100) dispatch pipeline shared by
// local fswatch, watch-agent, and cd2watch.
type EventCoalescer struct {
	sink                  SinkFunc
	quietWindow           time.Duration
	maxWindow             time.Duration
	oneOneFiveQuietWindow time.Duration
	oneOneFiveMaxWindow   time.Duration
	stabilityDelay        time.Duration
	stabilityMaxWait      time.Duration
	maxBatchPaths         int
	stabilityProbe        StabilityProbeFunc
	nowFn                 func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	notify chan struct{}
	wg     sync.WaitGroup
	stop   sync.Once

	mu       sync.Mutex
	windows  map[string]*libraryWindow
	deferred map[coalesceKey]*deferredItem
}

// NewEventCoalescer starts a background coalescing worker that flushes batches to sink.
func NewEventCoalescer(sink SinkFunc, opts CoalescerOptions) *EventCoalescer {
	if opts.QuietWindow <= 0 {
		opts.QuietWindow = DefaultQuietWindow
	}
	if opts.MaxWindow <= 0 {
		opts.MaxWindow = DefaultMaxWindow
	}
	if opts.MaxWindow < opts.QuietWindow {
		opts.MaxWindow = opts.QuietWindow
	}
	if opts.OneOneFiveQuietWindow <= 0 {
		opts.OneOneFiveQuietWindow = OneOneFiveQuietWindow
	}
	if opts.OneOneFiveMaxWindow <= 0 {
		opts.OneOneFiveMaxWindow = OneOneFiveMaxWindow
	}
	if opts.OneOneFiveMaxWindow < opts.OneOneFiveQuietWindow {
		opts.OneOneFiveMaxWindow = opts.OneOneFiveQuietWindow
	}
	if opts.StabilityDelay <= 0 {
		opts.StabilityDelay = DefaultStabilityDelay
	}
	if opts.StabilityMaxWait <= 0 {
		opts.StabilityMaxWait = DefaultStabilityMaxWait
	}
	if opts.MaxBatchPaths <= 0 {
		opts.MaxBatchPaths = DefaultMaxBatchPaths
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &EventCoalescer{
		sink:                  sink,
		quietWindow:           opts.QuietWindow,
		maxWindow:             opts.MaxWindow,
		oneOneFiveQuietWindow: opts.OneOneFiveQuietWindow,
		oneOneFiveMaxWindow:   opts.OneOneFiveMaxWindow,
		stabilityDelay:        opts.StabilityDelay,
		stabilityMaxWait:      opts.StabilityMaxWait,
		maxBatchPaths:         opts.MaxBatchPaths,
		stabilityProbe:        opts.StabilityProbe,
		nowFn:                 opts.NowFunc,
		ctx:                   ctx,
		cancel:                cancel,
		notify:                make(chan struct{}, 1),
		windows:               make(map[string]*libraryWindow),
		deferred:              make(map[coalesceKey]*deferredItem),
	}
	c.wg.Add(1)
	go c.run()
	return c
}

// Add filters and enqueues a raw event. Returns true if accepted, false if filtered out.
func (c *EventCoalescer) Add(ev Event) bool {
	if c == nil || c.ctx.Err() != nil {
		return false
	}
	relDir, recursive, ok := NormalizeEventTarget(ev)
	if !ok {
		return false
	}
	c.enqueueDir(strings.TrimSpace(ev.LibraryID), ev.ProviderType, relDir, recursive)
	return true
}

// AddOverflow schedules a root-level recursive refresh for a library after an OS queue overflow.
func (c *EventCoalescer) AddOverflow(libraryID, providerType string) {
	if c == nil || c.ctx.Err() != nil {
		return
	}
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" {
		return
	}
	c.enqueueDir(libraryID, providerType, ".", true)
}

// CancelLibrary removes all pending coalesced items for libraryID.
func (c *EventCoalescer) CancelLibrary(libraryID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.windows, libraryID)
	for k := range c.deferred {
		if k.libraryID == libraryID {
			delete(c.deferred, k)
		}
	}
	c.mu.Unlock()
}

// PendingCount returns the number of currently buffered directory items (useful for tests/diagnostics).
func (c *EventCoalescer) PendingCount() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	n := len(c.deferred)
	for _, w := range c.windows {
		n += len(w.dirs)
	}
	c.mu.Unlock()
	return n
}

// Close stops the coalescing worker and waits for it to exit.
func (c *EventCoalescer) Close() {
	if c == nil {
		return
	}
	c.stop.Do(func() {
		c.cancel()
		c.signal()
		c.wg.Wait()
	})
}

func (c *EventCoalescer) windowsForProvider(providerType string) (quiet, maxWin time.Duration) {
	if strings.EqualFold(strings.TrimSpace(providerType), database.Provider115) {
		return c.oneOneFiveQuietWindow, c.oneOneFiveMaxWindow
	}
	return c.quietWindow, c.maxWindow
}

func (c *EventCoalescer) enqueueDir(libraryID, providerType, relDir string, recursive bool) {
	now := c.nowFn()
	quietWin, maxWin := c.windowsForProvider(providerType)
	key := coalesceKey{libraryID: libraryID, relDir: relDir}

	c.mu.Lock()
	// If this directory is already being stability-deferred, keep its original firstSeen/hardLimit.
	if def, ok := c.deferred[key]; ok {
		def.dir.recursive = def.dir.recursive || recursive
		if def.providerType == "" {
			def.providerType = providerType
		}
		c.mu.Unlock()
		c.signal()
		return
	}
	win, ok := c.windows[libraryID]
	if !ok {
		win = &libraryWindow{
			libraryID:    libraryID,
			providerType: providerType,
			dueAt:        now.Add(quietWin),
			maxDeadline:  now.Add(maxWin),
			dirs:         make(map[string]*coalesceDir),
		}
		c.windows[libraryID] = win
	} else {
		if win.providerType == "" {
			win.providerType = providerType
		}
		nextDue := now.Add(quietWin)
		if nextDue.After(win.maxDeadline) {
			nextDue = win.maxDeadline
		}
		win.dueAt = nextDue
	}
	if existing, exists := win.dirs[relDir]; exists {
		existing.recursive = existing.recursive || recursive
	} else {
		win.dirs[relDir] = &coalesceDir{
			relDir:             relDir,
			recursive:          recursive,
			firstSeen:          now,
			stabilityHardLimit: now.Add(c.stabilityMaxWait),
		}
	}
	c.mu.Unlock()
	c.signal()
}

func (c *EventCoalescer) signal() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

type readyDir struct {
	libraryID    string
	providerType string
	dir          *coalesceDir
}

func (c *EventCoalescer) run() {
	defer c.wg.Done()
	for c.ctx.Err() == nil {
		ready, waitFor := c.popReadyOrNextWait()
		if len(ready) > 0 {
			c.flushItems(ready)
			continue
		}
		if waitFor < 0 {
			select {
			case <-c.ctx.Done():
				return
			case <-c.notify:
			}
			continue
		}
		timer := time.NewTimer(waitFor)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-c.notify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (c *EventCoalescer) popReadyOrNextWait() ([]readyDir, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.windows) == 0 && len(c.deferred) == 0 {
		return nil, -1
	}
	now := c.nowFn()
	var ready []readyDir
	var earliest time.Time

	for libID, win := range c.windows {
		if !win.dueAt.After(now) {
			for _, d := range win.dirs {
				ready = append(ready, readyDir{
					libraryID:    libID,
					providerType: win.providerType,
					dir:          d,
				})
			}
			delete(c.windows, libID)
		} else if earliest.IsZero() || win.dueAt.Before(earliest) {
			earliest = win.dueAt
		}
	}

	for k, def := range c.deferred {
		if !def.dueAt.After(now) {
			ready = append(ready, readyDir{
				libraryID:    k.libraryID,
				providerType: def.providerType,
				dir:          def.dir,
			})
			delete(c.deferred, k)
		} else if earliest.IsZero() || def.dueAt.Before(earliest) {
			earliest = def.dueAt
		}
	}

	if len(ready) > 0 {
		return ready, 0
	}
	wait := earliest.Sub(now)
	if wait < 0 {
		wait = 0
	}
	return nil, wait
}

func (c *EventCoalescer) flushItems(items []readyDir) {
	if c.ctx.Err() != nil {
		return
	}
	now := c.nowFn()
	var dispatch []readyDir
	var reDefer []*deferredItem

	for _, item := range items {
		if c.ctx.Err() != nil {
			return
		}
		if c.stabilityProbe != nil && now.Before(item.dir.stabilityHardLimit) {
			if c.stabilityProbe(c.ctx, item.libraryID, item.dir.relDir) {
				nextDue := c.nowFn().Add(c.stabilityDelay)
				if nextDue.After(item.dir.stabilityHardLimit) {
					nextDue = item.dir.stabilityHardLimit
				}
				reDefer = append(reDefer, &deferredItem{
					key:          coalesceKey{libraryID: item.libraryID, relDir: item.dir.relDir},
					providerType: item.providerType,
					dir:          item.dir,
					dueAt:        nextDue,
				})
				continue
			}
		}
		dispatch = append(dispatch, item)
	}

	if len(reDefer) > 0 {
		c.mu.Lock()
		for _, def := range reDefer {
			if existing, ok := c.deferred[def.key]; ok {
				existing.dir.recursive = existing.dir.recursive || def.dir.recursive
				if def.dir.firstSeen.Before(existing.dir.firstSeen) {
					existing.dir.firstSeen = def.dir.firstSeen
				}
				if def.dir.stabilityHardLimit.Before(existing.dir.stabilityHardLimit) {
					existing.dir.stabilityHardLimit = def.dir.stabilityHardLimit
				}
				if def.dueAt.After(existing.dueAt) {
					existing.dueAt = def.dueAt
				}
			} else {
				c.deferred[def.key] = def
			}
		}
		c.mu.Unlock()
		c.signal()
	}

	if len(dispatch) == 0 || c.sink == nil {
		return
	}

	type batchGroup struct {
		libraryID string
		recursive bool
	}
	grouped := make(map[batchGroup][]string)
	var groups []batchGroup
	for _, item := range dispatch {
		g := batchGroup{libraryID: item.libraryID, recursive: item.dir.recursive}
		if _, exists := grouped[g]; !exists {
			groups = append(groups, g)
		}
		grouped[g] = append(grouped[g], item.dir.relDir)
	}
	slices.SortFunc(groups, func(a, b batchGroup) int {
		if a.libraryID != b.libraryID {
			return strings.Compare(a.libraryID, b.libraryID)
		}
		if a.recursive == b.recursive {
			return 0
		}
		if !a.recursive {
			return -1
		}
		return 1
	})

	for _, g := range groups {
		dirs := grouped[g]
		slices.Sort(dirs)
		for start := 0; start < len(dirs); start += c.maxBatchPaths {
			if c.ctx.Err() != nil {
				return
			}
			end := min(start+c.maxBatchPaths, len(dirs))
			c.sink(c.ctx, g.libraryID, slices.Clone(dirs[start:end]), g.recursive)
		}
	}
}

type fileStatSnap struct {
	size    int64
	modTime time.Time
}

// LocalStabilityTracker inspects comic archive metadata via zero-unpack os.ReadDir/os.Stat
// to defer flushing while a comic file is 0 bytes or still actively growing on disk.
type LocalStabilityTracker struct {
	mu           sync.Mutex
	snaps        map[string]map[string]fileStatSnap // dirPath -> (fileName -> snap)
	quietRecency time.Duration
	nowFn        func() time.Time
}

// NewLocalStabilityTracker creates a zero-unpack local stability probe tracker.
func NewLocalStabilityTracker(quietRecency time.Duration, nowFn func() time.Time) *LocalStabilityTracker {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &LocalStabilityTracker{
		snaps:        make(map[string]map[string]fileStatSnap),
		quietRecency: quietRecency,
		nowFn:        nowFn,
	}
}

// ClearPrefix removes tracked snapshots whose paths fall under rootPath.
func (t *LocalStabilityTracker) ClearPrefix(rootPath string) {
	if t == nil || rootPath == "" {
		return
	}
	clean := filepath.Clean(rootPath)
	t.mu.Lock()
	for dir := range t.snaps {
		if dir == clean || strings.HasPrefix(dir, clean+string(filepath.Separator)) {
			delete(t.snaps, dir)
		}
	}
	t.mu.Unlock()
}

// ProbeDir returns true if any comic archive directly inside rootPath/relDir is currently
// 0 bytes, growing relative to the previous probe, or still being actively modified.
func (t *LocalStabilityTracker) ProbeDir(_ context.Context, rootPath, relDir string) bool {
	if t == nil || strings.TrimSpace(rootPath) == "" || localfs.IsDocumentRoot(rootPath) {
		return false
	}
	targetDir, err := localfs.ResolveSafePath(rootPath, relDir)
	if err != nil {
		return false
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			t.mu.Lock()
			delete(t.snaps, targetDir)
			t.mu.Unlock()
		}
		return false
	}

	now := t.nowFn()
	current := make(map[string]fileStatSnap)
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || localfs.IsIgnoredSystemName(name) || IsTempDownloadFile(name) || !IsSupportedComicFile(name) {
			continue
		}
		var info fs.FileInfo
		if de.Type().IsRegular() {
			info, err = de.Info()
		} else {
			info, err = os.Stat(filepath.Join(targetDir, name))
		}
		if err != nil || info == nil || info.IsDir() {
			continue
		}
		current[name] = fileStatSnap{
			size:    info.Size(),
			modTime: info.ModTime().UTC(),
		}
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if len(current) == 0 {
		delete(t.snaps, targetDir)
		return false
	}
	prevDir := t.snaps[targetDir]
	busy := false
	for name, cur := range current {
		if cur.size == 0 {
			busy = true
			continue
		}
		if prev, seen := prevDir[name]; seen {
			if cur.size != prev.size || !cur.modTime.Equal(prev.modTime) {
				busy = true
			}
		} else if t.quietRecency > 0 && now.Sub(cur.modTime) < t.quietRecency && cur.modTime.Before(now.Add(5*time.Second)) {
			busy = true
		}
	}
	t.snaps[targetDir] = current
	return busy
}
