package httpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func bandwidthPNG(t *testing.T, width, height int, alpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x / 8), G: uint8(y / 8), B: 110, A: 255})
		}
	}
	if alpha {
		img.SetNRGBA(0, 0, color.NRGBA{A: 128})
	}
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestResamplePageGuardrails(t *testing.T) {
	original := bandwidthPNG(t, 1600, 3200, false)
	resized := resamplePage(original)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(resized))
	if err != nil || len(resized) >= len(original) || cfg.Width != 1280 || cfg.Height != 2560 {
		t.Fatalf("resampled page: size=%d/%d, dimensions=%dx%d, err=%v", len(resized), len(original), cfg.Width, cfg.Height, err)
	}
	if got := resamplePage(bandwidthPNG(t, 640, 20, false)); len(got) == 0 {
		t.Fatal("an opaque narrow page should be re-encoded when smaller")
	}

	palette := color.Palette{color.Black, color.White}
	frame := image.NewPaletted(image.Rect(0, 0, 20, 30), palette)
	var animation bytes.Buffer
	if err := gif.EncodeAll(&animation, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	var still bytes.Buffer
	if err := gif.Encode(&still, frame, nil); err != nil || !singleGIFFrame(still.Bytes()) {
		t.Fatalf("single-frame GIF detection: %v", err)
	}

	// DecodeConfig can read the JPEG's dimensions without allocating the full image.
	oversized := []byte{0xff, 0xd8, 0xff, 0xc0, 0, 11, 8, 0x1f, 0x40, 0x1f, 0x40, 1, 1, 0x11, 0}
	for name, data := range map[string][]byte{
		"animated GIF": animation.Bytes(), "alpha": bandwidthPNG(t, 300, 200, true),
		"compact PNG": makeTestPNGBytes(t, 3, 3, 3), "oversized": oversized,
	} {
		if got := resamplePage(data); got != nil {
			t.Errorf("%s: should serve the original, got %d encoded bytes", name, len(got))
		}
	}
}

func TestLowBandwidthPolicyAndPageVariants(t *testing.T) {
	f := newV33HTTPFixture(t, true, false)
	f.library(t, "lib", "Test library", true)
	f.book(t, "lib", "series", "volume", false)
	f.user(t, "reader", false, "lib")
	f.user(t, "other", false, "lib")
	f.user(t, "restricted", false)

	original := bandwidthPNG(t, 1500, 300, false)
	target := filepath.Join(f.dir, "lib", "series", "volume.cbz")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	var contents bytes.Buffer
	zw := zip.NewWriter(&contents)
	item, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := item.Write(original); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, contents.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE books SET size=? WHERE id='volume'", contents.Len())

	const settings = "/admin/api/settings"
	const me = "/admin/api/me"
	const preferences = me + "/preferences"
	const imagePath = "/api/v1/books/volume/pages/1"
	initial := f.request(t, "owner", http.MethodGet, settings, "", http.StatusOK)
	if decodeV33[map[string]string](t, initial)["low_bandwidth_policy"] != "off" {
		t.Fatal("unset admin setting should default to off")
	}
	f.request(t, "owner", http.MethodPut, settings, `{"low_bandwidth_policy":"invalid"}`, http.StatusBadRequest)
	f.request(t, "reader", http.MethodPut, settings, `{"low_bandwidth_policy":"force_on"}`, http.StatusForbidden)
	f.request(t, "owner", http.MethodPut, settings, `{"low_bandwidth_policy":"default_on"}`, http.StatusOK)

	assertPrefs := func(user, method, path, body, policy string, mode *bool, effective bool) {
		t.Helper()
		res := f.request(t, user, method, path, body, http.StatusOK)
		wire := decodeV33[map[string]any](t, res)
		prefs, ok := wire["preferences"].(map[string]any)
		if !ok {
			t.Fatal("missing preferences")
		}
		var expectedMode any
		if mode != nil {
			expectedMode = *mode
		}
		gotMode, hasMode := prefs["lowBandwidthMode"]
		if !hasMode || gotMode != expectedMode || prefs["lowBandwidthPolicy"] != policy ||
			prefs["lowBandwidthEffective"] != effective || prefs["showNsfw"] != false || prefs["hiddenLibraryIds"] == nil {
			t.Fatalf("preferences for %s: %+v", user, prefs)
		}
		if method == http.MethodPut && (wire["showNsfw"] != prefs["showNsfw"] || wire["hiddenLibraryIds"] == nil) {
			t.Fatalf("legacy preference fields missing: %+v", wire)
		}
	}
	assertPrefs("reader", http.MethodGet, me, "", "default_on", nil, true)
	off := false
	assertPrefs("reader", http.MethodPut, preferences, `{"lowBandwidthMode":false}`, "default_on", &off, false)
	assertPrefs("other", http.MethodGet, me, "", "default_on", nil, true)

	assertImage := func(user, path string, derived bool) string {
		t.Helper()
		res := f.request(t, user, http.MethodGet, path, "", http.StatusOK)
		header := res.Header()
		if header.Get("Cache-Control") != "private, no-store" || header.Get("Content-Length") != strconv.Itoa(res.Body.Len()) ||
			header.Get("ETag") == "" || (header.Get("X-FK115-Low-Bandwidth") == "1") != derived {
			t.Fatalf("image response headers: %v", header)
		}
		if derived {
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(res.Body.Bytes()))
			if header.Get("Content-Type") != "image/jpeg" || err != nil || cfg.Width != 1280 || res.Body.Len() >= len(original) {
				t.Fatalf("bad JPEG variant: size=%d, width=%d, err=%v", res.Body.Len(), cfg.Width, err)
			}
		} else if header.Get("Content-Type") != "image/png" || !bytes.Equal(res.Body.Bytes(), original) {
			t.Fatal("lossless variant differs from original")
		}
		return header.Get("ETag")
	}
	rawTag := assertImage("reader", imagePath+"?updateProgress=false", false)
	lowTag := assertImage("reader", imagePath+"?low_bw=1&updateProgress=false", true)
	if lowTag == rawTag || assertImage("other", imagePath+"?updateProgress=false", true) != lowTag {
		t.Fatal("ETag does not distinguish stable image variants")
	}
	f.request(t, "owner", http.MethodPut, settings, `{"low_bandwidth_policy":"force_on"}`, http.StatusOK)
	assertPrefs("reader", http.MethodPut, preferences, `{"lowBandwidthMode":false}`, "force_on", &off, true)
	assertImage("reader", imagePath+"?updateProgress=false", true)
	assertImage("reader", imagePath+"?low_bw=0&updateProgress=false", false)
	assertImage("reader", imagePath+"/raw?low_bw=1&updateProgress=false", false)
	assertImage("reader", opdsKomgaBase+"/books/volume/pages/1?zero_based=false&updateProgress=false", true)
	assertImage("reader", opdsKomgaBase+"/books/volume/pages/1?zero_based=false&low_bw=0&convert=jpeg&updateProgress=false", false)
	f.request(t, "restricted", http.MethodGet, imagePath+"/raw", "", http.StatusNotFound)
	assertPrefs("reader", http.MethodPut, preferences, `{"clearLowBandwidthMode":true}`, "force_on", nil, true)
}

func TestLowBandwidthCacheReuseAndExpiry(t *testing.T) {
	prevPutTimeout := lowBandwidthCachePutTimeout
	lowBandwidthCachePutTimeout = 5 * time.Second
	t.Cleanup(func() { lowBandwidthCachePutTimeout = prevPutTimeout })

	srv, store, _ := newV27TestServer(t, "")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/page", nil)
	if err != nil {
		t.Fatal(err)
	}
	original := bandwidthPNG(t, 480, 480, false)
	derived := srv.lowBandwidthPage(req, "book", 1, original)
	if len(derived) == 0 {
		t.Fatal("no derived page")
	}
	var path, key string
	if err := store.DB().QueryRowContext(t.Context(), "SELECT path,cache_key FROM cache_entries WHERE cache_type='page'").Scan(&path, &key); err != nil {
		t.Fatal(err)
	}
	if key != "book:1:"+pageDigest(original)+":lowbw:w1280q75c1" {
		t.Fatalf("derived cache key = %q", key)
	}
	at := time.Now().Add(-time.Minute)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	first, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := srv.lowBandwidthPage(req, "book", 1, original); !bytes.Equal(got, derived) {
		t.Fatal("cached derivative differs")
	}
	after, err := os.Stat(path)
	if err != nil || !after.ModTime().Equal(first.ModTime()) {
		t.Fatalf("fresh entry was rewritten: %v, %v", after, err)
	}
	at = at.Add(-lowBandwidthCacheAge)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	if got := srv.lowBandwidthPage(req, "book", 1, original); !bytes.Equal(got, derived) {
		t.Fatal("expired derivative wasn't regenerated")
	}
	after, err = os.Stat(path)
	if err != nil || !after.ModTime().After(first.ModTime()) {
		t.Fatalf("expired entry wasn't rewritten: %v, %v", after, err)
	}
}

func TestKomgaPageUserScopedCache(t *testing.T) {
	f := newV33HTTPFixture(t, true, false)
	f.library(t, "lib", "Test library", true)
	f.book(t, "lib", "series", "volume", false)
	reader := f.user(t, "reader", false, "lib")
	other := f.user(t, "other", false, "lib")

	// Use an opaque page that can be reduced to exercise both representations.
	var contents bytes.Buffer
	zw := zip.NewWriter(&contents)
	item, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := item.Write(bandwidthPNG(t, 640, 20, false)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(f.dir, "lib", "series", "volume.cbz")
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, contents.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "UPDATE books SET size=? WHERE id='volume'", contents.Len())

	const base = "/api/v1/books/volume/pages/1"
	for _, tc := range []struct {
		name string
		path string
	}{
		{"bare", base},
		{"empty_u", base + "?u="},
		{"mismatch_u", base + "?u=" + other.ID},
		{"raw_with_u", base + "/raw?u=" + reader.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.request(t, "reader", http.MethodGet, tc.path, "", http.StatusOK)
			if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
				t.Errorf("Cache-Control = %q, want private, no-store", cc)
			}
		})
	}

	const cacheControl = "private, max-age=3600"
	checkScoped := func(path string) string {
		t.Helper()
		hit := f.request(t, "reader", http.MethodGet, path, "", http.StatusOK)
		vary := make(map[string]bool)
		for _, name := range strings.Split(strings.Join(hit.Header().Values("Vary"), ","), ",") {
			vary[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
		}
		for _, name := range []string{"Cookie", "Authorization", "X-Auth-Token", "X-Api-Key", "X-Fk115-User-Id"} {
			if !vary[name] {
				t.Errorf("Vary = %v, missing %s", hit.Header().Values("Vary"), name)
			}
		}
		if cc := hit.Header().Get("Cache-Control"); cc != cacheControl {
			t.Errorf("Cache-Control = %q, want %q", cc, cacheControl)
		}
		etag := hit.Header().Get("ETag")
		if etag == "" || hit.Body.Len() == 0 {
			t.Fatalf("ETag=%q body=%d", etag, hit.Body.Len())
		}
		reval := httptest.NewRequest(http.MethodGet, path, nil)
		reval.SetBasicAuth("reader", v33TestPassword)
		reval.Header.Set("If-None-Match", etag)
		notMod := f.serve(t, reval, http.StatusNotModified)
		if notMod.Body.Len() != 0 || notMod.Header().Get("Cache-Control") != cacheControl || notMod.Header().Get("ETag") != etag {
			t.Fatalf("304 response body=%d headers=%v", notMod.Body.Len(), notMod.Header())
		}
		return etag
	}

	scoped := base + "?u=" + reader.ID
	originalTag := checkScoped(scoped)
	lowTag := checkScoped(scoped + "&low_bw=1")
	if lowTag == originalTag || !strings.HasSuffix(lowTag, `-lowbw"`) || strings.HasSuffix(originalTag, `-lowbw"`) {
		t.Fatalf("original ETag=%q, low-bandwidth ETag=%q", originalTag, lowTag)
	}

	// Chrome 160+ forces network revalidation whenever Vary includes Authorization.
	// Verify Cookie-authenticated browser sessions omit Authorization from Vary on
	// page images while keeping all other auth/user headers, and requests carrying
	// an Authorization header retain Authorization in Vary.
	rawSession, _, err := f.store.CreateSessionForUser(t.Context(), reader.ID, reader.Username, true, "Test Browser")
	if err != nil {
		t.Fatalf("CreateSessionForUser: %v", err)
	}
	parseVary := func(h http.Header) map[string]bool {
		m := make(map[string]bool)
		for _, name := range strings.Split(strings.Join(h.Values("Vary"), ","), ",") {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				m[http.CanonicalHeaderKey(trimmed)] = true
			}
		}
		return m
	}
	cookieReq := httptest.NewRequest(http.MethodGet, scoped, nil)
	cookieReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawSession})
	cookieRec := f.serve(t, cookieReq, http.StatusOK)
	varyCookie := parseVary(cookieRec.Header())
	if varyCookie["Authorization"] {
		t.Fatalf("%s cookie session Vary unexpectedly included Authorization: %v", scoped, cookieRec.Header().Values("Vary"))
	}
	for _, want := range []string{"Cookie", "X-Auth-Token", "X-Api-Key", "X-Fk115-User-Id"} {
		if !varyCookie[want] {
			t.Fatalf("%s cookie session Vary missing %s: %v", scoped, want, cookieRec.Header().Values("Vary"))
		}
	}
	mixedReq := httptest.NewRequest(http.MethodGet, scoped, nil)
	mixedReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawSession})
	mixedReq.SetBasicAuth("reader", v33TestPassword)
	mixedRec := f.serve(t, mixedReq, http.StatusOK)
	if !parseVary(mixedRec.Header())["Authorization"] {
		t.Fatalf("%s mixed cookie+Authorization request Vary missing Authorization: %v", scoped, mixedRec.Header().Values("Vary"))
	}
}

func TestComputeTranscodeWorkerSlotsAndSemaphore(t *testing.T) {
	const MiB = int64(1 << 20)
	cases := []struct {
		name     string
		numCPU   int
		memBytes int64
		want     int
	}{
		{"single_core_high_ram", 1, 16384 * MiB, 1},
		{"zero_cpu_clamped", 0, 16384 * MiB, 1},
		{"multi_core_768m", 8, 768 * MiB, 1},
		{"multi_core_exact_1024m", 8, 1024 * MiB, 1},
		{"multi_core_1536m", 8, 1536 * MiB, 2},
		{"multi_core_exact_2048m", 8, 2048 * MiB, 2},
		{"dual_core_4096m", 2, 4096 * MiB, 2},
		{"tri_core_8192m", 3, 8192 * MiB, 3},
		{"octa_core_8192m", 8, 8192 * MiB, 4},
		{"high_core_unknown_mem", 16, 0, 4},
	}
	for _, tc := range cases {
		if got := computeTranscodeWorkerSlots(tc.numCPU, tc.memBytes); got != tc.want {
			t.Errorf("%s: computeTranscodeWorkerSlots(%d, %d) = %d, want %d", tc.name, tc.numCPU, tc.memBytes, got, tc.want)
		}
	}

	if c := cap(lowBandwidthWorkers); c < transcodeWorkersMin || c > transcodeWorkersMax {
		t.Fatalf("cap(lowBandwidthWorkers) = %d, want [%d, %d]", c, transcodeWorkersMin, transcodeWorkersMax)
	}

	// Verify acquirePageTranscodeSlot blocks and honors cancellation when saturated.
	capN := cap(lowBandwidthWorkers)
	releases := make([]func(), 0, capN)
	for i := 0; i < capN; i++ {
		rel, ok := acquirePageTranscodeSlot(t.Context())
		if !ok {
			t.Fatalf("failed to acquire slot %d/%d", i+1, capN)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if rel, ok := acquirePageTranscodeSlot(canceledCtx); ok || rel != nil {
		t.Fatal("saturated semaphore unexpectedly succeeded on canceled context")
	}
}
