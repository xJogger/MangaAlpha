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

	pageWrites   *semaphore.Weighted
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
		pageWrites:      semaphore.NewWeighted(1),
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
	for {
		data, hit, joined, err := m.getOrLoad(ctx, cacheType, key, maxBytes, loader)
		if !joined || ctx.Err() != nil || (!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)) {
			return data, hit, err
		}
		// A background load can have a shorter lifetime than this caller; retry until
		// we either own the flight or our own context is canceled.
	}
}

func (m *Manager) persistLoadedEntry(
	runCtx, closeCtx context.Context,
	cacheType, key string,
	data []byte,
	maxBytes int64,
) error {
	writeCtx := runCtx
	if cacheType == TypeRange {
		var cancel context.CancelFunc
		writeCtx, cancel = context.WithTimeout(context.WithoutCancel(runCtx), rangeWriteGrace)
		if closeCtx != nil {
			stopWriteClose := context.AfterFunc(closeCtx, cancel)
			defer stopWriteClose()
		}
		defer cancel()
	} else if database.OptionalCacheWrites(runCtx) {
		var cancel context.CancelFunc
		writeCtx, cancel = context.WithTimeout(runCtx, accessTouchBusyGrace)
		defer cancel()
	}
	err := m.put(writeCtx, cacheType, key, data, maxBytes, true)
	if !database.OptionalCacheWrites(runCtx) {
		return err
	}
	if isOptionalDiskSpaceError(err) || ((cacheType == TypeRange || runCtx.Err() == nil) && errors.Is(err, context.DeadlineExceeded)) {
		return nil // The downloaded block/page can still be used by an active caller.
	}
	return err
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
				err = m.persistLoadedEntry(runCtx, closeCtx, cacheType, key, data, maxBytes)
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

func (m *Manager) acquireWriteSlot(ctx context.Context, cacheType string) (func(), error) {
	switch cacheType {
	case TypePage, TypePDFPage:
		if err := m.pageWrites.Acquire(ctx, 1); err != nil {
			return nil, err
		}
		return func() { m.pageWrites.Release(1) }, nil
	case TypeRange:
		if err := m.rangeWrites.Acquire(ctx, 1); err != nil {
			return nil, err
		}
		return func() { m.rangeWrites.Release(1) }, nil
	default:
		return nil, fmt.Errorf("unknown cache type %q", cacheType)
	}
}

func rollbackCacheTx(conn *sql.Conn, tx *sql.Tx) {
	if tx != nil {
		if err := tx.Rollback(); err == nil {
			return
		}
	}
	if conn == nil {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := conn.ExecContext(rbCtx, "ROLLBACK"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}

const upsertCacheEntrySQL = `
INSERT INTO cache_entries(cache_key,cache_type,path,size,last_access_at,created_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(cache_key) DO UPDATE SET
 cache_type=excluded.cache_type,path=excluded.path,size=excluded.size,last_access_at=excluded.last_access_at`

func (m *Manager) commitDifferentSizeOverwrite(
	ctx context.Context,
	pinnedConn *sql.Conn,
	cacheType, key, path, tempName string,
	size int,
	now string,
	renameFn func(string, string) error,
) (bool, error) {
	conn := pinnedConn
	if conn == nil {
		var err error
		conn, err = m.store.DB().Conn(ctx)
		if err != nil {
			return false, err
		}
		defer conn.Close()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	committed := false
	defer func() {
		if !committed {
			rollbackCacheTx(conn, tx)
		}
	}()
	if _, err := tx.ExecContext(ctx, upsertCacheEntrySQL, key, cacheType, path, size, now, now); err != nil {
		return false, err
	}
	if err := renameFn(tempName, path); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return true, err
	}
	committed = true
	return true, nil
}

func (m *Manager) diskFileOps() (func(string) error, func(string, string) error) {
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
	return removeFn, renameFn
}

func wrapOptionalPutErr(ctx context.Context, fromLoad bool, op string, err error) error {
	if fromLoad {
		return database.OptionalCacheWriteError(ctx, op, err)
	}
	return err
}

func (m *Manager) commitCacheEntry(
	ctx, writeCtx context.Context,
	db cacheQueries,
	pinnedConn *sql.Conn,
	cacheType, key, path, tempName string,
	size int,
	now string,
	fromLoad bool,
	renameFn func(string, string) error,
) (bool, error) {
	prevInfo, prevErr := os.Stat(path)
	existedSamePath := prevErr == nil
	existedSameSize := existedSamePath && prevInfo.Size() == int64(size)
	if existedSamePath && !existedSameSize {
		// Different-size overwrite: acquire the SQLite write lock and update metadata before
		// replacing the on-disk file so SQLITE_BUSY or rename errors leave both intact.
		didRename, err := m.commitDifferentSizeOverwrite(writeCtx, pinnedConn, cacheType, key, path, tempName, size, now, renameFn)
		return didRename, wrapOptionalPutErr(ctx, fromLoad, "upsert "+cacheType+" cache entry", err)
	}
	if err := renameFn(tempName, path); err != nil {
		return false, err
	}
	if _, err := db.ExecContext(writeCtx, upsertCacheEntrySQL, key, cacheType, path, size, now, now); err != nil {
		if !existedSameSize {
			_ = m.remove(cacheType, key)
		}
		return true, wrapOptionalPutErr(ctx, fromLoad, "upsert "+cacheType+" cache entry", err)
	}
	return true, nil
}

func (m *Manager) put(ctx context.Context, cacheType, key string, data []byte, maxBytes int64, fromLoad bool) error {
	path := m.path(cacheType, key)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	removeFn, renameFn := m.diskFileOps()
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

	writeCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && database.OptionalCacheWrites(ctx) {
		var cancel context.CancelFunc
		writeCtx, cancel = context.WithTimeout(ctx, accessTouchBusyGrace)
		defer cancel()
	}

	releaseSlot, err := m.acquireWriteSlot(writeCtx, cacheType)
	if err != nil {
		return err
	}
	defer releaseSlot()
	if err := writeCtx.Err(); err != nil {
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
	var pinnedConn *sql.Conn
	if (fromLoad && cacheType == TypeRange) || database.OptionalCacheWrites(ctx) {
		conn, release, err := rangeWriteConnection(writeCtx, m.store.DB())
		if err != nil {
			return wrapOptionalPutErr(ctx, fromLoad, "prepare "+cacheType+" cache write", err)
		}
		defer release()
		db = conn
		pinnedConn = conn
	}

	var prevDBType string
	_ = db.QueryRowContext(writeCtx, `SELECT cache_type FROM cache_entries WHERE cache_key=?`, key).Scan(&prevDBType)

	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	renamed, err = m.commitCacheEntry(ctx, writeCtx, db, pinnedConn, cacheType, key, path, tempName, len(data), now, fromLoad, renameFn)
	if err != nil {
		return err
	}
	if prevDBType != "" && prevDBType != cacheType {
		// cache_entries primary key is cache_key; remove superseded file from previous type bucket.
		_ = m.remove(prevDBType, key)
	}
	m.markAccessTouched(cacheType, key, nowTime)
	return wrapOptionalPutErr(ctx, fromLoad, "enforce "+cacheType+" cache limit", m.enforceLimit(writeCtx, db, cacheType, maxBytes))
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
		if err := m.pageWrites.Acquire(ctx, 1); err != nil {
			return err
		}
		defer m.pageWrites.Release(1)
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
	releaseSlot, err := m.acquireWriteSlot(ctx, cacheType)
	if err != nil {
		return err
	}
	defer releaseSlot()
	defer m.statsCleanup.Add(1)
	return m.enforceLimit(ctx, m.store.DB(), cacheType, maxBytes)
}

type bookPageVictim struct{ key, cacheType string }

func (m *Manager) listBookPageVictims(ctx context.Context, bookID string) ([]bookPageVictim, error) {
	// Unary + suppresses idx_cache_entries_type_access so SQLite performs an
	// O(log N + K) primary-key range scan on cache_key instead of scanning all page rows.
	rows, err := m.store.DB().QueryContext(ctx, `
SELECT cache_key, cache_type FROM cache_entries
WHERE +cache_type IN (?,?) AND cache_key >= ? AND cache_key < ?`,
		TypePage, TypePDFPage, bookID+":", bookID+";")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var victims []bookPageVictim
	for rows.Next() {
		var v bookPageVictim
		if err := rows.Scan(&v.key, &v.cacheType); err != nil {
			return nil, err
		}
		victims = append(victims, v)
	}
	return victims, rows.Err()
}

// DeleteBookPages removes cached decrypted/decompressed page entries belonging to
// the specified book IDs (matching cache_key prefix "<bookID>:").
func (m *Manager) DeleteBookPages(ctx context.Context, bookIDs []string) error {
	if m == nil || len(bookIDs) == 0 {
		return nil
	}
	if err := m.pageWrites.Acquire(ctx, 1); err != nil {
		return err
	}
	defer m.pageWrites.Release(1)
	defer m.statsCleanup.Add(1)
	seen := make(map[string]bool, len(bookIDs))
	for _, bookID := range bookIDs {
		if bookID == "" || seen[bookID] {
			continue
		}
		seen[bookID] = true
		victims, err := m.listBookPageVictims(ctx, bookID)
		if err != nil {
			return err
		}
		for _, v := range victims {
			if err := m.remove(v.cacheType, v.key); err != nil {
				return err
			}
			if _, err := m.store.DB().ExecContext(ctx,
				`DELETE FROM cache_entries WHERE cache_key=? AND +cache_type IN (?,?)`, v.key, TypePage, TypePDFPage); err != nil {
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

type evictionVictim struct {
	key, cacheType string
	size           int64
	lastAccessAt   string
}

func queryOldestCacheEntries(ctx context.Context, db cacheQueries, cacheType string, limit int) ([]evictionVictim, error) {
	rows, err := db.QueryContext(ctx, `
SELECT cache_key,cache_type,size,last_access_at FROM cache_entries
WHERE cache_type=? ORDER BY last_access_at ASC LIMIT ?`, cacheType, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]evictionVictim, 0, limit)
	for rows.Next() {
		var item evictionVictim
		if err := rows.Scan(&item.key, &item.cacheType, &item.size, &item.lastAccessAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (m *Manager) deleteEvictionVictims(ctx context.Context, db cacheQueries, victims []evictionVictim) error {
	for _, item := range victims {
		if err := m.remove(item.cacheType, item.key); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx,
			`DELETE FROM cache_entries WHERE cache_key=? AND cache_type=?`, item.key, item.cacheType); err != nil {
			return fmt.Errorf("evict cache entry: %w", err)
		}
	}
	return nil
}

func mergeOldestCacheVictims(a, b []evictionVictim, batchSize int, total, maxBytes int64) ([]evictionVictim, int64) {
	victims := make([]evictionVictim, 0)
	i, j := 0, 0
	for total > maxBytes {
		hasA, hasB := i < len(a), j < len(b)
		if !hasA && !hasB {
			break
		}
		// Stop before advancing past an exhausted full page because older rows may still exist in that type.
		if !hasA && len(a) == batchSize {
			break
		}
		if !hasB && len(b) == batchSize {
			break
		}
		var pick evictionVictim
		if hasA && (!hasB || a[i].lastAccessAt <= b[j].lastAccessAt) {
			pick = a[i]
			i++
		} else {
			pick = b[j]
			j++
		}
		victims = append(victims, pick)
		total -= pick.size
	}
	return victims, total
}

const evictBatchSize = 64

func (m *Manager) enforceRangeLimit(ctx context.Context, db cacheQueries, maxBytes int64) error {
	var total int64
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce(total_bytes,0) FROM cache_stats_rollup WHERE cache_type=?`, TypeRange).Scan(&total); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for total > maxBytes {
		batch, err := queryOldestCacheEntries(ctx, db, TypeRange, evictBatchSize)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		var victims []evictionVictim
		for _, item := range batch {
			if total <= maxBytes {
				break
			}
			victims = append(victims, item)
			total -= item.size
		}
		if err := m.deleteEvictionVictims(ctx, db, victims); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) enforcePageLimit(ctx context.Context, db cacheQueries, maxBytes int64) error {
	var total int64
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce(sum(total_bytes),0) FROM cache_stats_rollup WHERE cache_type IN (?,?)`, TypePage, TypePDFPage).Scan(&total); err != nil {
		return err
	}
	for total > maxBytes {
		pageBatch, err := queryOldestCacheEntries(ctx, db, TypePage, evictBatchSize)
		if err != nil {
			return err
		}
		pdfBatch, err := queryOldestCacheEntries(ctx, db, TypePDFPage, evictBatchSize)
		if err != nil {
			return err
		}
		victims, nextTotal := mergeOldestCacheVictims(pageBatch, pdfBatch, evictBatchSize, total, maxBytes)
		if len(victims) == 0 {
			return nil
		}
		if err := m.deleteEvictionVictims(ctx, db, victims); err != nil {
			return err
		}
		total = nextTotal
	}
	return nil
}

func (m *Manager) enforceLimit(ctx context.Context, db cacheQueries, cacheType string, maxBytes int64) error {
	if maxBytes <= 0 {
		return nil
	}
	if cacheType == TypeRange {
		return m.enforceRangeLimit(ctx, db, maxBytes)
	}
	return m.enforcePageLimit(ctx, db, maxBytes)
}
