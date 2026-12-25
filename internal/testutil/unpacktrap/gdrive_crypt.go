// Google Drive mock server with armed alt=media zero-unpack trap and real
// Rclone Crypt test fixture encryption helper.
// INVARIANT(§5.1)

package unpacktrap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
)

// GDriveFileFixture describes a file placed into GDriveMock.
type GDriveFileFixture struct {
	RelPath     string // forward-slash path relative to Drive root, e.g. "SeriesA/Vol01.cbz"
	FileID      string // optional stable target file ID (auto-generated when empty)
	ResourceKey string // optional Google Drive resourceKey
	AsShortcut  bool   // when true, listed as a Drive shortcut dereferencing to FileID
	Data        []byte
}

type gdriveMockNode struct {
	id          string
	name        string
	parentID    string
	isDir       bool
	isGDoc      bool
	isShortcut  bool
	targetID    string
	resourceKey string
	data        []byte
	modTime     string
}

// GDriveMock simulates Google Drive v3 metadata endpoints (files.list, files.get, /about)
// alongside an armed alt=media byte-read trap guarded by ZeroUnpackTrapGuard.
// It exposes both plain HTTP (for direct netguard fileId Range tests) and a local
// TLS + HTTP CONNECT proxy (so upstream rclone/backend/drive ListR runs 100% offline).
type GDriveMock struct {
	guard     *ZeroUnpackTrapGuard
	httpSrv   *httptest.Server
	tlsSrv    *httptest.Server
	proxySrv  *httptest.Server
	rootEmpty atomic.Bool

	mu       sync.RWMutex
	nodes    map[string]*gdriveMockNode   // nodeID -> node
	children map[string][]*gdriveMockNode // parentID -> children
	dirs     map[string]string            // relDir -> dirID
}

// NewGDriveMock creates a guarded offline Google Drive v3 mock populated with fixtures.
func NewGDriveMock(tb testing.TB, guard *ZeroUnpackTrapGuard, fixtures []GDriveFileFixture, includeGDoc bool) *GDriveMock {
	tb.Helper()
	m := &GDriveMock{
		guard:    guard,
		nodes:    make(map[string]*gdriveMockNode),
		children: make(map[string][]*gdriveMockNode),
		dirs:     map[string]string{"": "gd-root"},
	}
	m.nodes["gd-root"] = &gdriveMockNode{
		id:      "gd-root",
		name:    "My Drive",
		isDir:   true,
		modTime: "2026-03-01T12:00:00Z",
	}
	for i, fx := range fixtures {
		m.AddFile(fx, i+1)
	}
	if includeGDoc {
		doc := &gdriveMockNode{
			id:       "gd-native-doc-1",
			name:     "NativeNotes",
			parentID: "gd-root",
			isGDoc:   true,
			modTime:  "2026-03-01T12:00:00Z",
		}
		m.nodes[doc.id] = doc
		m.children["gd-root"] = append(m.children["gd-root"], doc)
	}

	handler := http.HandlerFunc(m.serveHTTP)
	m.httpSrv = httptest.NewServer(handler)
	m.tlsSrv = httptest.NewTLSServer(handler)
	m.proxySrv = startGDriveConnectProxy(m.tlsSrv.Listener.Addr().String())
	tb.Cleanup(func() {
		m.proxySrv.Close()
		m.tlsSrv.Close()
		m.httpSrv.Close()
	})
	return m
}

// AddFile adds a file (and its parent directories) to the mock Drive hierarchy.
func (m *GDriveMock) AddFile(fx GDriveFileFixture, seq int) {
	cleanRel := strings.Trim(strings.ReplaceAll(fx.RelPath, "\\", "/"), "/")
	if cleanRel == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	dirRel := path.Dir(cleanRel)
	if dirRel == "." {
		dirRel = ""
	}
	parentID := m.ensureDirLocked(dirRel)
	fileID := strings.TrimSpace(fx.FileID)
	if fileID == "" {
		fileID = fmt.Sprintf("gd-file-%d", seq)
	}
	name := path.Base(cleanRel)
	targetNode := &gdriveMockNode{
		id:          fileID,
		name:        name,
		parentID:    parentID,
		resourceKey: strings.TrimSpace(fx.ResourceKey),
		data:        bytes.Clone(fx.Data),
		modTime:     "2026-03-01T12:00:00Z",
	}
	m.nodes[fileID] = targetNode
	if fx.AsShortcut {
		scID := "gd-shortcut-" + fileID
		scNode := &gdriveMockNode{
			id:          scID,
			name:        name,
			parentID:    parentID,
			isShortcut:  true,
			targetID:    fileID,
			resourceKey: targetNode.resourceKey,
			modTime:     targetNode.modTime,
		}
		m.nodes[scID] = scNode
		m.children[parentID] = append(m.children[parentID], scNode)
	} else {
		m.children[parentID] = append(m.children[parentID], targetNode)
	}
}

func (m *GDriveMock) ensureDirLocked(dirRel string) string {
	if id, ok := m.dirs[dirRel]; ok {
		return id
	}
	parentRel := path.Dir(dirRel)
	if parentRel == "." {
		parentRel = ""
	}
	parentID := m.ensureDirLocked(parentRel)
	dirID := fmt.Sprintf("gd-dir-%d", len(m.dirs)+1)
	node := &gdriveMockNode{
		id:       dirID,
		name:     path.Base(dirRel),
		parentID: parentID,
		isDir:    true,
		modTime:  "2026-03-01T12:00:00Z",
	}
	m.dirs[dirRel] = dirID
	m.nodes[dirID] = node
	m.children[parentID] = append(m.children[parentID], node)
	return dirID
}

// SetRootEmpty toggles whether listing the Drive root returns 0 items (simulating auth/folder outage).
func (m *GDriveMock) SetRootEmpty(empty bool) { m.rootEmpty.Store(empty) }

// ManagerOption returns a gdrive.Option wiring gdrive.Manager to this offline mock.
func (m *GDriveMock) ManagerOption() gdrive.Option {
	return gdrive.WithEndpointsForTest(
		m.httpSrv.URL+"/drive/v3",
		m.httpSrv.URL+"/oauth2/auth",
		m.httpSrv.URL+"/oauth2/v4/token",
		m.proxySrv.URL,
		true,
	)
}

func (m *GDriveMock) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/token") {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{ //nolint:gosec // Offline mock OAuth response for test harness.
			"access_token": "mock-gd-access-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
		return
	}
	if strings.HasSuffix(r.URL.Path, "/about") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user":{"emailAddress":"mock@example.invalid"}}`))
		return
	}
	if idx := strings.Index(r.URL.Path, "/files/"); idx >= 0 {
		fileID := strings.TrimPrefix(r.URL.Path[idx+len("/files/"):], "/")
		if r.URL.Query().Get("alt") == "media" {
			if err := m.guard.RecordAccess(SourceGDrive, "alt=media", "gdrive:"+fileID, "range="+r.Header.Get("Range")); err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			m.mu.RLock()
			node, ok := m.nodes[fileID]
			m.mu.RUnlock()
			if !ok || node.isDir || node.isGDoc {
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, node.name, time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC), bytes.NewReader(node.data))
			return
		}
		if fileID == "root" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"gd-root","name":"My Drive","mimeType":"application/vnd.google-apps.folder"}`))
			return
		}
		m.mu.RLock()
		node, ok := m.nodes[fileID]
		m.mu.RUnlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(m.encodeDriveFile(node))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/files") {
		q := r.URL.Query().Get("q")
		m.mu.RLock()
		var out []map[string]any
		parentIDs := make([]string, 0, len(m.children))
		for pid := range m.children {
			parentIDs = append(parentIDs, pid)
		}
		slices.Sort(parentIDs)
		for _, pid := range parentIDs {
			if !strings.Contains(q, "'"+pid+"' in parents") {
				continue
			}
			if pid == "gd-root" && m.rootEmpty.Load() {
				continue
			}
			for _, child := range m.children[pid] {
				out = append(out, m.encodeDriveFile(child))
			}
		}
		m.mu.RUnlock()
		if out == nil {
			out = []map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"files": out})
		return
	}
	http.NotFound(w, r)
}

func (m *GDriveMock) encodeDriveFile(node *gdriveMockNode) map[string]any {
	item := map[string]any{
		"id":           node.id,
		"name":         node.name,
		"parents":      []string{node.parentID},
		"modifiedTime": node.modTime,
	}
	if node.resourceKey != "" {
		item["resourceKey"] = node.resourceKey
	}
	switch {
	case node.isDir:
		item["mimeType"] = "application/vnd.google-apps.folder"
	case node.isGDoc:
		item["mimeType"] = "application/vnd.google-apps.document"
	case node.isShortcut:
		item["mimeType"] = "application/vnd.google-apps.shortcut"
		item["shortcutDetails"] = map[string]any{
			"targetId":       node.targetID,
			"targetMimeType": "application/zip",
		}
	default:
		item["mimeType"] = "application/zip"
		item["size"] = fmt.Sprintf("%d", len(node.data))
		item["md5Checksum"] = "d41d8cd98f00b204e9800998ecf8427e"
	}
	return item
}

func startGDriveConnectProxy(targetAddr string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		up, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		clientConn, _, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(up, clientConn)
			_ = up.Close()
		}()
		go func() {
			_, _ = io.Copy(clientConn, up)
			_ = clientConn.Close()
		}()
	}))
}

// EncryptFixtureTreeWithRcloneCrypt encrypts a map of logical relative paths -> plaintext archive
// bytes using real upstream rclone crypt.Cipher via internal/cryptwrap.
// It returns encrypted relative paths -> ciphertext bytes plus the normalized obscured Config.
func EncryptFixtureTreeWithRcloneCrypt(
	tb testing.TB,
	cfg cryptwrap.Config,
	passwordsObscured bool,
	plainFiles map[string][]byte,
) (map[string][]byte, cryptwrap.Config) {
	tb.Helper()
	normCfg, err := cryptwrap.ValidateAndNormalizeConfig(cfg, passwordsObscured)
	if err != nil {
		tb.Fatalf("ValidateAndNormalizeConfig: %v", err)
	}
	dec, err := cryptwrap.NewDecorator(normCfg)
	if err != nil {
		tb.Fatalf("NewDecorator: %v", err)
	}
	out := make(map[string][]byte, len(plainFiles))
	for rel, data := range plainFiles {
		cleanRel := strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
		encRel := dec.Cipher().EncryptFileName(cleanRel)
		rc, err := dec.Cipher().EncryptData(bytes.NewReader(data))
		if err != nil {
			tb.Fatalf("EncryptData(%s): %v", rel, err)
		}
		encBytes, err := io.ReadAll(rc)
		if err != nil {
			tb.Fatalf("ReadAll encrypted(%s): %v", rel, err)
		}
		out[encRel] = encBytes
	}
	return out, normCfg
}
