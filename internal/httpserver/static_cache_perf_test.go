package httpserver

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func gunzipBytes(t *testing.T, compressed []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("gzip ReadAll: %v", err)
	}
	return out
}

func gzipWithLevelBytes(t *testing.T, raw []byte, level int) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, level)
	if err != nil {
		t.Fatalf("gzip.NewWriterLevel(%d): %v", level, err)
	}
	if _, err := gw.Write(raw); err != nil {
		t.Fatalf("gzip Write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func TestPrecompressedStaticAssetsAndSizes(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)

	request := func(method, path, encoding string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.SetBasicAuth("owner", v33TestPassword)
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		return f.serve(t, req, http.StatusOK)
	}

	compressiblePaths := []string{
		"/",
		"/ui/app.js",
		"/ui/app.css",
	}

	rawSizes := make(map[string]int, len(compressiblePaths))
	gzSizes := make(map[string]int, len(compressiblePaths))
	bestSpeedSizes := make(map[string]int, len(compressiblePaths))

	for _, p := range compressiblePaths {
		plain := request(http.MethodGet, p, "")
		if plain.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s uncompressed unexpectedly had Content-Encoding=%q", p, plain.Header().Get("Content-Encoding"))
		}
		if plain.Header().Get("Content-Length") != strconv.Itoa(plain.Body.Len()) {
			t.Fatalf("%s uncompressed Content-Length=%q, body=%d", p, plain.Header().Get("Content-Length"), plain.Body.Len())
		}

		gz := request(http.MethodGet, p, "gzip")
		if gz.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s gzip Content-Encoding=%q", p, gz.Header().Get("Content-Encoding"))
		}
		if gz.Header().Get("Content-Length") != strconv.Itoa(gz.Body.Len()) {
			t.Fatalf("%s gzip Content-Length=%q, body=%d", p, gz.Header().Get("Content-Length"), gz.Body.Len())
		}
		if !strings.Contains(gz.Header().Get("Vary"), "Accept-Encoding") {
			t.Fatalf("%s gzip Vary=%q", p, gz.Header().Get("Vary"))
		}
		if !strings.HasPrefix(gz.Header().Get("ETag"), `W/"sha256-`) {
			t.Fatalf("%s gzip ETag=%q, want weak ETag", p, gz.Header().Get("ETag"))
		}
		decoded := gunzipBytes(t, gz.Body.Bytes())
		if !bytes.Equal(decoded, plain.Body.Bytes()) {
			t.Fatalf("%s gunzipped body (%d B) differs from plain body (%d B)", p, len(decoded), plain.Body.Len())
		}

		rawSizes[p] = plain.Body.Len()
		gzSizes[p] = gz.Body.Len()
		bestSpeedSizes[p] = len(gzipWithLevelBytes(t, plain.Body.Bytes(), gzip.BestSpeed))
	}

	combinedBestSpeed := bestSpeedSizes["/ui/app.js"] + bestSpeedSizes["/ui/app.css"]
	combinedBestCompression := gzSizes["/ui/app.js"] + gzSizes["/ui/app.css"]
	t.Logf("app.js+app.css gzip sizes: BestSpeed=%d B (%.2f KiB), BestCompression=%d B (%.2f KiB); raw=%d B",
		combinedBestSpeed, float64(combinedBestSpeed)/1024,
		combinedBestCompression, float64(combinedBestCompression)/1024,
		rawSizes["/ui/app.js"]+rawSizes["/ui/app.css"],
	)
	// Budget increased from 185 KiB -> 210 KiB (v3.4~v3.8) -> 220 KiB (v3.9~v4.1) -> 235 KiB (v4.2)
	// -> 245 KiB (v4.5.1) -> 260 KiB (v4.7.0) -> 275 KiB (v4.8.0) -> 295 KiB (v4.10.0 M1/M2)
	// -> 410 KiB (v4.10.0 M3) -> 425 KiB (v4.12.0) -> 445 KiB (v4.13.0) to accommodate Official Feedback Center UI,
	// conditional external ingest logs, metadata chain dismissal controls, dual-theme Chromium 80+
	// CSS fallbacks, realtime watch modal/probe controls, CloudDrive2 PushMessage Sources card, 1A
	// cover-empty placeholder handling, bookshelf include/exclude multi-select + Top-20 tag picker,
	// admin library pill context menu, modal backdrop/Escape stack stabilization, retained user-data
	// vault & 115 burst controls, library-to-extmeta source & duplicate/ComicInfo export tools,
	// 3-place core_user badges + auto-telemetry toggle/preview modal, v4.10.0 Rclone Crypt, Google
	// Drive (with GDRIVE-PROXY-1), EhTagTranslation refresh, 31-admin-remote-mounts.js, the pluggable
	// MA.i18n runtime + full user/admin/error-code English dictionary shards (01-i18n-dict-en.js +
	// 01-i18n-dict-admin-en.js + 02-i18n-runtime.js), v4.11.0 52-page-favorites.js, v4.12.0
	// 03-android-download-bridge.js + 30c-library-cover-reextract.js + 45b-admin-cover-and-cache.js,
	// and v4.13.0 40b-admin-extmeta-bilingual.js + 26-virtual-chapters.js + 01b-i18n-dict-virtual-chapters-en.js
	// + static/ui/css/virtual-chapters.css (measured ~432.08 KiB).
	if combinedBestCompression >= 445*1024 {
		t.Fatalf("combined app.js + app.css gzipped size = %d B, want < %d B", combinedBestCompression, 445*1024)
	}
	if combinedBestCompression >= combinedBestSpeed {
		t.Fatalf("expected BestCompression (%d B) < BestSpeed (%d B)", combinedBestCompression, combinedBestSpeed)
	}

	// Non-compressible assets must not be gzipped even when Accept-Encoding: gzip is sent.
	for _, p := range []string{"/ui/mangaalpha-icon.png", "/ui/mangaalpha-icon-dark.png", "/ui/codename-subset.woff2"} {
		plain := request(http.MethodGet, p, "")
		gz := request(http.MethodGet, p, "gzip")
		if gz.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s non-compressible had Content-Encoding=%q", p, gz.Header().Get("Content-Encoding"))
		}
		if gz.Header().Get("Content-Length") != strconv.Itoa(plain.Body.Len()) {
			t.Fatalf("%s Content-Length=%q, want %d", p, gz.Header().Get("Content-Length"), plain.Body.Len())
		}
		if !bytes.Equal(gz.Body.Bytes(), plain.Body.Bytes()) {
			t.Fatalf("%s body mismatch with Accept-Encoding: gzip", p)
		}
		if strings.HasPrefix(gz.Header().Get("ETag"), "W/") {
			t.Fatalf("%s non-compressible should keep strong ETag, got %q", p, gz.Header().Get("ETag"))
		}
	}
}

func TestShelfHTMLAndCSSVersionedAssetLinks(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("owner", v33TestPassword)
		return f.serve(t, req, http.StatusOK)
	}

	hashOf := func(path string) string {
		rec := get(path)
		sum := sha256.Sum256(rec.Body.Bytes())
		return fmt.Sprintf("%x", sum[:6])
	}

	fontHash := hashOf("/ui/codename-subset.woff2")
	iconHash := hashOf("/ui/mangaalpha-icon.png")
	darkIconHash := hashOf("/ui/mangaalpha-icon-dark.png")
	appCSSBody := get("/ui/app.css").Body.String()
	appCSSHash := hashOf("/ui/app.css")
	appJSHash := hashOf("/ui/app.js")

	wantFontURL := `url("/ui/codename-subset.woff2?v=` + fontHash + `")`
	if !strings.Contains(appCSSBody, wantFontURL) {
		t.Fatalf("/ui/app.css missing rewritten font URL %s", wantFontURL)
	}
	if strings.Contains(appCSSBody, `url("/ui/codename-subset.woff2")`) {
		t.Fatalf("/ui/app.css still contains unversioned font URL")
	}

	html := get("/").Body.String()
	expectedHTMLSnippets := []string{
		`href="/ui/mangaalpha-icon.png?v=` + iconHash + `"`,
		`'/ui/mangaalpha-icon-dark.png?v=` + darkIconHash + `'`,
		`'/ui/mangaalpha-icon.png?v=` + iconHash + `'`,
		`href="/ui/app.css?v=` + appCSSHash + `"`,
		`src="/ui/app.js?v=` + appJSHash + `"`,
	}
	for _, snippet := range expectedHTMLSnippets {
		if !strings.Contains(html, snippet) {
			t.Errorf("served app.html missing %s", snippet)
		}
	}
}

func TestVersionedAssetsImmutableCacheAndConditionalRequests(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)

	request := func(user, path, encoding, inm string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if user != "" {
			req.SetBasicAuth(user, v33TestPassword)
		}
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		return f.serve(t, req, status)
	}

	assets := []struct {
		user string
		path string
	}{
		{"", "/ui/mangaalpha-icon.png"},
		{"", "/ui/mangaalpha-icon-dark.png"},
		{"", "/ui/codename-subset.woff2"},
		{"", "/ui/app.css"},
		{"", "/ui/app.js"},
	}

	for _, tc := range assets {
		t.Run(tc.path, func(t *testing.T) {
			raw := request(tc.user, tc.path, "", "", http.StatusOK)
			if raw.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("unversioned %s Cache-Control=%q, want no-cache", tc.path, raw.Header().Get("Cache-Control"))
			}
			sum := sha256.Sum256(raw.Body.Bytes())
			hash := fmt.Sprintf("%x", sum[:6])
			etag := raw.Header().Get("ETag")
			if etag == "" {
				t.Fatalf("missing ETag for %s", tc.path)
			}

			stale := request(tc.user, tc.path+"?v=stalehash0000", "", "", http.StatusOK)
			if stale.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("stale %s Cache-Control=%q, want no-cache", tc.path, stale.Header().Get("Cache-Control"))
			}

			immutable := request(tc.user, tc.path+"?v="+hash, "", "", http.StatusOK)
			if immutable.Header().Get("Cache-Control") != immutableStaticCache {
				t.Fatalf("versioned %s?v=%s Cache-Control=%q, want %q", tc.path, hash, immutable.Header().Get("Cache-Control"), immutableStaticCache)
			}
			if !bytes.Equal(immutable.Body.Bytes(), raw.Body.Bytes()) {
				t.Fatalf("versioned %s body differs from unversioned", tc.path)
			}

			for _, enc := range []string{"", "gzip"} {
				first := request(tc.user, tc.path+"?v="+hash, enc, "", http.StatusOK)
				notMod := request(tc.user, tc.path+"?v="+hash, enc, first.Header().Get("ETag"), http.StatusNotModified)
				if notMod.Body.Len() != 0 {
					t.Fatalf("304 response for %s (%s) had %d bytes", tc.path, enc, notMod.Body.Len())
				}
				if notMod.Header().Get("Cache-Control") != immutableStaticCache || notMod.Header().Get("ETag") != first.Header().Get("ETag") {
					t.Fatalf("304 headers for %s (%s) = %v", tc.path, enc, notMod.Header())
				}
			}
		})
	}
}

func TestEinkRetiredGuidePageAndRemovedAssets(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)

	req := httptest.NewRequest(http.MethodGet, "/eink", nil)
	req.SetBasicAuth("owner", v33TestPassword)
	res := f.serve(t, req, http.StatusOK)
	if ct := res.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("GET /eink Content-Type = %q, want text/html; charset=utf-8", ct)
	}
	if cc := res.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("GET /eink Cache-Control = %q, want private, no-store", cc)
	}
	body := res.Body.String()
	lower := strings.ToLower(body)
	for _, forbidden := range []string{"<script", "/eink/assets/", "/ui/eink-login", "<link"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("retired /eink guide page must not contain %q", forbidden)
		}
	}
	for _, want := range []string{`href="/?standard=1"`, "mangaalpha-eink.apk", "mangaalpha.koplugin"} {
		if !strings.Contains(body, want) {
			t.Fatalf("retired /eink guide page missing %q", want)
		}
	}

	for _, removed := range []struct {
		user string
		path string
	}{
		{"", "/ui/eink-login.css"},
		{"", "/ui/eink-login.js"},
		{"owner", "/eink/assets/eink.css"},
		{"owner", "/eink/assets/eink.js"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			r := httptest.NewRequest(method, removed.path, nil)
			if removed.user != "" {
				r.SetBasicAuth(removed.user, v33TestPassword)
			}
			f.serve(t, r, http.StatusNotFound)
		}
	}

	loginReq := httptest.NewRequest(http.MethodGet, "/login?redirect=/eink", nil)
	loginRes := f.serve(t, loginReq, http.StatusOK)
	if strings.Contains(loginRes.Body.String(), "/ui/eink-login") {
		t.Fatalf("/login?redirect=/eink must serve standard SPA, not retired eink-login assets")
	}
}

func TestStaticAssetsHEADRequests(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)

	paths := []string{
		"/",
		"/login",
		"/ui/app.js",
		"/ui/app.css",
		"/ui/mangaalpha-icon.png",
		"/ui/mangaalpha-icon-dark.png",
		"/ui/codename-subset.woff2",
	}

	for _, p := range paths {
		for _, enc := range []string{"", "gzip"} {
			getReq := httptest.NewRequest(http.MethodGet, p, nil)
			if p != "/login" {
				getReq.SetBasicAuth("owner", v33TestPassword)
			}
			if enc != "" {
				getReq.Header.Set("Accept-Encoding", enc)
			}
			getRes := f.serve(t, getReq, http.StatusOK)

			headReq := httptest.NewRequest(http.MethodHead, p, nil)
			if p != "/login" {
				headReq.SetBasicAuth("owner", v33TestPassword)
			}
			if enc != "" {
				headReq.Header.Set("Accept-Encoding", enc)
			}
			headRes := f.serve(t, headReq, http.StatusOK)
			if headRes.Body.Len() != 0 {
				t.Fatalf("HEAD %s (%s) wrote %d body bytes", p, enc, headRes.Body.Len())
			}
			for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Encoding", "ETag", "Cache-Control", "Vary"} {
				if headRes.Header().Get(hdr) != getRes.Header().Get(hdr) {
					t.Fatalf("HEAD %s (%s) header %s=%q, GET=%q", p, enc, hdr, headRes.Header().Get(hdr), getRes.Header().Get(hdr))
				}
			}

			condHead := httptest.NewRequest(http.MethodHead, p, nil)
			if p != "/login" {
				condHead.SetBasicAuth("owner", v33TestPassword)
			}
			if enc != "" {
				condHead.Header.Set("Accept-Encoding", enc)
			}
			condHead.Header.Set("If-None-Match", getRes.Header().Get("ETag"))
			condRes := f.serve(t, condHead, http.StatusNotModified)
			if condRes.Body.Len() != 0 {
				t.Fatalf("conditional HEAD %s (%s) wrote %d body bytes", p, enc, condRes.Body.Len())
			}
		}
	}
}

func TestReaderMissingAssetsAndPrecompressedServeValidatedAsset(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)

	// Missing paths under /reader/assets/, /reader/locales/, and /reader/models/ must return 404 for both GET and HEAD.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, p := range []string{"/reader/assets/missing.js", "/reader/locales/missing.json", "/reader/models/missing.wasm"} {
			req := httptest.NewRequest(method, p, nil)
			f.serve(t, req, http.StatusNotFound)
		}
	}

	if got := staticContentType("models/bubble_core.wasm"); got != "application/wasm" {
		t.Fatalf("expected application/wasm for .wasm assets, got %q", got)
	}
	if !isCompressibleContentType("application/wasm") {
		t.Fatal("expected application/wasm to be gzip-compressible")
	}

	// Verify serveValidatedAsset behavior directly for synthetic reader assets (immutable assets/* vs no-cache non-assets).
	asset := newUIAsset([]byte(strings.Repeat("console.log('reader-bundle');\n", 32)), staticContentType("assets/index.js"))
	if len(asset.gzipData) == 0 || len(asset.gzipData) >= len(asset.data) {
		t.Fatalf("expected compressible asset gzipData < raw (%d >= %d)", len(asset.gzipData), len(asset.data))
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/reader/assets/index.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	setStaticContentType(rec, "assets/index.js")
	serveValidatedAsset(rec, req, asset, immutableStaticCache)
	if rec.Code != http.StatusOK ||
		rec.Header().Get("Cache-Control") != immutableStaticCache ||
		rec.Header().Get("Content-Encoding") != "gzip" ||
		rec.Header().Get("Content-Length") != strconv.Itoa(len(asset.gzipData)) {
		t.Fatalf("unexpected reader asset response: code=%d headers=%v", rec.Code, rec.Header())
	}
	if !bytes.Equal(gunzipBytes(t, rec.Body.Bytes()), asset.data) {
		t.Fatal("reader asset gunzipped payload mismatch")
	}

	// Verify serveValidatedAsset skips gzipData when compressed output is not smaller.
	tiny := newUIAsset([]byte("hi"), "text/plain; charset=utf-8")
	if len(tiny.gzipData) != 0 {
		t.Fatalf("expected tiny payload to omit larger gzipData, got %d bytes", len(tiny.gzipData))
	}
}
