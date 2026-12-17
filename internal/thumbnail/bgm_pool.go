package thumbnail

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	defaultBgmConcurrency = 10
	defaultBgmMaxQueue    = 64
)

var (
	legacyBangumiCoverPattern    = regexp.MustCompile(`^bgm_[0-9]+\.jpg(\.public)?$`)
	canonicalBangumiCoverPattern = regexp.MustCompile(`^bgm_[0-9]+\.jpg$`)

	legacyMigrationDelay   = 3 * time.Second
	legacyMigrateBatchSize = 32
	legacyMigrateYield     = 15 * time.Millisecond
)

type coverWarmProbeKey struct{}
type thumbnailDeferKey struct{}

// WithThumbnailDefer records whether the HTTP caller opted into fast 503
// warming responses (?defer=1) vs expecting an immediate image or placeholder.
func WithThumbnailDefer(ctx context.Context, deferEnabled bool) context.Context {
	return context.WithValue(ctx, thumbnailDeferKey{}, deferEnabled)
}

func thumbnailDeferFromContext(ctx context.Context) (enabled bool, set bool) {
	enabled, set = ctx.Value(thumbnailDeferKey{}).(bool)
	return enabled, set
}

type coverWarmProbe struct {
	queued     chan struct{}
	localDisk  chan struct{}
	aborted    chan struct{}
	queuedOnce sync.Once
	localOnce  sync.Once
	abortOnce  sync.Once

	mu          sync.Mutex
	abortCalled bool
	onAbort     func()
	onAbortGen  uint64
}

func newCoverWarmProbe() *coverWarmProbe {
	return &coverWarmProbe{
		queued:    make(chan struct{}),
		localDisk: make(chan struct{}),
		aborted:   make(chan struct{}),
	}
}

func withCoverWarmProbe(ctx context.Context, probe *coverWarmProbe) context.Context {
	if probe == nil {
		return ctx
	}
	return context.WithValue(ctx, coverWarmProbeKey{}, probe)
}

func coverWarmProbeFromContext(ctx context.Context) *coverWarmProbe {
	probe, _ := ctx.Value(coverWarmProbeKey{}).(*coverWarmProbe)
	return probe
}

func (p *coverWarmProbe) markQueued() {
	if p == nil {
		return
	}
	p.queuedOnce.Do(func() { close(p.queued) })
}

func (p *coverWarmProbe) markLocalDisk() {
	if p == nil {
		return
	}
	p.localOnce.Do(func() { close(p.localDisk) })
}

// setOnAbort registers a callback invoked synchronously when abort() fires,
// after releasing p.mu to avoid lock nesting with bgmSlotPool.mu.
// If abort() already ran, fn is invoked immediately outside p.mu.
func (p *coverWarmProbe) setOnAbort(fn func()) func() {
	if p == nil || fn == nil {
		return func() {}
	}
	p.mu.Lock()
	if p.abortCalled {
		p.mu.Unlock()
		fn()
		return func() {}
	}
	p.onAbortGen++
	gen := p.onAbortGen
	p.onAbort = fn
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		if p.onAbortGen == gen {
			p.onAbort = nil
		}
		p.mu.Unlock()
	}
}

func (p *coverWarmProbe) abort() {
	if p == nil {
		return
	}
	p.abortOnce.Do(func() {
		p.mu.Lock()
		p.abortCalled = true
		fn := p.onAbort
		p.onAbort = nil
		p.mu.Unlock()
		if fn != nil {
			fn()
		}
		close(p.aborted)
	})
}

func (p *coverWarmProbe) abortedChan() <-chan struct{} {
	if p == nil {
		return nil
	}
	return p.aborted
}

type bgmWaiter struct {
	flightKey string
	granted   chan struct{}
	canceled  chan struct{}
	done      bool
}

// bgmSlotPool bounds concurrent Bangumi cover downloads with a LIFO wait stack
// so rapidly scrolled viewport covers jump ahead of scrolled-past requests, and
// queued requests whose callers all disconnect cancel immediately without
// consuming a download slot or polluting the negative cache.
type bgmSlotPool struct {
	mu       sync.Mutex
	capacity int
	maxQueue int
	inUse    int
	waiters  []*bgmWaiter
	byKey    map[string]*bgmWaiter
	callers  map[string]int
	probes   map[string][]*coverWarmProbe
}

func newBgmSlotPool(capacity, maxQueue int) *bgmSlotPool {
	if capacity <= 0 {
		capacity = defaultBgmConcurrency
	}
	if maxQueue <= 0 {
		maxQueue = defaultBgmMaxQueue
	}
	return &bgmSlotPool{
		capacity: capacity,
		maxQueue: maxQueue,
		byKey:    make(map[string]*bgmWaiter),
		callers:  make(map[string]int),
		probes:   make(map[string][]*coverWarmProbe),
	}
}

func (p *bgmSlotPool) enter(flightKey string, probe *coverWarmProbe) {
	var markQueued bool
	p.mu.Lock()
	p.callers[flightKey]++
	if w, ok := p.byKey[flightKey]; ok && !w.done {
		// Bump re-requested/retried viewport cover to the top of the LIFO stack.
		if idx := slices.Index(p.waiters, w); idx >= 0 && idx < len(p.waiters)-1 {
			p.waiters = slices.Delete(p.waiters, idx, idx+1)
			p.waiters = append(p.waiters, w)
		}
		markQueued = true
	} else if probe != nil {
		p.probes[flightKey] = append(p.probes[flightKey], probe)
	}
	p.mu.Unlock()
	if markQueued {
		probe.markQueued()
	}
}

func (p *bgmSlotPool) leave(flightKey string) {
	p.mu.Lock()
	if p.callers[flightKey] <= 1 {
		delete(p.callers, flightKey)
		delete(p.probes, flightKey)
		if w, ok := p.byKey[flightKey]; ok {
			p.cancelWaiterLocked(w)
		}
	} else {
		p.callers[flightKey]--
	}
	p.mu.Unlock()
}

func (p *bgmSlotPool) acquire(ctx context.Context, flightKey string) (func(), error) {
	var notify []*coverWarmProbe
	p.mu.Lock()
	if p.callers[flightKey] <= 0 {
		delete(p.probes, flightKey)
		p.mu.Unlock()
		return nil, context.Canceled
	}
	if p.inUse < p.capacity {
		p.inUse++
		delete(p.probes, flightKey)
		p.mu.Unlock()
		return p.release, nil
	}
	w := &bgmWaiter{
		flightKey: flightKey,
		granted:   make(chan struct{}),
		canceled:  make(chan struct{}),
	}
	p.waiters = append(p.waiters, w)
	p.byKey[flightKey] = w
	notify = p.probes[flightKey]
	delete(p.probes, flightKey)
	for len(p.waiters) > p.maxQueue {
		p.cancelWaiterLocked(p.waiters[0])
	}
	p.mu.Unlock()

	for _, probe := range notify {
		probe.markQueued()
	}

	select {
	case <-w.granted:
		return p.release, nil
	case <-w.canceled:
		return nil, context.Canceled
	case <-ctx.Done():
		p.mu.Lock()
		if w.done {
			select {
			case <-w.granted:
				p.mu.Unlock()
				p.release()
				return nil, ctx.Err()
			default:
				p.mu.Unlock()
				return nil, ctx.Err()
			}
		}
		p.cancelWaiterLocked(w)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *bgmSlotPool) release() {
	p.mu.Lock()
	for len(p.waiters) > 0 {
		last := len(p.waiters) - 1
		w := p.waiters[last]
		p.waiters = p.waiters[:last]
		if p.byKey[w.flightKey] == w {
			delete(p.byKey, w.flightKey)
		}
		if w.done {
			continue
		}
		w.done = true
		close(w.granted)
		p.mu.Unlock()
		return
	}
	if p.inUse > 0 {
		p.inUse--
	}
	p.mu.Unlock()
}

func (p *bgmSlotPool) cancelWaiterLocked(w *bgmWaiter) {
	if w.done {
		return
	}
	w.done = true
	if idx := slices.Index(p.waiters, w); idx >= 0 {
		p.waiters = slices.Delete(p.waiters, idx, idx+1)
	}
	if p.byKey[w.flightKey] == w {
		delete(p.byKey, w.flightKey)
	}
	close(w.canceled)
}

func writeTempCacheFile(dir, pattern string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	temp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	tempName := temp.Name()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		_ = os.Remove(tempName)
		return "", err
	}
	if len(data) > 0 {
		if _, err := temp.Write(data); err != nil {
			_ = temp.Close()
			_ = os.Remove(tempName)
			return "", err
		}
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return "", err
	}
	return tempName, nil
}

func (s *Service) migrateLegacyBangumiCovers(ctx context.Context) {
	defer close(s.migrateDone)
	if s.legacyBgmDir == "" || filepath.Clean(s.legacyBgmDir) == filepath.Clean(s.bgmDir) {
		return
	}
	if legacyMigrationDelay > 0 {
		timer := time.NewTimer(legacyMigrationDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return
	}
	entries, err := os.ReadDir(s.legacyBgmDir)
	if err != nil {
		return
	}
	type legacyPair struct {
		hasJPG    bool
		hasPublic bool
	}
	pairs := make(map[string]*legacyPair)
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		if !legacyBangumiCoverPattern.MatchString(name) {
			continue
		}
		base := strings.TrimSuffix(name, ".public")
		pair := pairs[base]
		if pair == nil {
			pair = &legacyPair{}
			pairs[base] = pair
		}
		if strings.HasSuffix(name, ".public") {
			pair.hasPublic = true
		} else {
			pair.hasJPG = true
		}
	}
	if len(pairs) == 0 {
		return
	}
	processed := 0
	for base, pair := range pairs {
		if ctx.Err() != nil {
			return
		}
		s.migrateOneLegacyBangumiCover(base, pair.hasJPG, pair.hasPublic)
		processed++
		if legacyMigrateBatchSize > 0 && processed%legacyMigrateBatchSize == 0 && legacyMigrateYield > 0 {
			timer := time.NewTimer(legacyMigrateYield)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (s *Service) migrateOneLegacyBangumiCover(base string, hasJPG, hasPublic bool) {
	srcJPG := filepath.Join(s.legacyBgmDir, base)
	srcPub := srcJPG + ".public"
	dstJPG := filepath.Join(s.bgmDir, base)
	dstPub := dstJPG + ".public"

	// Fast pre-check outside s.bgmMu so already-migrated files and orphan markers never stall readers. INVARIANT(§2.7)
	if _, dstErr := os.Stat(dstJPG); dstErr == nil {
		if hasJPG {
			_ = os.Remove(srcJPG)
		}
		if hasPublic {
			_ = os.Remove(srcPub)
		}
		return
	} else if !errors.Is(dstErr, fs.ErrNotExist) {
		return
	}
	if !hasJPG {
		// Orphan .public marker without .jpg in legacy directory: clean up without creating dangling target marker.
		if hasPublic {
			_ = os.Remove(srcPub)
		}
		return
	}

	s.bgmMu.Lock()
	_, dstErr := os.Stat(dstJPG)
	if dstErr == nil {
		s.bgmMu.Unlock()
		_ = os.Remove(srcJPG)
		if hasPublic {
			_ = os.Remove(srcPub)
		}
		return
	}
	if !errors.Is(dstErr, fs.ErrNotExist) {
		s.bgmMu.Unlock()
		return
	}
	if err := os.Rename(srcJPG, dstJPG); err == nil {
		if s.bgmStatsLoaded {
			if _, exists := s.bgmStatsSizes[base]; !exists {
				if info, statErr := os.Stat(dstJPG); statErr == nil {
					s.recordBangumiCoverLocked(base, info.Size())
				}
			}
		}
		if hasPublic {
			if pubErr := os.Rename(srcPub, dstPub); pubErr == nil {
				s.bgmMu.Unlock()
				return
			}
			clearEpoch := s.bgmClearEpoch
			s.bgmMu.Unlock()
			if tmpPub, tErr := writeTempCacheFile(s.bgmDir, ".bgm-pub-*", nil); tErr == nil {
				s.bgmMu.Lock()
				if s.bgmClearEpoch == clearEpoch {
					if _, err := os.Stat(dstJPG); err == nil && os.Rename(tmpPub, dstPub) == nil {
						tmpPub = ""
					}
				}
				s.bgmMu.Unlock()
				if tmpPub != "" {
					_ = os.Remove(tmpPub)
				}
				_ = os.Remove(srcPub)
			}
			return
		}
		_ = os.Remove(dstPub)
		s.bgmMu.Unlock()
		return
	}
	clearEpoch := s.bgmClearEpoch
	s.bgmMu.Unlock()

	// Cross-device fallback: copy into destination temp files outside lock, then atomically swap under lock.
	raw, err := os.ReadFile(srcJPG)
	if err != nil {
		return
	}
	tmpCover, err := writeTempCacheFile(s.bgmDir, ".bgm-mig-*", raw)
	if err != nil {
		return
	}
	defer os.Remove(tmpCover)
	var tmpPub string
	if hasPublic {
		tmpPub, err = writeTempCacheFile(s.bgmDir, ".bgm-mig-pub-*", nil)
		if err != nil {
			return
		}
		defer os.Remove(tmpPub)
	}
	s.bgmMu.Lock()
	if s.bgmClearEpoch != clearEpoch {
		s.bgmMu.Unlock()
		return
	}
	if _, err := os.Stat(dstJPG); err == nil {
		s.bgmMu.Unlock()
		_ = os.Remove(srcJPG)
		if hasPublic {
			_ = os.Remove(srcPub)
		}
		return
	}
	if err := os.Rename(tmpCover, dstJPG); err != nil {
		s.bgmMu.Unlock()
		return
	}
	if s.bgmStatsLoaded {
		s.recordBangumiCoverLocked(base, int64(len(raw)))
	}
	if hasPublic {
		if err := os.Rename(tmpPub, dstPub); err != nil {
			_ = os.Remove(dstJPG)
			s.bgmMu.Unlock()
			return
		}
	} else {
		_ = os.Remove(dstPub)
	}
	s.bgmMu.Unlock()

	_ = os.Remove(srcJPG)
	if hasPublic {
		_ = os.Remove(srcPub)
	}
}

func detectImageMediaType(raw []byte) string {
	if len(raw) >= 8 && string(raw[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png"
	}
	if len(raw) >= 6 && (string(raw[:6]) == "GIF87a" || string(raw[:6]) == "GIF89a") {
		return "image/gif"
	}
	if len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
		return "image/webp"
	}
	return "image/jpeg"
}
