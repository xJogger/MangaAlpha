package cache

// INVARIANT(§2.2, §2.7)

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"golang.org/x/sync/semaphore"
)

const (
	TypeRange   = "range"
	TypePage    = "page"
	TypePDFPage = "pdf-pages"
)

const (
	rangeWriteGrace       = 1500 * time.Millisecond
	accessTouchThrottle   = 5 * time.Minute
	accessTouchFlushDelay = 1 * time.Second
	accessTouchMaxPending = 4096
	accessTouchMaxTracked = 16384
	accessTouchBusyGrace  = 250 * time.Millisecond
)

type accessTouchKey struct {
	cacheType, key string
}

// TempFileForTest models the staged temp-file methods needed by deterministic disk fault tests.
type TempFileForTest interface {
	Name() string
	Chmod(os.FileMode) error
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

// DiskOpsForTest injects deterministic filesystem faults for cache write testing.
// In production, Manager.diskOps is always nil so put() runs direct *os.File calls
// with zero interface boxing, zero locks, and zero atomic checks.
type DiskOpsForTest struct {
	CreateTemp func(dir, pattern string) (TempFileForTest, error)
	Rename     func(oldpath, newpath string) error
	Remove     func(name string) error
}

type Manager struct {
	store   *database.Store
	root    string
	diskOps *DiskOpsForTest

	pageWrites   sync.Mutex
	rangeWrites  *semaphore.Weighted
	mu           sync.Mutex
	inflight     map[flightKey]*flight
	statsCleanup atomic.Uint64

	closeMu     sync.Mutex
	closed      bool
	closeCtx    context.Context
	closeCancel context.CancelFunc
	inflightWG  sync.WaitGroup

	touchMu            sync.Mutex
	touchLast          map[accessTouchKey]time.Time
	touchPending       map[accessTouchKey]string
	touchThrottle      time.Duration
	touchFlushDelay    time.Duration
	touchStop          chan struct{}
	touchClosed        bool
	touchWorkerRunning bool
	touchWG            sync.WaitGroup
}

type flightKey struct {
	cacheType, key string
	optional       bool
}

type flight struct {
	done    chan struct{}
	data    []byte
	hit     bool
	err     error
	lowPrio bool
	promote func()
}

func New(store *database.Store, root string) (*Manager, error) {
	return newManager(store, root, nil)
}

// NewWithDiskOpsForTest constructs a cache Manager with immutable disk-operation hooks
// for deterministic disk fault injection tests.
func NewWithDiskOpsForTest(store *database.Store, root string, ops *DiskOpsForTest) (*Manager, error) {
	return newManager(store, root, ops)
}

func newManager(store *database.Store, root string, ops *DiskOpsForTest) (*Manager, error) {
	for _, cacheType := range []string{TypeRange, TypePage, TypePDFPage} {
		if err := os.MkdirAll(filepath.Join(root, cacheType), 0o700); err != nil {
			return nil, err
		}
	}
	closeCtx, closeCancel := context.WithCancel(context.Background())
	return &Manager{
		store:           store,
		root:            root,
		diskOps:         ops,
		rangeWrites:     semaphore.NewWeighted(1),
		inflight:        make(map[flightKey]*flight),
		closeCtx:        closeCtx,
		closeCancel:     closeCancel,
		touchLast:       make(map[accessTouchKey]time.Time),
		touchPending:    make(map[accessTouchKey]string),
		touchThrottle:   accessTouchThrottle,
		touchFlushDelay: accessTouchFlushDelay,
		touchStop:       make(chan struct{}),
	}, nil
}

// Close cancels in-flight async range loads, stops background access-time batching,
// and waits for all cache goroutines to exit cleanly.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.closeMu.Lock()
	if !m.closed {
		m.closed = true
		if m.closeCancel != nil {
			m.closeCancel()
		}
	}
	m.closeMu.Unlock()
	m.inflightWG.Wait()

	m.touchMu.Lock()
	if !m.touchClosed {
		m.touchClosed = true
		if m.touchStop != nil {
			close(m.touchStop)
		}
	}
	m.touchMu.Unlock()
	m.touchWG.Wait()
	return nil
}

func (m *Manager) startRangeFlight() (context.Context, func(), bool) {
	m.closeMu.Lock()
	if m.closed {
		m.closeMu.Unlock()
		return nil, nil, false
	}
	if m.closeCtx == nil {
		m.closeCtx, m.closeCancel = context.WithCancel(context.Background())
	}
	closeCtx := m.closeCtx
	m.inflightWG.Add(1)
	m.closeMu.Unlock()
	return closeCtx, m.inflightWG.Done, true
}

func (m *Manager) GetOrLoad(
	ctx context.Context,
	cacheType, key string,
	maxBytes int64,
	loader func(context.Context) ([]byte, error),
) ([]byte, bool, error) {
	data, hit, joined, err := m.getOrLoad(ctx, cacheType, key, maxBytes, loader)
	if joined && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		// A background load can have a shorter lifetime than this caller.
		data, hit, _, err = m.getOrLoad(ctx, cacheType, key, maxBytes, loader)
	}
	return data, hit, err
}

func (m *Manager) getOrLoad(
	ctx context.Context,
	cacheType, key string,
	maxBytes int64,
	loader func(context.Context) ([]byte, error),
) (data []byte, hit, joined bool, err error) {
	if data, ok, err := m.Get(ctx, cacheType, key); err != nil || ok {
		return data, ok, false, err
	}
	flightKey := flightKey{cacheType, key, database.OptionalCacheWrites(ctx)}
	callerLow := netlimit.IsLowPriority(ctx)
	m.mu.Lock()
	if existing := m.inflight[flightKey]; existing != nil {
		needPromote := !callerLow && existing.lowPrio
		promoteFn := existing.promote
		m.mu.Unlock()
		if needPromote && promoteFn != nil {
			promoteFn()
		}
		select {
		case <-ctx.Done():
			return nil, false, true, ctx.Err()
		case <-existing.done:
			if err := ctx.Err(); err != nil {
				return nil, false, true, err
			}
			return existing.data, false, true, existing.err
		}
	}
	loadBaseCtx, loadCancel := context.WithCancel(ctx)
	loadCtx, promoteFn := netlimit.PropagatePriority(loadBaseCtx, ctx)
	current := &flight{
		done:    make(chan struct{}),
		lowPrio: callerLow,
		promote: promoteFn,
	}
	m.inflight[flightKey] = current
	m.mu.Unlock()

	load := func(runCtx, closeCtx context.Context) {
		defer loadCancel()
		// Another loader may have committed between the lookup and registration.
		data, hit, err := m.Get(runCtx, cacheType, key)
		if err == nil && !hit {
			data, err = loader(runCtx)
			if err == nil {
				writeCtx := runCtx
				if cacheType == TypeRange {
					var cancel context.CancelFunc
					writeCtx, cancel = context.WithTimeout(context.WithoutCancel(runCtx), rangeWriteGrace)
					if closeCtx != nil {
						stopWriteClose := context.AfterFunc(closeCtx, cancel)
						defer stopWriteClose()
					}
					defer cancel()
				}
				err = m.put(writeCtx, cacheType, key, data, maxBytes, true)
				if database.OptionalCacheWrites(runCtx) &&
					((cacheType == TypeRange && errors.Is(err, context.DeadlineExceeded)) || isOptionalDiskSpaceError(err)) {
					err = nil // The downloaded block/page can still be used by an active caller.
				}
			}
		}
		current.data, current.hit, current.err = data, hit, err
		m.mu.Lock()
		delete(m.inflight, flightKey)
		close(current.done)
		m.mu.Unlock()
	}
	if cacheType == TypeRange {
		closeCtx, doneRange, ok := m.startRangeFlight()
		if !ok {
			loadCancel()
			m.mu.Lock()
			current.err = context.Canceled
			if m.inflight[flightKey] == current {
				delete(m.inflight, flightKey)
			}
			close(current.done)
			m.mu.Unlock()
			return nil, false, false, context.Canceled
		}
		stopClose := context.AfterFunc(closeCtx, loadCancel)
		go func() {
			defer doneRange()
			defer stopClose()
			load(loadCtx, closeCtx)
		}()
		select {
		case <-ctx.Done():
			return nil, false, false, ctx.Err()
		case <-closeCtx.Done():
			return nil, false, false, context.Canceled
		case <-current.done:
			if err := ctx.Err(); err != nil {
				return nil, false, false, err
			}
		}
	} else {
		load(loadCtx, nil)
	}
	return current.data, current.hit, false, current.err
}

func (m *Manager) Get(ctx context.Context, cacheType, key string) ([]byte, bool, error) {
	return m.GetFresh(ctx, cacheType, key, 0)
}

// GetFresh returns a miss for a cache file older than maxAge. A zero age allows any entry.
func (m *Manager) GetFresh(ctx context.Context, cacheType, key string, maxAge time.Duration) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	path := m.path(cacheType, key)
	if maxAge > 0 {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if time.Since(info.ModTime()) > maxAge {
			return nil, false, nil
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	m.recordAccessTouch(cacheType, key)
	return data, true, nil
}

func (m *Manager) recordAccessTouch(cacheType, key string) {
	now := time.Now().UTC()
	tk := accessTouchKey{cacheType: cacheType, key: key}
	m.touchMu.Lock()
	if m.touchClosed {
		m.touchMu.Unlock()
		return
	}
	throttle := m.touchThrottle
	if throttle <= 0 {
		throttle = accessTouchThrottle
	}
	if last, ok := m.touchLast[tk]; ok && now.Sub(last) < throttle {
		m.touchMu.Unlock()
		return
	}
	if m.touchLast == nil {
		m.touchLast = make(map[accessTouchKey]time.Time)
	}
	if m.touchPending == nil {
		m.touchPending = make(map[accessTouchKey]string)
	}
	if m.touchStop == nil {
		m.touchStop = make(chan struct{})
	}
	if len(m.touchLast) >= accessTouchMaxTracked {
		for k, ts := range m.touchLast {
			if now.Sub(ts) >= throttle {
				delete(m.touchLast, k)
			}
		}
		if len(m.touchLast) >= accessTouchMaxTracked {
			clear(m.touchLast)
		}
	}
	m.touchLast[tk] = now
	if len(m.touchPending) < accessTouchMaxPending {
		m.touchPending[tk] = now.Format(time.RFC3339Nano)
	} else if _, exists := m.touchPending[tk]; exists {
		m.touchPending[tk] = now.Format(time.RFC3339Nano)
	}
	if !m.touchWorkerRunning {
		m.touchWorkerRunning = true
		m.touchWG.Add(1)
		go m.runAccessTouchWorker()
	}
	m.touchMu.Unlock()
}

func (m *Manager) markAccessTouched(cacheType, key string, at time.Time) {
	tk := accessTouchKey{cacheType: cacheType, key: key}
	m.touchMu.Lock()
	if m.touchLast != nil {
		m.touchLast[tk] = at
	}
	delete(m.touchPending, tk)
	m.touchMu.Unlock()
}

func (m *Manager) clearAccessTouchesForTypes(types []string) {
	m.touchMu.Lock()
	for _, ct := range types {
		for k := range m.touchPending {
			if k.cacheType == ct {
				delete(m.touchPending, k)
			}
		}
		for k := range m.touchLast {
			if k.cacheType == ct {
				delete(m.touchLast, k)
			}
		}
	}
	m.touchMu.Unlock()
}

func (m *Manager) runAccessTouchWorker() {
	defer m.touchWG.Done()
	for {
		delay := m.touchFlushDelay
		if delay <= 0 {
			delay = accessTouchFlushDelay
		}
		timer := time.NewTimer(delay)
		select {
		case <-m.touchStop:
			timer.Stop()
		case <-timer.C:
		}
		m.flushAccessTouches()
		m.touchMu.Lock()
		if m.touchClosed || len(m.touchPending) == 0 {
			m.touchWorkerRunning = false
			m.touchMu.Unlock()
			return
		}
		m.touchMu.Unlock()
	}
}

func (m *Manager) flushAccessTouches() {
	m.touchMu.Lock()
	if len(m.touchPending) == 0 {
		m.touchMu.Unlock()
		return
	}
	batch := m.touchPending
	m.touchPending = make(map[accessTouchKey]string)
	m.touchMu.Unlock()

	if m.store == nil || m.store.DB() == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), accessTouchBusyGrace)
	defer cancel()
	conn, release, err := rangeWriteConnection(writeCtx, m.store.DB())
	if err != nil {
		return
	}
	defer release()

	tx, err := conn.BeginTx(writeCtx, nil)
	if err != nil {
		return
	}
	committed := false
	defer func() {
		if !committed {
			if rbErr := tx.Rollback(); rbErr != nil {
				rbCtx, rbCancel := context.WithTimeout(context.Background(), time.Second)
				defer rbCancel()
				if _, execErr := conn.ExecContext(rbCtx, "ROLLBACK"); execErr != nil {
					_ = conn.Raw(func(any) error { return driver.ErrBadConn })
				}
			}
		}
	}()
	stmt, err := tx.PrepareContext(writeCtx, `
UPDATE cache_entries SET last_access_at=? WHERE cache_key=? AND cache_type=?`)
	if err != nil {
		return
	}
	defer stmt.Close()
	for tk, ts := range batch {
		if _, err := stmt.ExecContext(writeCtx, ts, tk.key, tk.cacheType); err != nil {
			return
		}
	}
	if err := tx.Commit(); err != nil {
		return
	}
	committed = true
}

const (
	sqliteErrFull        = 13  // SQLITE_FULL
	winErrHandleDiskFull = 39  // Windows ERROR_HANDLE_DISK_FULL
	winErrDiskFull       = 112 // Windows ERROR_DISK_FULL
)

func isOptionalDiskSpaceError(err error) bool {
	return isOptionalDiskSpaceErrorForOS(err, runtime.GOOS)
}

func isOptionalDiskSpaceErrorForOS(err error, goos string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || database.IsDiskFullError(err) {
		return true
	}
	var coded interface{ Code() int }
	if errors.As(err, &coded) && coded.Code()&0xff == sqliteErrFull {
		return true
	}
	if goos == "windows" {
		if errors.Is(err, syscall.Errno(winErrDiskFull)) || errors.Is(err, syscall.Errno(winErrHandleDiskFull)) {
			return true
		}
	}
	return false
}

func writeAndCloseTempFile[F TempFileForTest](temp F, data []byte, remove func(string) error) (string, error) {
	tempName := temp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = remove(tempName)
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return "", err
	}
	if n, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return "", err
	} else if n != len(data) {
		_ = temp.Close()
		return "", io.ErrShortWrite
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return "", err
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tempName, nil
}

func (m *Manager) stageTempFile(dir string, data []byte, remove func(string) error) (string, error) {
	if m.diskOps != nil && m.diskOps.CreateTemp != nil {
		temp, err := m.diskOps.CreateTemp(dir, ".cache-*")
		if err != nil {
			return "", err
		}
		return writeAndCloseTempFile(temp, data, remove)
	}
	temp, err := os.CreateTemp(dir, ".cache-*")
	if err != nil {
		return "", err
	}
	return writeAndCloseTempFile(temp, data, os.Remove)
}

func (m *Manager) Put(ctx context.Context, cacheType, key string, data []byte, maxBytes int64) error {
	return m.put(ctx, cacheType, key, data, maxBytes, false)
}

func (m *Manager) put(ctx context.Context, cacheType, key string, data []byte, maxBytes int64, fromLoad bool) error {
	if cacheType == TypePage || cacheType == TypePDFPage {
		m.pageWrites.Lock()
		defer m.pageWrites.Unlock()
	}
	path := m.path(cacheType, key)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	removeFn := os.Remove
	renameFn := os.Rename
	if m.diskOps != nil {
		if m.diskOps.Remove != nil {
			removeFn = m.diskOps.Remove
		}
		if m.diskOps.Rename != nil {
			renameFn = m.diskOps.Rename
		}
	}
	tempName, err := m.stageTempFile(dir, data, removeFn)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = removeFn(tempName)
		}
	}()
	if cacheType == TypeRange {
		if err := m.rangeWrites.Acquire(ctx, 1); err != nil {
			return err
		}
		defer m.rangeWrites.Release(1)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if fromLoad {
		// Strict and best-effort (WithOptionalCacheWrites) loads do not share a singleflight key.
		// Keep an entry published by the other load even if this caller cannot write to SQLite.
		if _, err := os.Stat(path); err == nil {
			return nil
		}
	}
	var db cacheQueries = m.store.DB()
	_, hasDeadline := ctx.Deadline()
	if (fromLoad && cacheType == TypeRange) || (hasDeadline && database.OptionalCacheWrites(ctx)) {
		conn, release, err := rangeWriteConnection(ctx, m.store.DB())
		if err != nil {
			if fromLoad {
				return database.OptionalCacheWriteError(ctx, "prepare "+cacheType+" cache write", err)
			}
			return err
		}
		defer release()
		db = conn
	}
	prevInfo, prevErr := os.Stat(path)
	existedSameSize := prevErr == nil && prevInfo.Size() == int64(len(data))
	if err := renameFn(tempName, path); err != nil {
		return err
	}
	renamed = true
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	_, err = db.ExecContext(ctx, `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(cache_key) DO UPDATE SET
 cache_type=excluded.cache_type,path=excluded.path,size=excluded.size,last_access_at=excluded.last_access_at`,
		key, cacheType, path, len(data), now, now)
	if err != nil {
		if !existedSameSize {
			_ = m.remove(cacheType, key)
		}
		if fromLoad {
			return database.OptionalCacheWriteError(ctx, "upsert "+cacheType+" cache entry", err)
		}
		return err
	}
	m.markAccessTouched(cacheType, key, nowTime)
	err = m.enforceLimit(ctx, db, cacheType, maxBytes)
	if fromLoad {
		return database.OptionalCacheWriteError(ctx, "enforce "+cacheType+" cache limit", err)
	}
	return err
}

func (m *Manager) Clear(ctx context.Context, cacheType string) error {
	defer m.statsCleanup.Add(1)
	types := []string{cacheType}
	if cacheType == "" || cacheType == "all" {
		types = []string{TypeRange, TypePage, TypePDFPage}
	} else if cacheType == TypePage {
		types = []string{TypePage, TypePDFPage}
	}
	if cacheType != TypeRange {
		m.pageWrites.Lock()
		defer m.pageWrites.Unlock()
	}
	if cacheType == TypeRange || cacheType == "" || cacheType == "all" {
		if err := m.rangeWrites.Acquire(ctx, 1); err != nil {
			return err
		}
		defer m.rangeWrites.Release(1)
	}
	for _, item := range types {
		if item != TypeRange && item != TypePage && item != TypePDFPage {
			return fmt.Errorf("unknown cache type %q", item)
		}
		if err := os.RemoveAll(filepath.Join(m.root, item)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(m.root, item), 0o700); err != nil {
			return err
		}
		if err := m.store.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `DELETE FROM cache_entries WHERE cache_type=?`, item); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx,
				`UPDATE cache_stats_rollup SET file_count=0,total_bytes=0 WHERE cache_type=?`, item)
			return err
		}); err != nil {
			return err
		}
	}
	m.clearAccessTouchesForTypes(types)
	return nil
}

// StatsCleanupRevision changes when a cleanup may have removed cached files.
func (m *Manager) StatsCleanupRevision() uint64 {
	return m.statsCleanup.Load()
}

func (m *Manager) Stats(ctx context.Context) ([]database.CacheStats, error) {
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT cache_type,file_count,total_bytes FROM cache_stats_rollup`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stats := map[string]database.CacheStats{
		TypeRange: {Type: TypeRange},
		TypePage:  {Type: TypePage},
	}
	for rows.Next() {
		var item database.CacheStats
		if err := rows.Scan(&item.Type, &item.Files, &item.Bytes); err != nil {
			return nil, err
		}
		if item.Type == TypePDFPage {
			item.Type = TypePage
		}
		aggregate := stats[item.Type]
		aggregate.Files += item.Files
		aggregate.Bytes += item.Bytes
		stats[item.Type] = aggregate
	}
	return []database.CacheStats{stats[TypeRange], stats[TypePage]}, rows.Err()
}

func (m *Manager) EnforceLimit(ctx context.Context, cacheType string, maxBytes int64) error {
	switch cacheType {
	case TypePage, TypePDFPage:
		m.pageWrites.Lock()
		defer m.pageWrites.Unlock()
	case TypeRange:
		if err := m.rangeWrites.Acquire(ctx, 1); err != nil {
			return err
		}
		defer m.rangeWrites.Release(1)
	default:
		return fmt.Errorf("unknown cache type %q", cacheType)
	}
	defer m.statsCleanup.Add(1)
	return m.enforceLimit(ctx, m.store.DB(), cacheType, maxBytes)
}

// DeleteBookPages removes cached decrypted/decompressed page entries belonging to
// the specified book IDs (matching cache_key prefix "<bookID>:").
func (m *Manager) DeleteBookPages(ctx context.Context, bookIDs []string) error {
	if m == nil || len(bookIDs) == 0 {
		return nil
	}
	m.pageWrites.Lock()
	defer m.pageWrites.Unlock()
	defer m.statsCleanup.Add(1)
	seen := make(map[string]bool, len(bookIDs))
	for _, bookID := range bookIDs {
		if bookID == "" || seen[bookID] {
			continue
		}
		seen[bookID] = true
		prefix := bookID + ":"
		type item struct{ key, cacheType string }
		var victims []item
		if err := func() error {
			rows, err := m.store.DB().QueryContext(ctx, `
SELECT cache_key, cache_type FROM cache_entries
WHERE cache_type IN (?,?) AND cache_key >= ? AND cache_key < ?`,
				TypePage, TypePDFPage, prefix, bookID+";")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var v item
				if err := rows.Scan(&v.key, &v.cacheType); err != nil {
					return err
				}
				victims = append(victims, v)
			}
			return rows.Err()
		}(); err != nil {
			return err
		}
		for _, v := range victims {
			if err := m.remove(v.cacheType, v.key); err != nil {
				return err
			}
			if _, err := m.store.DB().ExecContext(ctx,
				`DELETE FROM cache_entries WHERE cache_key=? AND cache_type IN (?,?)`, v.key, TypePage, TypePDFPage); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *Manager) path(cacheType, key string) string {
	return filepath.Join(m.root, entryPath(cacheType, key))
}

func entryPath(cacheType, key string) string {
	sum := sha256.Sum256([]byte(cacheType + "\x00" + key))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(cacheType, name[:2], name[2:]+".cache")
}

// Remove only the derived entry within this cache root via os.OpenRoot, regardless of the path in SQLite.
func (m *Manager) remove(cacheType, key string) error {
	switch cacheType {
	case TypeRange, TypePage, TypePDFPage:
	default:
		return fmt.Errorf("unknown cache type %q", cacheType)
	}
	root, err := os.OpenRoot(m.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Remove(entryPath(cacheType, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

type cacheQueries interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// SQLite's native busy handler can outlast the Go context deadline. Cap PRAGMA busy_timeout
// on this connection to the remaining deadline for detached/optional writes, then restore the pool setting.
func rangeWriteConnection(ctx context.Context, db *sql.DB) (*sql.Conn, func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	var previous int64
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&previous); err != nil {
		conn.Close()
		return nil, nil, err
	}
	deadline, _ := ctx.Deadline()
	busyMillis := min(previous, max(0, time.Until(deadline).Milliseconds()))
	if busyMillis == previous {
		return conn, func() { conn.Close() }, nil
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", busyMillis)); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		conn.Close()
		return nil, nil, err
	}
	return conn, func() {
		defer conn.Close()
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout=%d", previous)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}, nil
}

func (m *Manager) enforceLimit(ctx context.Context, db cacheQueries, cacheType string, maxBytes int64) error {
	if maxBytes <= 0 {
		return nil
	}
	other := cacheType
	switch cacheType {
	case TypePage:
		other = TypePDFPage
	case TypePDFPage:
		other = TypePage
	}
	var total int64
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce(sum(total_bytes),0) FROM cache_stats_rollup WHERE cache_type IN (?,?)`, cacheType, other).Scan(&total); err != nil {
		return err
	}
	if total <= maxBytes {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT cache_key,cache_type,size FROM cache_entries
WHERE cache_type IN (?,?) ORDER BY last_access_at ASC`, cacheType, other)
	if err != nil {
		return err
	}
	defer rows.Close()
	type victim struct {
		key, cacheType string
		size           int64
	}
	var victims []victim
	for rows.Next() && total > maxBytes {
		var item victim
		if err := rows.Scan(&item.key, &item.cacheType, &item.size); err != nil {
			return err
		}
		victims = append(victims, item)
		total -= item.size
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range victims {
		if err := m.remove(item.cacheType, item.key); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx,
			`DELETE FROM cache_entries WHERE cache_key=? AND cache_type IN (?,?)`, item.key, cacheType, other); err != nil {
			return fmt.Errorf("evict cache entry: %w", err)
		}
	}
	return nil
}
