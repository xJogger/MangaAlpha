package cache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

type diskFaultKind uint8

const (
	diskFaultNone diskFaultKind = iota
	diskFaultCreateTempENOSPC
	diskFaultChmodENOSPC
	diskFaultWriteZeroENOSPC
	diskFaultWritePartialENOSPC
	diskFaultWriteSilentShort
	diskFaultSyncENOSPC
	diskFaultCloseENOSPC
	diskFaultRenameENOSPC
)

func (k diskFaultKind) String() string {
	switch k {
	case diskFaultNone:
		return "none"
	case diskFaultCreateTempENOSPC:
		return "create_temp_enospc"
	case diskFaultChmodENOSPC:
		return "chmod_enospc"
	case diskFaultWriteZeroENOSPC:
		return "write_zero_enospc"
	case diskFaultWritePartialENOSPC:
		return "write_partial_enospc"
	case diskFaultWriteSilentShort:
		return "write_silent_short"
	case diskFaultSyncENOSPC:
		return "sync_enospc"
	case diskFaultCloseENOSPC:
		return "close_enospc"
	case diskFaultRenameENOSPC:
		return "rename_enospc"
	default:
		return fmt.Sprintf("unknown(%d)", k)
	}
}

var allDiskFaults = []diskFaultKind{
	diskFaultCreateTempENOSPC,
	diskFaultChmodENOSPC,
	diskFaultWriteZeroENOSPC,
	diskFaultWritePartialENOSPC,
	diskFaultWriteSilentShort,
	diskFaultSyncENOSPC,
	diskFaultCloseENOSPC,
	diskFaultRenameENOSPC,
}

type deterministicDiskFaultInjector struct {
	mu             sync.Mutex
	rng            *rand.Rand
	activeFault    diskFaultKind
	skipKernelSync bool
	openTempFDs    atomic.Int64
	createdFiles   atomic.Int64
	removedFiles   atomic.Int64
	injected       atomic.Int64
}

func newDeterministicDiskFaultInjector(seed uint64) *deterministicDiskFaultInjector {
	return &deterministicDiskFaultInjector{
		rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
	}
}

func (d *deterministicDiskFaultInjector) SetFault(f diskFaultKind) {
	d.mu.Lock()
	d.activeFault = f
	d.mu.Unlock()
}

func (d *deterministicDiskFaultInjector) currentFault() diskFaultKind {
	d.mu.Lock()
	f := d.activeFault
	d.mu.Unlock()
	return f
}

func (d *deterministicDiskFaultInjector) partialPrefixLen(total int) int {
	if total <= 1 {
		return 0
	}
	d.mu.Lock()
	n := 1 + d.rng.IntN(total-1)
	d.mu.Unlock()
	return n
}

func (d *deterministicDiskFaultInjector) OpenTempFiles() int64 {
	return d.openTempFDs.Load()
}

func (d *deterministicDiskFaultInjector) Ops() *DiskOpsForTest {
	return &DiskOpsForTest{
		CreateTemp: func(dir, pattern string) (TempFileForTest, error) {
			fault := d.currentFault()
			if fault == diskFaultCreateTempENOSPC {
				d.injected.Add(1)
				return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.ENOSPC}
			}
			f, err := os.CreateTemp(dir, pattern)
			if err != nil {
				return nil, err
			}
			d.createdFiles.Add(1)
			d.openTempFDs.Add(1)
			return &faultyTempFile{
				file:  f,
				fault: fault,
				inj:   d,
			}, nil
		},
		Rename: func(oldpath, newpath string) error {
			if d.currentFault() == diskFaultRenameENOSPC {
				d.injected.Add(1)
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.ENOSPC}
			}
			return os.Rename(oldpath, newpath)
		},
		Remove: func(name string) error {
			err := os.Remove(name)
			if err == nil {
				d.removedFiles.Add(1)
			}
			return err
		},
	}
}

type faultyTempFile struct {
	file      *os.File
	fault     diskFaultKind
	inj       *deterministicDiskFaultInjector
	closeOnce sync.Once
}

func (f *faultyTempFile) Name() string {
	return f.file.Name()
}

func (f *faultyTempFile) Chmod(mode os.FileMode) error {
	if f.fault == diskFaultChmodENOSPC {
		f.inj.injected.Add(1)
		return &os.PathError{Op: "chmod", Path: f.file.Name(), Err: syscall.ENOSPC}
	}
	return f.file.Chmod(mode)
}

func (f *faultyTempFile) Write(p []byte) (int, error) {
	switch f.fault {
	case diskFaultWriteZeroENOSPC:
		f.inj.injected.Add(1)
		return 0, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
	case diskFaultWritePartialENOSPC:
		f.inj.injected.Add(1)
		prefix := f.inj.partialPrefixLen(len(p))
		if prefix > 0 {
			n, err := f.file.Write(p[:prefix])
			if err != nil {
				return n, err
			}
			return n, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
		}
		return 0, &os.PathError{Op: "write", Path: f.file.Name(), Err: syscall.ENOSPC}
	case diskFaultWriteSilentShort:
		f.inj.injected.Add(1)
		prefix := f.inj.partialPrefixLen(len(p))
		if prefix == 0 && len(p) > 0 {
			return 0, nil
		}
		n, err := f.file.Write(p[:prefix])
		if err != nil {
			return n, err
		}
		return n, nil
	default:
		return f.file.Write(p)
	}
}

func (f *faultyTempFile) Sync() error {
	if f.fault == diskFaultSyncENOSPC {
		f.inj.injected.Add(1)
		return &os.PathError{Op: "sync", Path: f.file.Name(), Err: syscall.ENOSPC}
	}
	if f.inj.skipKernelSync {
		return nil
	}
	return f.file.Sync()
}

func (f *faultyTempFile) Close() error {
	var closeErr error
	alreadyClosed := true
	f.closeOnce.Do(func() {
		alreadyClosed = false
		closeErr = f.file.Close()
		f.inj.openTempFDs.Add(-1)
	})
	if !alreadyClosed && f.fault == diskFaultCloseENOSPC {
		f.inj.injected.Add(1)
		return &os.PathError{Op: "close", Path: f.file.Name(), Err: syscall.ENOSPC}
	}
	return closeErr
}

func voprSeedList(t *testing.T, defaultSeeds int) []uint64 {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_SEED")); raw != "" {
		seed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			t.Fatalf("invalid MA_VOPR_SEED=%q: %v", raw, err)
		}
		return []uint64{seed}
	}
	count := defaultSeeds
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_SEEDS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			t.Fatalf("invalid MA_VOPR_SEEDS=%q: %v", raw, err)
		}
		count = n
	}
	seeds := make([]uint64, count)
	for i := range count {
		seeds[i] = uint64(i + 1)
	}
	return seeds
}

func voprTickCount(t *testing.T, defaultTicks int) int {
	t.Helper()
	if raw := strings.TrimSpace(os.Getenv("MA_VOPR_TICKS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			t.Fatalf("invalid MA_VOPR_TICKS=%q: %v", raw, err)
		}
		return n
	}
	return defaultTicks
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type goldenCacheEntry struct {
	cacheType string
	key       string
	relPath   string
	primary   []byte
	primaryH  string
	altSame   []byte
	altSameH  string
	altDiff   []byte
	altDiffH  string
}

func makeGoldenCacheEntries(seed uint64, count int) []goldenCacheEntry {
	rng := rand.New(rand.NewPCG(seed^0x517cc1b727220a95, seed+7))
	types := []string{TypeRange, TypePage, TypePDFPage}
	entries := make([]goldenCacheEntry, count)
	for i := range count {
		ct := types[i%len(types)]
		key := fmt.Sprintf("vopr:%d:%s:k%d", seed, ct, i)
		sz := 256 + rng.IntN(4096)
		p1 := deterministicPayload(rng, sz)
		p2 := deterministicPayload(rng, sz)
		p3 := deterministicPayload(rng, sz+137)
		entries[i] = goldenCacheEntry{
			cacheType: ct,
			key:       key,
			relPath:   filepath.ToSlash(entryPath(ct, key)),
			primary:   p1,
			primaryH:  sha256Hex(p1),
			altSame:   p2,
			altSameH:  sha256Hex(p2),
			altDiff:   p3,
			altDiffH:  sha256Hex(p3),
		}
	}
	return entries
}

func deterministicPayload(rng *rand.Rand, n int) []byte {
	buf := make([]byte, n)
	for i := 0; i < n; i += 8 {
		v := rng.Uint64()
		for j := 0; j < 8 && i+j < n; j++ {
			buf[i+j] = byte(v >> (8 * j))
		}
	}
	return buf
}

func assertDiskAndSQLiteConsistent(
	t *testing.T,
	ctx context.Context,
	store *database.Store,
	mgr *Manager,
	root string,
	allowedHashes map[string]map[string]struct{},
	repro string,
) {
	t.Helper()
	diskFiles := make(map[string]int64)
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".cache-") || strings.HasSuffix(name, ".tmp") {
			t.Fatalf("%s: orphan temp file leaked in cache dir: %s", repro, p)
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		validSet, known := allowedHashes[relSlash]
		if !known {
			t.Fatalf("%s: unexpected cache file on disk: %s", repro, relSlash)
		}
		gotHash := sha256Hex(raw)
		if _, ok := validSet[gotHash]; !ok {
			t.Fatalf("%s: dirty/truncated cache file on disk %s (len=%d sha256=%s)", repro, relSlash, len(raw), gotHash)
		}
		diskFiles[relSlash] = int64(len(raw))
		return nil
	}); err != nil {
		t.Fatalf("%s: walk cache root: %v", repro, err)
	}

	// Reconcile SQLite cache_entries and cache_stats_rollup against real disk files.
	rows, err := store.DB().QueryContext(ctx, `SELECT cache_key, cache_type, size FROM cache_entries`)
	if err != nil {
		t.Fatalf("%s: query cache_entries: %v", repro, err)
	}
	defer rows.Close()
	dbSeen := make(map[string]int64)
	var wantRangeFiles, wantRangeBytes, wantPageFiles, wantPageBytes int64
	for rows.Next() {
		var key, ct string
		var sz int64
		if err := rows.Scan(&key, &ct, &sz); err != nil {
			t.Fatalf("%s: scan cache_entries: %v", repro, err)
		}
		relSlash := filepath.ToSlash(entryPath(ct, key))
		diskSz, exists := diskFiles[relSlash]
		if !exists {
			t.Fatalf("%s: cache_entries row %s (%s) missing on disk", repro, key, relSlash)
		}
		if diskSz != sz {
			t.Fatalf("%s: cache_entries size mismatch for %s: db=%d disk=%d", repro, key, sz, diskSz)
		}
		dbSeen[relSlash] = sz
		if ct == TypeRange {
			wantRangeFiles++
			wantRangeBytes += sz
		} else {
			wantPageFiles++
			wantPageBytes += sz
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: cache_entries rows err: %v", repro, err)
	}
	if len(dbSeen) != len(diskFiles) {
		t.Fatalf("%s: disk/db entry count drift: disk=%d db=%d", repro, len(diskFiles), len(dbSeen))
	}
	stats, err := mgr.Stats(ctx)
	if err != nil {
		t.Fatalf("%s: mgr.Stats: %v", repro, err)
	}
	if len(stats) != 2 ||
		stats[0].Files != wantRangeFiles || stats[0].Bytes != wantRangeBytes ||
		stats[1].Files != wantPageFiles || stats[1].Bytes != wantPageBytes {
		t.Fatalf("%s: cache_stats_rollup drift: got=%+v want range(%d,%d) page(%d,%d)",
			repro, stats, wantRangeFiles, wantRangeBytes, wantPageFiles, wantPageBytes)
	}
}

func waitForGoroutineBaseline(t *testing.T, baseline int, label string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		cur := runtime.NumGoroutine()
		if cur <= baseline+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: goroutine leak detected: baseline=%d current=%d", label, baseline, cur)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestMiniVOPR_CacheAllENOSPCStagesAndOverwritePreservation(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "vopr_stages.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cacheRoot := filepath.Join(tmp, "cache")
	inj := newDeterministicDiskFaultInjector(42)
	mgr, err := NewWithDiskOpsForTest(store, cacheRoot, inj.Ops())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	existingData := bytes.Repeat([]byte("VALID-PREEXISTING-CACHE-BLOCK-"), 64)
	existingHash := sha256Hex(existingData)
	overwriteData := bytes.Repeat([]byte("NEW-OVERWRITE-PAYLOAD-DATA----"), 70)
	newData := bytes.Repeat([]byte("FRESH-BLOCK-BYTES-0123456789AB"), 50)
	newHash := sha256Hex(newData)

	if err := mgr.Put(ctx, TypeRange, "existing", existingData, 0); err != nil {
		t.Fatalf("seed existing key: %v", err)
	}

	allowed := map[string]map[string]struct{}{
		filepath.ToSlash(entryPath(TypeRange, "existing")): {existingHash: {}},
		filepath.ToSlash(entryPath(TypeRange, "fresh")):    {newHash: {}},
		filepath.ToSlash(entryPath(TypePage, "opt-page")):  {newHash: {}},
	}

	for _, fault := range allDiskFaults {
		t.Run(fault.String(), func(t *testing.T) {
			inj.SetFault(fault)
			wantErr := error(syscall.ENOSPC)
			if fault == diskFaultWriteSilentShort {
				wantErr = io.ErrShortWrite
			}

			// 1. Explicit Put on brand-new key fails cleanly with zero temp/dirty leftovers.
			err := mgr.Put(ctx, TypeRange, "fresh", newData, 0)
			if !errors.Is(err, wantErr) {
				t.Fatalf("Put(fresh) under %s = %v, want %v", fault, err, wantErr)
			}
			if _, hit, gErr := mgr.Get(ctx, TypeRange, "fresh"); gErr != nil || hit {
				t.Fatalf("fresh key must not exist after failed Put: hit=%v err=%v", hit, gErr)
			}

			// 2. Explicit Put overwriting an existing valid key must preserve original bytes intact.
			err = mgr.Put(ctx, TypeRange, "existing", overwriteData, 0)
			if !errors.Is(err, wantErr) {
				t.Fatalf("Put(existing) under %s = %v, want %v", fault, err, wantErr)
			}
			got, hit, gErr := mgr.Get(ctx, TypeRange, "existing")
			if gErr != nil || !hit || sha256Hex(got) != existingHash {
				t.Fatalf("existing key corrupted after failed overwrite under %s: hit=%v err=%v", fault, hit, gErr)
			}

			// 3. Strict GetOrLoad fails cleanly with expected error.
			_, _, err = mgr.GetOrLoad(ctx, TypeRange, "fresh", 0, func(context.Context) ([]byte, error) {
				return newData, nil
			})
			if !errors.Is(err, wantErr) {
				t.Fatalf("strict GetOrLoad under %s = %v, want %v", fault, err, wantErr)
			}

			// 4. OptionalCacheWrites GetOrLoad degrades gracefully on ENOSPC while keeping disk clean.
			if fault != diskFaultWriteSilentShort {
				optCtx := database.WithOptionalCacheWrites(ctx, discardLogger)
				data, hit, optErr := mgr.GetOrLoad(optCtx, TypePage, "opt-page", 0, func(context.Context) ([]byte, error) {
					return newData, nil
				})
				if optErr != nil || hit || sha256Hex(data) != newHash {
					t.Fatalf("optional GetOrLoad under %s: hit=%v err=%v sha=%s", fault, hit, optErr, sha256Hex(data))
				}
				if _, hitOnDisk, _ := mgr.Get(ctx, TypePage, "opt-page"); hitOnDisk {
					t.Fatalf("optional GetOrLoad under %s unexpectedly left disk file", fault)
				}
			}

			if open := inj.OpenTempFiles(); open != 0 {
				t.Fatalf("open temp FD leak under %s: open=%d", fault, open)
			}
			assertDiskAndSQLiteConsistent(t, ctx, store, mgr, cacheRoot, allowed, "stage="+fault.String())
		})
	}

	// Clear faults and prove 100% byte-exact recovery.
	inj.SetFault(diskFaultNone)
	got, hit, err := mgr.GetOrLoad(ctx, TypeRange, "fresh", 0, func(context.Context) ([]byte, error) {
		return newData, nil
	})
	if err != nil || hit || sha256Hex(got) != newHash {
		t.Fatalf("recovery GetOrLoad(fresh): hit=%v err=%v", hit, err)
	}
	gotCached, hitCached, err := mgr.Get(ctx, TypeRange, "fresh")
	if err != nil || !hitCached || sha256Hex(gotCached) != newHash {
		t.Fatalf("post-recovery Get(fresh): hit=%v err=%v", hitCached, err)
	}
	assertDiskAndSQLiteConsistent(t, ctx, store, mgr, cacheRoot, allowed, "recovery")
}

func TestMiniVOPR_CacheDiskFaultInjector(t *testing.T) {
	started := time.Now()
	seeds := voprSeedList(t, 64)
	ticksPerSeed := voprTickCount(t, 24)
	ctx := t.Context()

	tmp := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmp, "vopr_cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, _ = store.DB().ExecContext(ctx, `PRAGMA synchronous=OFF`)

	// Sample goroutine baseline after store init & GC.
	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	cacheRoot := filepath.Join(tmp, "cache")
	inj := newDeterministicDiskFaultInjector(1)
	inj.skipKernelSync = true
	mgr, err := NewWithDiskOpsForTest(store, cacheRoot, inj.Ops())
	if err != nil {
		t.Fatal(err)
	}

	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var totalTicks int

	for _, seed := range seeds {
		inj.SetFault(diskFaultNone)
		if err := mgr.Clear(ctx, "all"); err != nil {
			t.Fatalf("MA_VOPR_SEED=%d: clear before seed: %v", seed, err)
		}

		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a55a5a5a5a))
		entries := makeGoldenCacheEntries(seed, 8)
		allowedHashes := make(map[string]map[string]struct{}, len(entries))
		for _, e := range entries {
			allowedHashes[e.relPath] = map[string]struct{}{
				e.primaryH: {},
				e.altSameH: {},
				e.altDiffH: {},
			}
		}

		var trace []string
		repro := func() string {
			return fmt.Sprintf("MA_VOPR_SEED=%d trace=[%s]", seed, strings.Join(trace, "; "))
		}

		for tick := range ticksPerSeed {
			totalTicks++
			var fault diskFaultKind
			switch {
			case tick < len(allDiskFaults):
				// Guarantee every seed hits all 8 disk fault stages.
				fault = allDiskFaults[tick]
			case rng.IntN(4) == 0:
				fault = diskFaultNone
			default:
				fault = allDiskFaults[rng.IntN(len(allDiskFaults))]
			}
			inj.SetFault(fault)

			entry := entries[rng.IntN(len(entries))]
			payload := entry.primary
			wantHash := entry.primaryH
			switch rng.IntN(3) {
			case 1:
				payload, wantHash = entry.altSame, entry.altSameH
			case 2:
				payload, wantHash = entry.altDiff, entry.altDiffH
			}

			op := rng.IntN(4)
			trace = append(trace, fmt.Sprintf("t%d:fault=%s:op=%d:type=%s", tick, fault, op, entry.cacheType))

			wantFaultErr := error(syscall.ENOSPC)
			if fault == diskFaultWriteSilentShort {
				wantFaultErr = io.ErrShortWrite
			}

			switch op {
			case 0: // Strict Put (new or overwrite)
				err := mgr.Put(ctx, entry.cacheType, entry.key, payload, 0)
				if fault == diskFaultNone {
					if err != nil {
						t.Fatalf("%s: healthy Put failed: %v", repro(), err)
					}
				} else if !errors.Is(err, wantFaultErr) {
					t.Fatalf("%s: Put error = %v, want %v", repro(), err, wantFaultErr)
				}

			case 1: // Strict GetOrLoad
				_, alreadyCached, _ := mgr.Get(ctx, entry.cacheType, entry.key)
				data, hit, err := mgr.GetOrLoad(ctx, entry.cacheType, entry.key, 0, func(context.Context) ([]byte, error) {
					return payload, nil
				})
				if alreadyCached {
					if err != nil || !hit {
						t.Fatalf("%s: cached GetOrLoad failed: hit=%v err=%v", repro(), hit, err)
					}
					if _, ok := allowedHashes[entry.relPath][sha256Hex(data)]; !ok {
						t.Fatalf("%s: cached GetOrLoad returned dirty bytes", repro())
					}
				} else if fault == diskFaultNone {
					if err != nil || sha256Hex(data) != wantHash {
						t.Fatalf("%s: healthy GetOrLoad mismatch: err=%v sha=%s", repro(), err, sha256Hex(data))
					}
				} else if !errors.Is(err, wantFaultErr) {
					t.Fatalf("%s: strict GetOrLoad error = %v, want %v", repro(), err, wantFaultErr)
				}

			case 2: // OptionalCacheWrites GetOrLoad
				optCtx := database.WithOptionalCacheWrites(ctx, discardLogger)
				data, _, err := mgr.GetOrLoad(optCtx, entry.cacheType, entry.key, 0, func(context.Context) ([]byte, error) {
					return payload, nil
				})
				if fault != diskFaultWriteSilentShort {
					if err != nil {
						t.Fatalf("%s: optional GetOrLoad failed under %s: %v", repro(), fault, err)
					}
					if _, ok := allowedHashes[entry.relPath][sha256Hex(data)]; !ok {
						t.Fatalf("%s: optional GetOrLoad returned dirty bytes", repro())
					}
				} else if err == nil {
					if _, ok := allowedHashes[entry.relPath][sha256Hex(data)]; !ok {
						t.Fatalf("%s: optional GetOrLoad returned dirty bytes on hit", repro())
					}
				}

			case 3: // Concurrent race: readers + strict/optional writers on same key
				var wg sync.WaitGroup
				errCh := make(chan error, 4)
				for worker := range 4 {
					wg.Add(1)
					go func(w int) {
						defer wg.Done()
						switch w {
						case 0:
							d, hit, gErr := mgr.Get(ctx, entry.cacheType, entry.key)
							if gErr != nil {
								errCh <- fmt.Errorf("concurrent Get: %w", gErr)
								return
							}
							if hit {
								if _, ok := allowedHashes[entry.relPath][sha256Hex(d)]; !ok {
									errCh <- errors.New("concurrent Get observed dirty bytes")
								}
							}
						case 1:
							optCtx := database.WithOptionalCacheWrites(ctx, discardLogger)
							d, _, lErr := mgr.GetOrLoad(optCtx, entry.cacheType, entry.key, 0, func(context.Context) ([]byte, error) {
								return payload, nil
							})
							if lErr == nil {
								if _, ok := allowedHashes[entry.relPath][sha256Hex(d)]; !ok {
									errCh <- errors.New("concurrent optional GetOrLoad observed dirty bytes")
								}
							}
						case 2:
							d, _, lErr := mgr.GetOrLoad(ctx, entry.cacheType, entry.key, 0, func(context.Context) ([]byte, error) {
								return entry.primary, nil
							})
							if lErr == nil {
								if _, ok := allowedHashes[entry.relPath][sha256Hex(d)]; !ok {
									errCh <- errors.New("concurrent strict GetOrLoad observed dirty bytes")
								}
							}
						case 3:
							_ = mgr.Put(ctx, entry.cacheType, entry.key, entry.altSame, 0)
						}
					}(worker)
				}
				wg.Wait()
				close(errCh)
				for rErr := range errCh {
					t.Fatalf("%s: %v", repro(), rErr)
				}
			}

			if open := inj.OpenTempFiles(); open != 0 {
				t.Fatalf("%s: open temp FD leak: open=%d", repro(), open)
			}
			assertDiskAndSQLiteConsistent(t, ctx, store, mgr, cacheRoot, allowedHashes, repro())
		}

		// Recovery phase: clear all disk faults and verify 100% byte-exact recovery on every entry.
		inj.SetFault(diskFaultNone)
		for _, entry := range entries {
			if err := mgr.Put(ctx, entry.cacheType, entry.key, entry.primary, 0); err != nil {
				t.Fatalf("%s: recovery Put(%s) failed: %v", repro(), entry.key, err)
			}
			got, hit, err := mgr.Get(ctx, entry.cacheType, entry.key)
			if err != nil || !hit {
				t.Fatalf("%s: recovery Get(%s) hit=%v err=%v", repro(), entry.key, hit, err)
			}
			if sha256Hex(got) != entry.primaryH {
				t.Fatalf("%s: recovery SHA-256 mismatch for %s: got=%s want=%s",
					repro(), entry.key, sha256Hex(got), entry.primaryH)
			}
		}
		if open := inj.OpenTempFiles(); open != 0 {
			t.Fatalf("%s: open temp FD leak after recovery: open=%d", repro(), open)
		}
		assertDiskAndSQLiteConsistent(t, ctx, store, mgr, cacheRoot, allowedHashes, repro()+" recovery")
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("mgr.Close: %v", err)
	}
	waitForGoroutineBaseline(t, baselineGoroutines, "TestMiniVOPR_CacheDiskFaultInjector")
	t.Logf("Mini-VOPR cache disk fault matrix PASS: seeds=%d ticks=%d faults_injected=%d elapsed=%s",
		len(seeds), totalTicks, inj.injected.Load(), time.Since(started).Round(time.Millisecond))
}
