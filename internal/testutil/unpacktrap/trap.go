// INVARIANT(§5.1): 四源物理零隐式拆包陷阱（localfs.OpenBook 钩子 + chmod 0o000、SAF DocumentBackend、WebDAV GET/Range、115 DownURL/Download），用于在合同回归中实时拦截扫库/离线刮削/书架浏览/OPDS 对归档内部字节的隐式读取。
package unpacktrap

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/localfs"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

const (
	// SourceLocalDisk identifies archive byte reads intercepted via localfs.OpenBook or wrapped local readers.
	SourceLocalDisk = "localfs"
	// SourceLocalSAF identifies archive byte reads intercepted via localfs.DocumentBackend.Open.
	SourceLocalSAF = "localfs_saf"
	// SourceWebDAV identifies archive byte reads intercepted via WebDAV GET/Range.
	SourceWebDAV = "webdav"
	// SourceOneOneFive identifies archive byte reads intercepted via 115 DownURL/DownloadRange.
	SourceOneOneFive = "oneonefive"
	// SourceGDrive identifies archive byte reads intercepted via Google Drive files/{id}?alt=media.
	SourceGDrive = "gdrive"
)

// ErrTrappedByteRead is returned by armed trap wrappers when fail-when-armed mode is active.
var ErrTrappedByteRead = errors.New("zero-unpack trap triggered: implicit archive byte read while armed")

// Violation captures a single archive byte-read access attempted while the guard was armed.
type Violation struct {
	Source string
	Op     string
	Target string
	Detail string
	Stack  string
}

func (v Violation) String() string {
	return fmt.Sprintf("source=%s op=%s target=%q detail=%q\n%s", v.Source, v.Op, v.Target, v.Detail, v.Stack)
}

// ZeroUnpackTrapGuard is a concurrent, -race-safe runtime guard for enforcing
// MangaAlpha's zero-implicit-unpack invariant across localfs, WebDAV, and 115
// storage providers.
type ZeroUnpackTrapGuard struct {
	armed         atomic.Bool
	failWhenArmed atomic.Bool
	totalHits     atomic.Int64
	armedHits     atomic.Int64

	mu         sync.Mutex
	sourceHits map[string]int64
	targetHits map[string]int64
	violations []Violation
}

// New creates an armed ZeroUnpackTrapGuard that fails archive reads while armed.
func New() *ZeroUnpackTrapGuard {
	g := &ZeroUnpackTrapGuard{
		sourceHits: make(map[string]int64),
		targetHits: make(map[string]int64),
	}
	g.armed.Store(true)
	g.failWhenArmed.Store(true)
	return g
}

// Arm enables violation recording (and blocking when FailWhenArmed is true).
func (g *ZeroUnpackTrapGuard) Arm() { g.armed.Store(true) }

// Disarm allows archive reads through while continuing to count total hits for positive self-proof.
func (g *ZeroUnpackTrapGuard) Disarm() { g.armed.Store(false) }

// Armed reports whether the trap is currently armed.
func (g *ZeroUnpackTrapGuard) Armed() bool { return g.armed.Load() }

// SetFailWhenArmed controls whether armed hits also return an error/HTTP 403.
func (g *ZeroUnpackTrapGuard) SetFailWhenArmed(v bool) { g.failWhenArmed.Store(v) }

// Reset clears recorded hit counts and violations without changing the armed state.
func (g *ZeroUnpackTrapGuard) Reset() {
	g.totalHits.Store(0)
	g.armedHits.Store(0)
	g.mu.Lock()
	clear(g.sourceHits)
	clear(g.targetHits)
	g.violations = nil
	g.mu.Unlock()
}

// Hits returns the total number of archive data-path accesses (armed or disarmed).
func (g *ZeroUnpackTrapGuard) Hits() int64 { return g.totalHits.Load() }

// ArmedHits returns the number of archive data-path accesses that occurred while armed.
func (g *ZeroUnpackTrapGuard) ArmedHits() int64 { return g.armedHits.Load() }

// HitsFor returns the hit count recorded for a specific target key/path or source name.
func (g *ZeroUnpackTrapGuard) HitsFor(key string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if n := g.targetHits[key]; n > 0 {
		return n
	}
	return g.sourceHits[key]
}

// Violations returns a snapshot copy of all armed violations recorded so far.
func (g *ZeroUnpackTrapGuard) Violations() []Violation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.violations)
}

// RecordAccess records an archive byte-read attempt on a protected data path.
// If the guard is armed, it captures debug.Stack() and returns ErrTrappedByteRead
// when FailWhenArmed is enabled.
func (g *ZeroUnpackTrapGuard) RecordAccess(source, op, target, detail string) error {
	g.totalHits.Add(1)
	armed := g.armed.Load()
	var stack string
	if armed {
		g.armedHits.Add(1)
		stack = string(debug.Stack())
	}
	g.mu.Lock()
	if source != "" {
		g.sourceHits[source]++
	}
	g.targetHits[target]++
	if armed {
		g.violations = append(g.violations, Violation{
			Source: source,
			Op:     op,
			Target: target,
			Detail: detail,
			Stack:  stack,
		})
	}
	g.mu.Unlock()
	if armed && g.failWhenArmed.Load() {
		return fmt.Errorf("%w: source=%s op=%s target=%s", ErrTrappedByteRead, source, op, target)
	}
	return nil
}

// AssertZeroHits fails the test if any trapped data-path access occurred.
func (g *ZeroUnpackTrapGuard) AssertZeroHits(tb testing.TB, stage string) {
	tb.Helper()
	hits := g.Hits()
	violations := g.Violations()
	if hits != 0 || len(violations) != 0 {
		var sb strings.Builder
		fmt.Fprintf(&sb, "ZERO-UNPACK TRAP TRIGGERED during %s: hits=%d armedHits=%d violations=%d",
			stage, hits, g.ArmedHits(), len(violations))
		for i, v := range violations {
			fmt.Fprintf(&sb, "\n--- violation #%d ---\n%s", i+1, v.String())
		}
		tb.Fatal(sb.String())
	}
}

// AssertZeroViolations fails the test if any access occurred while armed.
func (g *ZeroUnpackTrapGuard) AssertZeroViolations(tb testing.TB, stage string) {
	tb.Helper()
	armedHits := g.ArmedHits()
	violations := g.Violations()
	if armedHits != 0 || len(violations) != 0 {
		var sb strings.Builder
		fmt.Fprintf(&sb, "ZERO-UNPACK VIOLATION during %s: armedHits=%d violations=%d",
			stage, armedHits, len(violations))
		for i, v := range violations {
			fmt.Fprintf(&sb, "\n--- violation #%d ---\n%s", i+1, v.String())
		}
		tb.Fatal(sb.String())
	}
}

// WrapReader wraps an io.Reader so any byte read invokes guard.RecordAccess.
func (g *ZeroUnpackTrapGuard) WrapReader(target string, base io.Reader) io.Reader {
	return &trappedReader{guard: g, target: target, base: base}
}

type trappedReader struct {
	guard  *ZeroUnpackTrapGuard
	target string
	base   io.Reader
}

func (r *trappedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.guard.RecordAccess(SourceLocalDisk, "Read", r.target, fmt.Sprintf("len=%d", len(p))); err != nil {
		return 0, err
	}
	return r.base.Read(p)
}

// WrapReaderAt wraps an io.ReaderAt so any positional read invokes guard.RecordAccess.
func (g *ZeroUnpackTrapGuard) WrapReaderAt(target string, base io.ReaderAt) io.ReaderAt {
	return &trappedReaderAt{guard: g, target: target, base: base}
}

type trappedReaderAt struct {
	guard  *ZeroUnpackTrapGuard
	target string
	base   io.ReaderAt
}

func (r *trappedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.guard.RecordAccess(SourceLocalDisk, "ReadAt", r.target, fmt.Sprintf("off=%d len=%d", off, len(p))); err != nil {
		return 0, err
	}
	return r.base.ReadAt(p, off)
}

// LocalDiskTrap manages a real localfs directory of archive fixtures.
// It installs a scoped localfs.OpenBook observer hook (enforcing armed blocking
// with os.ErrPermission and Go stack capture across all OSes including Windows
// and root Linux) and additionally applies POSIX chmod 0o000 on non-root Unix
// so directory listings succeed while direct os.Open fails at the kernel boundary.
type LocalDiskTrap struct {
	tb      testing.TB
	guard   *ZeroUnpackTrapGuard
	rootDir string

	mu              sync.Mutex
	files           map[string]string // relPath -> absPath
	restoreObserver func()
}

// NewLocalDiskTrap creates a LocalDiskTrap rooted at rootDir and installs a
// scoped localfs.OpenBook observer hook automatically cleaned up on Close/Cleanup.
func NewLocalDiskTrap(tb testing.TB, guard *ZeroUnpackTrapGuard, rootDir string) *LocalDiskTrap {
	tb.Helper()
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		tb.Fatalf("mkdir %s: %v", rootDir, err)
	}
	cleanRoot := filepath.Clean(rootDir)
	lt := &LocalDiskTrap{
		tb:      tb,
		guard:   guard,
		rootDir: rootDir,
		files:   make(map[string]string),
	}
	lt.restoreObserver = localfs.SetOpenBookObserverForTest(func(rootPath, relativePath string) error {
		if filepath.Clean(rootPath) != cleanRoot {
			return nil
		}
		if err := lt.guard.RecordAccess(SourceLocalDisk, "localfs.OpenBook", relativePath, ""); err != nil {
			return fmt.Errorf("%w: %w", os.ErrPermission, err)
		}
		return nil
	})
	tb.Cleanup(lt.Close)
	return lt
}

// Close unregisters the localfs.OpenBook observer hook and restores mode 0o644 on all tracked files.
func (lt *LocalDiskTrap) Close() {
	lt.mu.Lock()
	restore := lt.restoreObserver
	lt.restoreObserver = nil
	lt.mu.Unlock()
	if restore != nil {
		restore()
	}
	lt.RestoreAllPermissions()
}

// RootDir returns the root directory path.
func (lt *LocalDiskTrap) RootDir() string { return lt.rootDir }

// SupportsKernelChmodTrap reports whether POSIX chmod 0o000 blocks os.Open in this environment.
func (lt *LocalDiskTrap) SupportsKernelChmodTrap() bool { return supportsPOSIXChmodTrap() }

// WriteArchive writes an archive fixture at relPath under RootDir and applies
// mode 0o000 immediately if the guard is currently armed on non-root Unix.
func (lt *LocalDiskTrap) WriteArchive(relPath string, data []byte) string {
	lt.tb.Helper()
	cleanRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	absPath := filepath.Join(lt.rootDir, filepath.FromSlash(cleanRel))
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		lt.tb.Fatalf("mkdir %s: %v", filepath.Dir(absPath), err)
	}
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		lt.tb.Fatalf("write %s: %v", absPath, err)
	}
	lt.mu.Lock()
	lt.files[cleanRel] = absPath
	lt.mu.Unlock()
	if lt.guard.Armed() && supportsPOSIXChmodTrap() {
		if err := os.Chmod(absPath, 0o000); err != nil {
			lt.tb.Fatalf("chmod 0000 %s: %v", absPath, err)
		}
	}
	return absPath
}

// SyncPermissions aligns tracked archive file modes with guard.Armed():
// 0o000 when armed (on non-root Unix) and 0o644 when disarmed.
func (lt *LocalDiskTrap) SyncPermissions() {
	lt.tb.Helper()
	mode := os.FileMode(0o644)
	if lt.guard.Armed() && supportsPOSIXChmodTrap() {
		mode = 0o000
	}
	lt.mu.Lock()
	paths := make([]string, 0, len(lt.files))
	for _, abs := range lt.files {
		paths = append(paths, abs)
	}
	lt.mu.Unlock()
	for _, abs := range paths {
		if _, err := os.Stat(abs); err != nil {
			continue
		}
		if err := os.Chmod(abs, mode); err != nil {
			lt.tb.Fatalf("chmod %o %s: %v", mode, abs, err)
		}
	}
}

// RestoreAllPermissions restores mode 0o644 on all tracked archive files (safe for cleanup).
func (lt *LocalDiskTrap) RestoreAllPermissions() {
	lt.mu.Lock()
	paths := make([]string, 0, len(lt.files))
	for _, abs := range lt.files {
		paths = append(paths, abs)
	}
	lt.mu.Unlock()
	for _, abs := range paths {
		_ = os.Chmod(abs, 0o644)
	}
}

// TrappedFile wraps an *os.File with guard checks on Read and ReadAt.
type TrappedFile struct {
	file   *os.File
	reader io.Reader
	at     io.ReaderAt
}

func (f *TrappedFile) Read(p []byte) (int, error)              { return f.reader.Read(p) }
func (f *TrappedFile) ReadAt(p []byte, off int64) (int, error) { return f.at.ReadAt(p, off) }
func (f *TrappedFile) Close() error                            { return f.file.Close() }

// OpenWrapped opens a readable archive under RootDir and returns a TrappedFile
// whose Read/ReadAt methods are guarded by ZeroUnpackTrapGuard.
func (lt *LocalDiskTrap) OpenWrapped(relPath string) (*TrappedFile, error) {
	cleanRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	absPath, err := localfs.ResolveSafePath(lt.rootDir, cleanRel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	return &TrappedFile{
		file:   f,
		reader: lt.guard.WrapReader("local:"+cleanRel, f),
		at:     lt.guard.WrapReaderAt("local:"+cleanRel, f),
	}, nil
}

// DocumentBackend returns a localfs.DocumentBackend backed by RootDir.
// List() reads directory entries without opening files; Open() invokes
// guard.RecordAccess("localfs_saf", "Open", rel, "") and returns a real
// duplicated read-only fd when disarmed.
func (lt *LocalDiskTrap) DocumentBackend() localfs.DocumentBackend {
	return &localDocumentBackendTrap{lt: lt}
}

type localDocumentBackendTrap struct {
	lt *LocalDiskTrap
}

func (b *localDocumentBackendTrap) List(_, rel string) (string, error) {
	target, err := localfs.ResolveSafePath(b.lt.rootDir, rel)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return "", err
	}
	type docRow struct {
		ID    string `json:"ID"`
		Name  string `json:"Name"`
		IsDir bool   `json:"IsDir"`
		Size  int64  `json:"Size"`
		MTime int64  `json:"MTime"`
	}
	rows := make([]docRow, 0, len(entries))
	for _, de := range entries {
		info, iErr := de.Info()
		if iErr != nil {
			continue
		}
		rows = append(rows, docRow{
			ID:    de.Name(),
			Name:  de.Name(),
			IsDir: info.IsDir(),
			Size:  info.Size(),
			MTime: info.ModTime().UTC().UnixMilli(),
		})
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (b *localDocumentBackendTrap) Open(_, rel string) (int32, error) {
	if err := b.lt.guard.RecordAccess(SourceLocalSAF, "Open", "saf:"+rel, ""); err != nil {
		return -1, err
	}
	fullPath, err := localfs.ResolveSafePath(b.lt.rootDir, rel)
	if err != nil {
		return -1, err
	}
	return openDuplicatedReadOnlyFD(fullPath)
}

// WebDAVServer is a mock WebDAV httptest.Server guarded by ZeroUnpackTrapGuard.
// PROPFIND and HEAD metadata queries are permitted while armed; GET (including
// Range reads) triggers guard.RecordAccess("webdav", ...).
type WebDAVServer struct {
	server     *httptest.Server
	guard      *ZeroUnpackTrapGuard
	rootPrefix string

	rootEmpty     atomic.Bool
	mu            sync.RWMutex
	files         map[string][]byte // clean relative paths under rootPrefix, e.g. "SeriesA/Vol01.cbz"
	modTimes      map[string]time.Time
	zeroSizePaths map[string]bool
}

// NewWebDAVServer starts a guarded WebDAV httptest.Server serving files under rootPrefix.
func NewWebDAVServer(tb testing.TB, guard *ZeroUnpackTrapGuard, rootPrefix string, initialFiles map[string][]byte) *WebDAVServer {
	tb.Helper()
	cleanPrefix := "/" + strings.Trim(strings.ReplaceAll(rootPrefix, "\\", "/"), "/")
	if cleanPrefix == "/" {
		cleanPrefix = "/comics"
	}
	ws := &WebDAVServer{
		guard:         guard,
		rootPrefix:    cleanPrefix,
		files:         make(map[string][]byte, len(initialFiles)),
		modTimes:      make(map[string]time.Time, len(initialFiles)),
		zeroSizePaths: make(map[string]bool),
	}
	now := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	for rel, data := range initialFiles {
		cleanRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(rel, "\\", "/")), "/")
		ws.files[cleanRel] = bytes.Clone(data)
		ws.modTimes[cleanRel] = now
	}
	ws.server = httptest.NewServer(http.HandlerFunc(ws.serveHTTP))
	tb.Cleanup(ws.server.Close)
	return ws
}

// URL returns the base URL of the mock WebDAV server.
func (ws *WebDAVServer) URL() string { return ws.server.URL }

// RootPath returns the configured WebDAV root path (e.g. "/comics").
func (ws *WebDAVServer) RootPath() string { return ws.rootPrefix }

// SetRootEmpty toggles whether PROPFIND on the root returns 0 children (simulating an empty mount).
func (ws *WebDAVServer) SetRootEmpty(empty bool) { ws.rootEmpty.Store(empty) }

// SetZeroSizePaths configures specific relative paths to report getcontentlength=0 in PROPFIND
// while still reporting the real Content-Length on HEAD (simulating virtual cold WebDAV mounts).
func (ws *WebDAVServer) SetZeroSizePaths(relPaths ...string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	for _, rel := range relPaths {
		cleanRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(rel, "\\", "/")), "/")
		ws.zeroSizePaths[cleanRel] = true
	}
}

// PutFile adds or replaces an archive fixture at relPath under RootPath.
func (ws *WebDAVServer) PutFile(relPath string, data []byte) {
	cleanRel := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(relPath, "\\", "/")), "/")
	ws.mu.Lock()
	ws.files[cleanRel] = bytes.Clone(data)
	ws.modTimes[cleanRel] = time.Now().UTC()
	ws.mu.Unlock()
}

func (ws *WebDAVServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	reqPath := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
	switch r.Method {
	case "PROPFIND":
		ws.handlePropfind(w, r, reqPath)
	case http.MethodHead:
		rel, ok := ws.trimRoot(reqPath)
		if !ok {
			http.NotFound(w, r)
			return
		}
		ws.mu.RLock()
		data, exists := ws.files[rel]
		mod := ws.modTimes[rel]
		ws.mu.RUnlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Header().Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if err := ws.guard.RecordAccess(SourceWebDAV, r.Method, reqPath, "range="+r.Header.Get("Range")); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		rel, ok := ws.trimRoot(reqPath)
		if !ok {
			http.NotFound(w, r)
			return
		}
		ws.mu.RLock()
		data, exists := ws.files[rel]
		mod := ws.modTimes[rel]
		ws.mu.RUnlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, path.Base(rel), mod, bytes.NewReader(data))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (ws *WebDAVServer) trimRoot(reqPath string) (string, bool) {
	if reqPath == ws.rootPrefix {
		return "", true
	}
	prefix := ws.rootPrefix + "/"
	if !strings.HasPrefix(reqPath, prefix) {
		return "", false
	}
	return strings.TrimPrefix(reqPath, prefix), true
}

func (ws *WebDAVServer) handlePropfind(w http.ResponseWriter, r *http.Request, reqPath string) {
	relDir, ok := ws.trimRoot(reqPath)
	if !ok {
		http.NotFound(w, r)
		return
	}
	childDirs := make(map[string]time.Time)
	type fileEntry struct {
		name string
		size int
		mod  time.Time
	}
	var childFiles []fileEntry

	if !(relDir == "" && ws.rootEmpty.Load()) {
		ws.mu.RLock()
		for rel, data := range ws.files {
			mod := ws.modTimes[rel]
			var rem string
			if relDir == "" {
				rem = rel
			} else if strings.HasPrefix(rel, relDir+"/") {
				rem = strings.TrimPrefix(rel, relDir+"/")
			} else {
				continue
			}
			if idx := strings.IndexByte(rem, '/'); idx >= 0 {
				sub := rem[:idx]
				if mod.After(childDirs[sub]) {
					childDirs[sub] = mod
				}
			} else if rem != "" {
				reportedSize := len(data)
				if ws.zeroSizePaths[rel] {
					reportedSize = 0
				}
				childFiles = append(childFiles, fileEntry{name: rem, size: reportedSize, mod: mod})
			}
		}
		ws.mu.RUnlock()
	}

	dirHref := encodeDAVPath(reqPath)
	if !strings.HasSuffix(dirHref, "/") {
		dirHref += "/"
	}
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="utf-8"?><d:multistatus xmlns:d="DAV:">`)
	fmt.Fprintf(&sb, `<d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`, xmlEscape(dirHref))

	dirNames := make([]string, 0, len(childDirs))
	for name := range childDirs {
		dirNames = append(dirNames, name)
	}
	slices.Sort(dirNames)
	for _, name := range dirNames {
		href := encodeDAVPath(path.Join(reqPath, name)) + "/"
		mod := childDirs[name].UTC().Format(http.TimeFormat)
		fmt.Fprintf(&sb, `<d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype><d:collection/></d:resourcetype><d:getlastmodified>%s</d:getlastmodified></d:prop></d:propstat></d:response>`, xmlEscape(href), xmlEscape(mod))
	}

	slices.SortFunc(childFiles, func(a, b fileEntry) int { return strings.Compare(a.name, b.name) })
	for _, f := range childFiles {
		href := encodeDAVPath(path.Join(reqPath, f.name))
		mod := f.mod.UTC().Format(http.TimeFormat)
		fmt.Fprintf(&sb, `<d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop><d:resourcetype/><d:getcontentlength>%d</d:getcontentlength><d:getetag>"v-%d"</d:getetag><d:getlastmodified>%s</d:getlastmodified></d:prop></d:propstat></d:response>`,
			xmlEscape(href), f.size, f.size, xmlEscape(mod))
	}
	sb.WriteString(`</d:multistatus>`)

	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusMultiStatus)
	_, _ = io.WriteString(w, sb.String())
}

func encodeDAVPath(p string) string {
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		if seg != "" {
			parts[i] = url.PathEscape(seg)
		}
	}
	return strings.Join(parts, "/")
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// OneOneFiveMock simulates the 115 OpenAPI metadata endpoints (HTTPS via a local
// TLS server) alongside a plain-HTTP direct-link download trap server.
// Directory listings (/open/folder/get_info, /open/ufile/files) are allowed
// while armed; /open/ufile/downurl and /download/* trigger guard.RecordAccess.
type OneOneFiveMock struct {
	apiServer      *httptest.Server
	downloadServer *httptest.Server
	guard          *ZeroUnpackTrapGuard
	rootCID        string

	rootEmpty atomic.Bool
	mu        sync.RWMutex
	folders   map[string]mock115Folder
	files     map[string]mock115File
	byPick    map[string]string // pickCode -> fid
}

type mock115Folder struct {
	CID      string
	ParentID string
	Name     string
	UTime    int64
}

type mock115File struct {
	FID      string
	ParentID string
	PickCode string
	Name     string
	SHA1     string
	Data     []byte
	UTime    int64
}

var defaultTransportSwapMu sync.Mutex

// NewOneOneFiveMock starts a guarded 115 API + direct-download mock server pair.
func NewOneOneFiveMock(tb testing.TB, guard *ZeroUnpackTrapGuard, rootCID, rootName string) *OneOneFiveMock {
	tb.Helper()
	now := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC).Unix()
	m := &OneOneFiveMock{
		guard:   guard,
		rootCID: rootCID,
		folders: map[string]mock115Folder{
			rootCID: {CID: rootCID, ParentID: "0", Name: rootName, UTime: now},
		},
		files:  make(map[string]mock115File),
		byPick: make(map[string]string),
	}
	m.apiServer = httptest.NewTLSServer(http.HandlerFunc(m.serveAPI))
	m.downloadServer = httptest.NewServer(http.HandlerFunc(m.serveDownload))
	tb.Cleanup(func() {
		m.downloadServer.Close()
		m.apiServer.Close()
	})
	return m
}

// SetRootEmpty toggles whether listing RootCID returns 0 entries (simulating auth/mount glitch).
func (m *OneOneFiveMock) SetRootEmpty(empty bool) { m.rootEmpty.Store(empty) }

// AddDir registers a virtual 115 folder.
func (m *OneOneFiveMock) AddDir(parentCID, cid, name string) {
	m.mu.Lock()
	m.folders[cid] = mock115Folder{
		CID:      cid,
		ParentID: parentCID,
		Name:     name,
		UTime:    time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC).Unix(),
	}
	m.mu.Unlock()
}

// AddFile registers a virtual 115 archive file.
func (m *OneOneFiveMock) AddFile(parentCID, fid, pickCode, name, sha1 string, data []byte) {
	m.mu.Lock()
	m.files[fid] = mock115File{
		FID:      fid,
		ParentID: parentCID,
		PickCode: pickCode,
		Name:     name,
		SHA1:     sha1,
		Data:     bytes.Clone(data),
		UTime:    time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC).Unix(),
	}
	m.byPick[pickCode] = fid
	m.mu.Unlock()
}

// NewClient constructs a real *oneonefive.Client whose cloned HTTP transport routes
// proapi.115.com / passportapi.115.com calls to this local mock TLS server without
// modifying production oneonefive code or leaving http.DefaultTransport altered.
func (m *OneOneFiveMock) NewClient(tb testing.TB, store *database.Store, logger *slog.Logger) *oneonefive.Client {
	tb.Helper()
	ctx := tb.Context()
	if err := store.SaveAccount(ctx, "mock-115-access-token", "mock-115-refresh-token"); err != nil {
		tb.Fatalf("SaveAccount: %v", err)
	}
	if err := store.SetSetting(ctx, "api_rate_per_second", "100"); err != nil {
		tb.Fatalf("SetSetting(api_rate_per_second): %v", err)
	}
	if err := store.SetSetting(ctx, "api_rate_burst", "20"); err != nil {
		tb.Fatalf("SetSetting(api_rate_burst): %v", err)
	}

	apiAddr := m.apiServer.Listener.Addr().String()
	dialer := &net.Dialer{Timeout: 5 * time.Second}

	defaultTransportSwapMu.Lock()
	origTransport := http.DefaultTransport
	var patched *http.Transport
	if dt, ok := origTransport.(*http.Transport); ok {
		patched = dt.Clone()
	} else {
		patched = &http.Transport{}
	}
	patched.Proxy = nil
	patched.ForceAttemptHTTP2 = false
	patched.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	patched.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && (host == "proapi.115.com" || host == "passportapi.115.com") {
			return dialer.DialContext(ctx, network, apiAddr)
		}
		return nil, fmt.Errorf("mock 115 transport blocked unexpected host %q", addr)
	}
	patched.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && (host == "proapi.115.com" || host == "passportapi.115.com") {
			rawConn, err := dialer.DialContext(ctx, network, apiAddr)
			if err != nil {
				return nil, err
			}
			tlsConn := tls.Client(rawConn, &tls.Config{InsecureSkipVerify: true})
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				_ = rawConn.Close()
				return nil, err
			}
			return tlsConn, nil
		}
		return nil, fmt.Errorf("mock 115 transport blocked unexpected TLS host %q", addr)
	}
	http.DefaultTransport = patched
	client := oneonefive.New(store, logger)
	http.DefaultTransport = origTransport
	defaultTransportSwapMu.Unlock()

	return client
}

func (m *OneOneFiveMock) serveAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/open/folder/get_info":
		fid := strings.TrimSpace(r.URL.Query().Get("file_id"))
		m.mu.RLock()
		folder, ok := m.folders[fid]
		m.mu.RUnlock()
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "code": 990002, "message": "not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": map[string]any{
				"file_id":       folder.CID,
				"file_name":     folder.Name,
				"file_category": "0",
				"utime":         fmt.Sprintf("%d", folder.UTime),
				"paths":         []map[string]string{{"file_id": "0", "file_name": "根目录"}},
			},
		})
	case "/open/ufile/files":
		cid := strings.TrimSpace(r.URL.Query().Get("cid"))
		var items []map[string]any
		if !(cid == m.rootCID && m.rootEmpty.Load()) {
			m.mu.RLock()
			for _, dir := range m.folders {
				if dir.ParentID == cid && dir.CID != cid {
					items = append(items, map[string]any{
						"fid":  dir.CID,
						"pid":  dir.ParentID,
						"fc":   "0",
						"fn":   dir.Name,
						"upt":  dir.UTime,
						"uppt": dir.UTime,
						"fta":  "1",
					})
				}
			}
			for _, f := range m.files {
				if f.ParentID == cid {
					items = append(items, map[string]any{
						"fid":  f.FID,
						"pid":  f.ParentID,
						"fc":   "1",
						"fn":   f.Name,
						"pc":   f.PickCode,
						"sha1": f.SHA1,
						"fs":   int64(len(f.Data)),
						"upt":  f.UTime,
						"uppt": f.UTime,
						"fta":  "1",
					})
				}
			}
			m.mu.RUnlock()
		}
		slices.SortFunc(items, func(a, b map[string]any) int {
			return strings.Compare(fmt.Sprint(a["fn"]), fmt.Sprint(b["fn"]))
		})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"count": len(items),
			"data":  items,
		})
	case "/open/ufile/downurl":
		_ = r.ParseForm()
		pickCode := strings.TrimSpace(r.FormValue("pick_code"))
		if err := m.guard.RecordAccess(SourceOneOneFive, "DownURL", "115:downurl:"+pickCode, ""); err != nil {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "code": 403, "message": err.Error()})
			return
		}
		m.mu.RLock()
		fid, ok := m.byPick[pickCode]
		file := m.files[fid]
		m.mu.RUnlock()
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": false, "code": 990002, "message": "file not found"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"data": map[string]any{
				fid: map[string]any{
					"file_name": file.Name,
					"file_size": int64(len(file.Data)),
					"pick_code": file.PickCode,
					"sha1":      file.SHA1,
					"url": map[string]any{
						"url": m.downloadServer.URL + "/download/" + fid,
					},
				},
			},
		})
	default:
		http.NotFound(w, r)
	}
}

func (m *OneOneFiveMock) serveDownload(w http.ResponseWriter, r *http.Request) {
	if err := m.guard.RecordAccess(SourceOneOneFive, "DownloadRange", r.URL.Path, "range="+r.Header.Get("Range")); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	fid := strings.TrimPrefix(r.URL.Path, "/download/")
	m.mu.RLock()
	file, ok := m.files[fid]
	m.mu.RUnlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, file.Name, time.Unix(file.UTime, 0).UTC(), bytes.NewReader(file.Data))
}
