// Embedded shelf UI JS/CSS asset concatenation, hashing, and precompressed response serving.
// INVARIANT(§6.1)

package httpserver

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type uiAsset struct {
	data     []byte
	gzipData []byte
	etag     string
}

const immutableStaticCache = "public, max-age=31536000, immutable"

var (
	embeddedUIAssets     sync.Map
	embeddedReaderAssets sync.Map
	shelfAssetHashes     = loadShelfAssetHashes()
	shelfHTML            = loadShelfHTML()
	readerHTML           = loadReaderHTML()
	faviconAsset         = loadStaticAsset("static/ui/mangaalpha-icon.png", "image/png")
	webCSSAsset          = loadStaticAsset("static/web.css", "text/css; charset=utf-8")
)

func loadStaticAsset(embedPath, contentType string) uiAsset {
	data, err := staticFiles.ReadFile(embedPath)
	if err != nil {
		return uiAsset{}
	}
	return newUIAsset(data, contentType)
}

func shortAssetHash(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:6])
}

func rewriteAppCSS(data []byte, fontHash string) []byte {
	if fontHash == "" {
		return data
	}
	return bytes.ReplaceAll(
		data,
		[]byte(`url("/ui/codename-subset.woff2")`),
		[]byte(`url("/ui/codename-subset.woff2?v=`+fontHash+`")`),
	)
}

func readShelfAppJSFromFS(fsys fs.FS) ([]byte, error) {
	if entries, err := fs.ReadDir(fsys, "static/ui/src"); err == nil {
		var names []string
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasSuffix(name, ".js") {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			var buf bytes.Buffer
			for i, name := range names {
				chunk, err := fs.ReadFile(fsys, "static/ui/src/"+name)
				if err != nil {
					return nil, err
				}
				if i > 0 {
					buf.WriteByte('\n')
				}
				buf.Write(chunk)
			}
			return buf.Bytes(), nil
		}
	}
	return fs.ReadFile(fsys, "static/ui/app.js")
}

func readShelfAppJS() ([]byte, error) {
	return readShelfAppJSFromFS(staticFiles)
}

func readShelfAppCSSFromFS(fsys fs.FS) ([]byte, error) {
	base, err := fs.ReadFile(fsys, "static/ui/app.css")
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(fsys, "static/ui/css")
	if err != nil {
		return base, nil
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if name := entry.Name(); strings.HasSuffix(name, ".css") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return base, nil
	}
	slices.Sort(names)
	var buf bytes.Buffer
	buf.Write(base)
	for _, name := range names {
		chunk, err := fs.ReadFile(fsys, "static/ui/css/"+name)
		if err != nil {
			return nil, err
		}
		buf.WriteByte('\n')
		buf.Write(chunk)
	}
	return buf.Bytes(), nil
}

func readShelfAppCSS() ([]byte, error) {
	return readShelfAppCSSFromFS(staticFiles)
}

func loadShelfAssetHashes() map[string]string {
	hashes := make(map[string]string, 7)
	for _, name := range []string{
		"codename-subset.woff2",
		"mangaalpha-icon.png",
		"mangaalpha-icon-dark.png",
	} {
		if data, err := staticFiles.ReadFile("static/ui/" + name); err == nil {
			hashes[name] = shortAssetHash(data)
		}
	}
	if data, err := readShelfAppJS(); err == nil {
		hashes["app.js"] = shortAssetHash(data)
	}
	if data, err := readShelfAppCSS(); err == nil {
		data = rewriteAppCSS(data, hashes["codename-subset.woff2"])
		hashes["app.css"] = shortAssetHash(data)
	}
	return hashes
}

func loadShelfHTML() uiAsset {
	data, _ := staticFiles.ReadFile("static/ui/app.html")
	html := string(data)
	for _, name := range []string{
		"app.css",
		"app.js",
		"mangaalpha-icon.png",
		"mangaalpha-icon-dark.png",
	} {
		hash := shelfAssetHashes[name]
		if hash == "" {
			continue
		}
		url := "/ui/" + name
		html = strings.ReplaceAll(html, url+`"`, url+"?v="+hash+`"`)
		html = strings.ReplaceAll(html, url+`'`, url+"?v="+hash+`'`)
	}
	return newUIAsset([]byte(html), "text/html; charset=utf-8")
}

func loadReaderHTML() uiAsset {
	data, err := staticFiles.ReadFile("static/reader_dist/index.html")
	if err != nil {
		return uiAsset{}
	}
	return newUIAsset(data, "text/html; charset=utf-8")
}

func compressBestGzip(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil
	}
	if _, err := gz.Write(data); err != nil {
		return nil
	}
	if err := gz.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(data) {
		return nil
	}
	return buf.Bytes()
}

func newUIAsset(data []byte, contentType string) uiAsset {
	sum := sha256.Sum256(data)
	var gzipData []byte
	if isCompressibleContentType(contentType) {
		gzipData = compressBestGzip(data)
	}
	return uiAsset{
		data:     data,
		gzipData: gzipData,
		etag:     fmt.Sprintf(`"sha256-%x"`, sum[:8]),
	}
}

func loadCachedStaticAsset(cache *sync.Map, cacheKey, embedPath, contentType string, transform func([]byte) []byte) (uiAsset, error) {
	if cached, ok := cache.Load(cacheKey); ok {
		return cached.(uiAsset), nil
	}
	data, err := staticFiles.ReadFile(embedPath)
	if err != nil {
		return uiAsset{}, err
	}
	if transform != nil {
		data = transform(data)
	}
	asset := newUIAsset(data, contentType)
	cached, _ := cache.LoadOrStore(cacheKey, asset)
	return cached.(uiAsset), nil
}

func loadUIAsset(name string) (uiAsset, error) {
	if name == "app.js" || name == "app.css" {
		if cached, ok := embeddedUIAssets.Load(name); ok {
			return cached.(uiAsset), nil
		}
		var (
			data []byte
			err  error
		)
		if name == "app.js" {
			data, err = readShelfAppJS()
		} else {
			data, err = readShelfAppCSS()
			if err == nil {
				data = rewriteAppCSS(data, shelfAssetHashes["codename-subset.woff2"])
			}
		}
		if err != nil {
			return uiAsset{}, err
		}
		asset := newUIAsset(data, staticContentType(name))
		cached, _ := embeddedUIAssets.LoadOrStore(name, asset)
		return cached.(uiAsset), nil
	}
	return loadCachedStaticAsset(&embeddedUIAssets, name, "static/ui/"+name, staticContentType(name), nil)
}

func loadReaderAsset(rel string) (uiAsset, error) {
	if !fs.ValidPath(rel) {
		return uiAsset{}, fs.ErrInvalid
	}
	return loadCachedStaticAsset(&embeddedReaderAssets, rel, "static/reader_dist/"+rel, staticContentType(rel), nil)
}

func serveValidatedAsset(w http.ResponseWriter, r *http.Request, asset uiAsset, cacheControl string) {
	etag := asset.etag
	if acceptsGzip(r) && isCompressibleContentType(w.Header().Get("Content-Type")) {
		etag = "W/" + etag
	}
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", etag)
	if matchesETag(r, etag, true) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if acceptsGzip(r) && len(asset.gzipData) > 0 {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(asset.gzipData)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(asset.gzipData)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(asset.data)
}

func matchesETag(r *http.Request, etag string, allowGzipSuffix bool) bool {
	expected := strings.TrimPrefix(etag, "W/")
	for _, list := range r.Header.Values("If-None-Match") {
		for tag := range strings.SplitSeq(list, ",") {
			tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
			if allowGzipSuffix && strings.HasSuffix(tag, `-gzip"`) {
				tag = strings.TrimSuffix(tag, `-gzip"`) + `"`
			}
			if tag == "*" || tag == expected {
				return true
			}
		}
	}
	return false
}

func staticContentType(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".ttf":
		return "font/ttf"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".ico":
		return "image/x-icon"
	case ".wasm":
		return "application/wasm"
	case ".webmanifest":
		return "application/manifest+json"
	default:
		return ""
	}
}

func setStaticContentType(w http.ResponseWriter, rel string) {
	if ct := staticContentType(rel); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
}
