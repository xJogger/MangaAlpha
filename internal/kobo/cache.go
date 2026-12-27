package kobo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultCacheMaxBytes int64 = 10 << 30

var (
	ErrCacheTooLarge = errors.New("KePub exceeds Kobo cache capacity")
	ErrCacheCleared  = errors.New("Kobo cache was cleared during conversion")
)

type CacheKey struct {
	BookID, ProfileHash, Revision string
}

func (key CacheKey) filename() string {
	encoded, _ := json.Marshal(key)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]) + ".kepub.epub"
}

type CacheStats struct {
	FileCount            int
	TotalBytes, MaxBytes int64
}

type cacheFile struct {
	size     int64
	lastUsed time.Time
}

type Cache struct {
	dir             string
	mu              sync.Mutex
	files           map[string]cacheFile
	activeTemps     map[string]struct{}
	total, maxBytes int64
	generation      uint64
}

func isKoboTempFile(name string) bool {
	return strings.HasPrefix(name, ".kobo-") && strings.HasSuffix(name, ".tmp")
}

func NewCache(dir string, maxBytes int64) (*Cache, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultCacheMaxBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &Cache{
		dir:         dir,
		files:       make(map[string]cacheFile),
		activeTemps: make(map[string]struct{}),
		maxBytes:    maxBytes,
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if isKoboTempFile(entry.Name()) && entry.Type().IsRegular() {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
			continue
		}
		base, ok := strings.CutSuffix(entry.Name(), ".kepub.epub")
		if !ok || len(base) != 64 || !entry.Type().IsRegular() {
			continue
		}
		if _, err := hex.DecodeString(base); err != nil {
			continue
		}
		stat, err := entry.Info()
		if err != nil {
			return nil, err
		}
		c.files[entry.Name()] = cacheFile{stat.Size(), stat.ModTime()}
		c.total += stat.Size()
	}
	if err := c.evict(maxBytes, ""); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Cache) Get(key CacheKey) (string, bool) {
	name := key.filename()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.files[name]
	if !ok {
		return "", false
	}
	location := filepath.Join(c.dir, name)
	now := time.Now()
	if err := os.Chtimes(location, now, now); errors.Is(err, os.ErrNotExist) {
		delete(c.files, name)
		c.total -= entry.size
		return "", false
	}
	entry.lastUsed = now
	c.files[name] = entry
	return location, true
}

// Stat returns the on-disk byte size of a cached KePub via os.Stat without
// opening any comic archive or triggering conversion.
func (c *Cache) Stat(key CacheKey) (int64, bool) {
	if c == nil {
		return 0, false
	}
	name := key.filename()
	c.mu.Lock()
	_, ok := c.files[name]
	c.mu.Unlock()
	if !ok {
		return 0, false
	}
	location := filepath.Join(c.dir, name)
	info, err := os.Stat(location)
	if err != nil || !info.Mode().IsRegular() {
		if errors.Is(err, os.ErrNotExist) {
			c.mu.Lock()
			if cur, exists := c.files[name]; exists {
				delete(c.files, name)
				c.total -= cur.size
			}
			c.mu.Unlock()
		}
		return 0, false
	}
	return info.Size(), true
}

func (c *Cache) Write(ctx context.Context, key CacheKey, write func(io.Writer) error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	c.mu.Lock()
	generation := c.generation
	c.mu.Unlock()

	name := key.filename()
	location := filepath.Join(c.dir, name)
	tmp, discard, err := tempOutput(location)
	if err != nil {
		return "", err
	}
	tmpBase := filepath.Base(tmp.Name())
	c.mu.Lock()
	if c.activeTemps == nil {
		c.activeTemps = make(map[string]struct{})
	}
	c.activeTemps[tmpBase] = struct{}{}
	c.mu.Unlock()
	defer func() {
		discard()
		c.mu.Lock()
		delete(c.activeTemps, tmpBase)
		c.mu.Unlock()
	}()
	if err := write(tmp); err != nil {
		return "", err
	}
	stat, err := tmp.Stat()
	if err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.generation != generation {
		return "", ErrCacheCleared
	}
	if stat.Size() > c.maxBytes {
		return "", ErrCacheTooLarge
	}
	existing := c.files[name]
	if err := c.evict(c.maxBytes-stat.Size()+existing.size, name); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), location); err != nil {
		return "", err
	}
	now := time.Now()
	_ = os.Chtimes(location, now, now)
	c.files[name] = cacheFile{stat.Size(), now}
	c.total += stat.Size() - existing.size
	return location, nil
}

// RenameKey moves a cached KePub artifact from oldKey to newKey in place.
// If newKey already exists on disk (for example, already re-converted under the
// canonical version), newKey is preserved and the stale oldKey artifact is removed.
func (c *Cache) RenameKey(oldKey, newKey CacheKey) (renamed bool, err error) {
	if c == nil {
		return false, nil
	}
	oldName := oldKey.filename()
	newName := newKey.filename()
	if oldName == newName {
		return false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	oldEntry, ok := c.files[oldName]
	if !ok {
		return false, nil
	}
	oldPath := filepath.Join(c.dir, oldName)
	newPath := filepath.Join(c.dir, newName)

	if _, exists := c.files[newName]; exists {
		if err := os.Remove(oldPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		delete(c.files, oldName)
		c.total -= oldEntry.size
		if c.total < 0 {
			c.total = 0
		}
		return false, nil
	}

	if err := os.Rename(oldPath, newPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			delete(c.files, oldName)
			c.total -= oldEntry.size
			if c.total < 0 {
				c.total = 0
			}
			return false, nil
		}
		return false, err
	}
	c.files[newName] = oldEntry
	delete(c.files, oldName)
	return true, nil
}

func (c *Cache) Stats() CacheStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return CacheStats{FileCount: len(c.files), TotalBytes: c.total, MaxBytes: c.maxBytes}
}

func (c *Cache) Clear() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	if err := c.evict(0, ""); err != nil {
		return err
	}
	c.cleanStaleTempFilesLocked()
	return nil
}

func (c *Cache) cleanStaleTempFilesLocked() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isKoboTempFile(name) || !entry.Type().IsRegular() {
			continue
		}
		if _, active := c.activeTemps[name]; active {
			continue
		}
		_ = os.Remove(filepath.Join(c.dir, name))
	}
}

func (c *Cache) SetMaxBytes(maxBytes int64) error {
	if maxBytes <= 0 {
		return errors.New("Kobo cache limit must be positive")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.evict(maxBytes, ""); err != nil {
		return err
	}
	c.maxBytes = maxBytes
	return nil
}

// A zero limit also removes zero-byte files during Clear.
func (c *Cache) evict(limit int64, keep string) error {
	if c.total <= limit && limit != 0 {
		return nil
	}
	names := make([]string, 0, len(c.files))
	for name := range c.files {
		if name != keep {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := c.files[names[i]].lastUsed, c.files[names[j]].lastUsed
		if a.Equal(b) {
			return names[i] < names[j]
		}
		return a.Before(b)
	})
	for _, name := range names {
		if c.total <= limit && limit != 0 {
			break
		}
		err := os.Remove(filepath.Join(c.dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		c.total -= c.files[name].size
		delete(c.files, name)
	}
	return nil
}

func tempOutput(destination string) (*os.File, func(), error) {
	f, err := os.CreateTemp(filepath.Dir(destination), ".kobo-*.tmp")
	if err != nil {
		return nil, nil, err
	}
	return f, func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}, nil
}

func publishFile(destination string, write func(*os.File) error) error {
	f, discard, err := tempOutput(destination)
	if err != nil {
		return err
	}
	defer discard()
	if err := write(f); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), destination)
}
