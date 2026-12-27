package httpserver

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

func TestParseEinkOffloadQueryLooseClampingAndOverrides(t *testing.T) {
	t.Parallel()

	// 1. Default preset is balanced; unknown enums & out-of-range numbers clamp loosely without error.
	spec, err := parseEinkOffloadQuery(url.Values{
		"eink_preset": {"future_v2_preset"},
		"w":           {"99999"},
		"h":           {"12"},
		"fit":         {"future_fit"},
		"part":        {"future_part"},
		"rotate":      {"45"},
		"descreen":    {"500"},
		"resample":    {"future_kernel"},
		"usm":         {"999"},
		"usm_r":       {"9.5"},
		"usm_t":       {"-5"},
		"gamma":       {"12.0"},
		"q":           {"10"},
		"fmt":         {"future_fmt"},
		"dither":      {"future_dither"},
	})
	if err != nil {
		t.Fatalf("loose parse unexpectedly errored: %v", err)
	}
	p := spec.params
	if p.Preset != einkimg.PresetBalanced || p.Width != 3200 || p.Height != 64 ||
		p.Fit != einkimg.FitContain || p.Part != einkimg.PartFull || p.Rotate != 0 ||
		p.Descreen != 100 || !p.DescreenAdaptive || p.Kernel != einkimg.KernelMitchell || p.USMAmount != 200 ||
		p.USMRadius != 3.0 || p.USMThreshold != 0 || p.Gamma != 4.0 || p.Quality != 50 ||
		p.Format != einkimg.FormatAuto || p.Dither != einkimg.DitherNone {
		t.Fatalf("unexpected clamped params: %+v", p)
	}

	// 2. Non-default manual levels override auto_levels=1; default identity levels preserve auto_levels=1.
	specManual, err := parseEinkOffloadQuery(url.Values{
		"eink_preset": {"balanced"},
		"levels":      {"12,88,46"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if specManual.params.AutoLevels {
		t.Fatalf("explicit non-default levels must disable auto_levels, got %+v", specManual.params)
	}
	if specManual.params.Levels != (einkimg.Levels{Black: 12, White: 88, Center: 46}) {
		t.Fatalf("levels = %+v, want {12 88 46}", specManual.params.Levels)
	}

	specIdentity, err := parseEinkOffloadQuery(url.Values{
		"eink_preset": {"balanced"},
		"levels":      {"0,100,50"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !specIdentity.params.AutoLevels {
		t.Fatalf("identity levels 0,100,50 must keep preset auto_levels=true")
	}

	// 3. subrect takes precedence over part; overhanging subrect clamps cleanly into [0,1]; empty subrect errors for graceful fallback.
	specSR, err := parseEinkOffloadQuery(url.Values{
		"subrect": {"0,0.85,1,0.3"},
		"part":    {"left"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if specSR.params.Part != einkimg.PartFull {
		t.Fatalf("subrect must override part to full, got %q", specSR.params.Part)
	}
	if specSR.subrect == nil || specSR.subrect.Y != 0.85 || specSR.subrect.H < 0.149 || specSR.subrect.H > 0.151 {
		t.Fatalf("unexpected clamped subrect: %+v", specSR.subrect)
	}
	for _, bad := range []string{"1.2,0,0.5,0.5", "0,0,0,0.5", "0,0,-0.2,0.5", "0.1,0.2", "NaN,0,0.5,0.5"} {
		if _, err := parseEinkOffloadQuery(url.Values{"subrect": {bad}}); err == nil {
			t.Fatalf("expected error for unrenderable subrect %q", bad)
		}
	}

	// 4. CanonicalHash matches between implicit preset defaults and explicit identical parameters.
	hDefault, _ := parseEinkOffloadQuery(url.Values{"eink_preset": {"balanced"}})
	hExplicit, _ := parseEinkOffloadQuery(url.Values{
		"eink_preset":       {"balanced"},
		"crop":              {"1"},
		"descreen":          {"20"},
		"descreen_adaptive": {"1"},
		"resample":          {"mitchell"},
		"usm":               {"30"},
		"usm_r":             {"1.1"},
		"usm_t":             {"4"},
		"auto_levels":       {"1"},
		"gray":              {"1"},
		"dither":            {"none"},
		"fmt":               {"auto"},
		"q":                 {"85"},
	})
	if hDefault.CanonicalHash() != hExplicit.CanonicalHash() {
		t.Fatalf("canonical hashes diverged for equivalent balanced params: %s vs %s",
			hDefault.CanonicalHash(), hExplicit.CanonicalHash())
	}

	// 5. Pipeline rev=2 parameters: spline36, bilinear, bicubic alias, atkinson16, descreen_adaptive=0, and fmt=jpeg dither suppression.
	specRev2, err := parseEinkOffloadQuery(url.Values{
		"eink_preset":       {"crisp_bw"},
		"resample":          {"spline36"},
		"dither":            {"atkinson16"},
		"descreen_adaptive": {"0"},
	})
	if err != nil {
		t.Fatalf("parse rev2 query: %v", err)
	}
	if specRev2.params.Kernel != einkimg.KernelSpline36 || specRev2.params.Dither != einkimg.DitherAtkinson16 || specRev2.params.DescreenAdaptive {
		t.Fatalf("unexpected rev2 params: %+v", specRev2.params)
	}
	specBicubic, err := parseEinkOffloadQuery(url.Values{"eink_preset": {"crisp_bw"}, "resample": {"bicubic"}, "fmt": {"jpeg"}})
	if err != nil {
		t.Fatalf("parse bicubic+jpeg query: %v", err)
	}
	if specBicubic.params.Kernel != einkimg.KernelCatmullRom || specBicubic.params.Dither != einkimg.DitherNone {
		t.Fatalf("bicubic+jpeg params = %+v, want catmullrom + dither=none", specBicubic.params)
	}
	specBilinear, err := parseEinkOffloadQuery(url.Values{"eink_preset": {"fast"}, "resample": {"bilinear"}})
	if err != nil {
		t.Fatalf("parse bilinear query: %v", err)
	}
	if specBilinear.params.Kernel != einkimg.KernelBilinear || specBilinear.params.DescreenAdaptive {
		t.Fatalf("bilinear fast params = %+v, want kernel=%q DescreenAdaptive=false", specBilinear.params, einkimg.KernelBilinear)
	}

	// 6. preset=fast + explicit descreen>0 without descreen_adaptive auto-enables scale-adaptive gating,
	//    while explicit descreen_adaptive=0 and custom preset keep adaptive disabled.
	specFastDescreen, err := parseEinkOffloadQuery(url.Values{"eink_preset": {"fast"}, "descreen": {"25"}})
	if err != nil {
		t.Fatalf("parse fast+descreen query: %v", err)
	}
	if specFastDescreen.params.Descreen != 25 || !specFastDescreen.params.DescreenAdaptive {
		t.Fatalf("eink_preset=fast&descreen=25 = %+v, want Descreen=25 DescreenAdaptive=true", specFastDescreen.params)
	}
	specFastDescreenOff, err := parseEinkOffloadQuery(url.Values{"eink_preset": {"fast"}, "descreen": {"25"}, "descreen_adaptive": {"0"}})
	if err != nil {
		t.Fatalf("parse fast+descreen+adaptive=0 query: %v", err)
	}
	if specFastDescreenOff.params.Descreen != 25 || specFastDescreenOff.params.DescreenAdaptive {
		t.Fatalf("eink_preset=fast&descreen=25&descreen_adaptive=0 = %+v, want DescreenAdaptive=false", specFastDescreenOff.params)
	}
	specCustomDescreen, err := parseEinkOffloadQuery(url.Values{"eink_preset": {"custom"}, "descreen": {"25"}})
	if err != nil {
		t.Fatalf("parse custom+descreen query: %v", err)
	}
	if specCustomDescreen.params.Descreen != 25 || specCustomDescreen.params.DescreenAdaptive {
		t.Fatalf("eink_preset=custom&descreen=25 = %+v, want DescreenAdaptive=false", specCustomDescreen.params)
	}
}

func TestEinkOffloadEnvelopeCacheHeadRawLowBWAndVary(t *testing.T) {
	prevPutTimeout := pageCachePutTimeout
	pageCachePutTimeout = 5 * time.Second
	t.Cleanup(func() { pageCachePutTimeout = prevPutTimeout })

	srv, store, _, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	const ownerPass = "EinkOwner123!"
	if _, err := store.ClaimAdmin(ctx, "eink-owner", ownerPass); err != nil {
		t.Fatal(err)
	}
	ownerSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "eink-owner", true, "eink-test")
	if err != nil {
		t.Fatal(err)
	}
	apiKey, _, err := store.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "eink-key")
	if err != nil {
		t.Fatal(err)
	}

	// Force low_bandwidth_policy=force_on to verify eink=1 completely takes over and skips low_bw & convert=jpeg.
	if err := store.SetSetting(ctx, "low_bandwidth_policy", "force_on"); err != nil {
		t.Fatal(err)
	}

	img := image.NewRGBA(image.Rect(0, 0, 180, 240))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(15, 20, 165, 220), image.NewUniform(color.RGBA{R: 120, G: 40, B: 180, A: 255}), image.Point{}, draw.Src)
	var origPNG bytes.Buffer
	if err := png.Encode(&origPNG, img); err != nil {
		t.Fatal(err)
	}
	origBytes := origPNG.Bytes()
	cbzBytes := makeEinkContractCBZ(t, map[string][]byte{
		"001.png": origBytes,
		"002.png": origBytes,
	})

	// Serve archive over local WebDAV so we can count exact archive reads (verifying HEAD zero-unpack!).
	var davReads atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		davReads.Add(1)
		http.ServeContent(w, r, "01.cbz", time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), bytes.NewReader(cbzBytes))
	}))
	t.Cleanup(dav.Close)

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{Name: "EinkWD", BaseURL: dav.URL, RatePerSecond: 100},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-eink", Name: "Eink WD", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: acct.ID, RootCID: "webdav:lib-eink", RootPath: "/eink", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-eink','lib-eink','s-eink','Eink Series','Eink Series',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-eink','s-eink','lib-eink','/Eink Series/01.cbz','s-eink','','01.cbz',?,1,?,?,'scan')`, len(cbzBytes), now, now); err != nil {
		t.Fatal(err)
	}

	handler := srv.Handler()
	const query = "eink=1&eink_preset=crisp_bw&w=150&h=200&low_bw=1&convert=jpeg&updateProgress=false"

	// 1. Cold HEAD ?eink=1: zero archive reads, Cache-Control: private, no-store, NO forged ETag or Content-Length.
	reqColdHead := httptest.NewRequest(http.MethodHead, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqColdHead.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wColdHead := httptest.NewRecorder()
	handler.ServeHTTP(wColdHead, reqColdHead)
	if wColdHead.Code != http.StatusOK {
		t.Fatalf("cold HEAD status=%d", wColdHead.Code)
	}
	if davReads.Load() != 0 {
		t.Fatalf("cold HEAD unpacked archive %d times, want 0", davReads.Load())
	}
	if cc := wColdHead.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("cold HEAD Cache-Control = %q, want private, no-store", cc)
	}
	if etag := wColdHead.Header().Get("ETag"); etag != "" {
		t.Fatalf("cold HEAD must not forge ETag, got %q", etag)
	}
	if cl := wColdHead.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("cold HEAD must not forge Content-Length, got %q", cl)
	}

	// 2. GET /api/v1/books/b-eink/pages/1?eink=1&u=admin via pure Session Cookie:
	//    - skips low_bw & convert=jpeg -> produces crisp_bw 8-bit PNG
	//    - stores MAEINK01 envelope in cache.TypePage
	//    - emits private, max-age=3600 + Vary WITHOUT Authorization (01 §3.6) + "<origSha>-eink-<hash8>" ETag.
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wGet := httptest.NewRecorder()
	handler.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("GET eink=1 status=%d body=%s", wGet.Code, wGet.Body.String())
	}
	if wGet.Header().Get("X-FK115-Low-Bandwidth") != "" {
		t.Fatalf("eink=1 must skip low_bw, got X-FK115-Low-Bandwidth=%q", wGet.Header().Get("X-FK115-Low-Bandwidth"))
	}
	if ct := wGet.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("crisp_bw Content-Type = %q, want image/png (skipped convert=jpeg & low_bw)", ct)
	}
	if cc := wGet.Header().Get("Cache-Control"); cc != "private, max-age=3600" {
		t.Fatalf("GET eink=1 ?u=admin Cache-Control = %q, want private, max-age=3600", cc)
	}
	if vary := strings.ToLower(wGet.Header().Get("Vary")); strings.Contains(vary, "authorization") {
		t.Fatalf("pure session Cookie eink=1 response Vary must omit Authorization (§3.6), got %q", wGet.Header().Get("Vary"))
	}
	spec, _ := parseEinkOffloadQuery(reqGet.URL.Query())
	wantETag := einkOffloadETag(pageDigest(origBytes), spec.CanonicalHash())
	if gotETag := wGet.Header().Get("ETag"); gotETag != wantETag {
		t.Fatalf("ETag = %q, want %q", gotETag, wantETag)
	}

	// Verify MAEINK01 binary envelope exists in cache.TypePage under exact canonical cache key.
	envKey := einkOffloadCacheKey("b-eink", 1, pageDigest(origBytes), spec.CanonicalHash())
	envRaw, hit, err := srv.cache.Get(ctx, cache.TypePage, envKey)
	if err != nil || !hit || len(envRaw) < 12 || string(envRaw[:8]) != einkimg.EnvelopeMagic {
		t.Fatalf("expected MAEINK01 envelope in cache.TypePage at %q (hit=%v len=%d err=%v)", envKey, hit, len(envRaw), err)
	}

	// 3. Warm HEAD ?eink=1: hits MAEINK01 envelope cache -> returns exact X-MA-* headers, Content-Length, ETag, and supports 304!
	readsBeforeWarmHead := davReads.Load()
	reqWarmHead := httptest.NewRequest(http.MethodHead, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqWarmHead.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wWarmHead := httptest.NewRecorder()
	handler.ServeHTTP(wWarmHead, reqWarmHead)
	if wWarmHead.Code != http.StatusOK {
		t.Fatalf("warm HEAD status=%d", wWarmHead.Code)
	}
	if davReads.Load() != readsBeforeWarmHead {
		t.Fatalf("warm HEAD unexpectedly touched WebDAV archive")
	}
	if wWarmHead.Header().Get("ETag") != wantETag ||
		wWarmHead.Header().Get("Content-Length") != strconv.Itoa(wGet.Body.Len()) ||
		wWarmHead.Header().Get("Content-Type") != "image/png" ||
		wWarmHead.Header().Get("X-MA-Applied-Ops") != wGet.Header().Get("X-MA-Applied-Ops") ||
		wWarmHead.Header().Get("X-MA-Crop-Rect") != wGet.Header().Get("X-MA-Crop-Rect") ||
		wWarmHead.Header().Get("X-MA-Out-Size") != wGet.Header().Get("X-MA-Out-Size") ||
		wWarmHead.Header().Get("X-MA-Offload-Preset") != "crisp_bw" {
		t.Fatalf("warm HEAD headers mismatch:\nHEAD=%v\nGET=%v", wWarmHead.Header(), wGet.Header())
	}

	// Conditional 304 with matching ETag vs 200 with mismatched (different preset) ETag.
	req304 := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	req304.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	req304.Header.Set("If-None-Match", wantETag)
	w304 := httptest.NewRecorder()
	handler.ServeHTTP(w304, req304)
	if w304.Code != http.StatusNotModified {
		t.Fatalf("matching If-None-Match status=%d, want 304", w304.Code)
	}

	reqDifferentPreset := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1?eink=1&eink_preset=fast&u=admin", nil)
	reqDifferentPreset.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	reqDifferentPreset.Header.Set("If-None-Match", wantETag)
	wDiff := httptest.NewRecorder()
	handler.ServeHTTP(wDiff, reqDifferentPreset)
	if wDiff.Code != http.StatusOK || wDiff.Header().Get("ETag") == wantETag {
		t.Fatalf("different preset must not 304 on crisp_bw ETag: status=%d etag=%q", wDiff.Code, wDiff.Header().Get("ETag"))
	}

	// 4. OPDS /opds/v1.2 and /api/opds/v1.2 share the exact same MAEINK01 cache & skip convert=jpeg / low_bw.
	reqOPDS := httptest.NewRequest(http.MethodGet, "/opds/v1.2/books/b-eink/pages/0?zero_based=true&"+query, nil)
	reqOPDS.Header.Set("X-API-Key", apiKey)
	wOPDS := httptest.NewRecorder()
	handler.ServeHTTP(wOPDS, reqOPDS)
	if wOPDS.Code != http.StatusOK || !bytes.Equal(wOPDS.Body.Bytes(), wGet.Body.Bytes()) || wOPDS.Header().Get("ETag") != wantETag {
		t.Fatalf("OPDS /opds/v1.2 offload did not share MAEINK01 cache output: status=%d etag=%q", wOPDS.Code, wOPDS.Header().Get("ETag"))
	}
	if cc := wOPDS.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("bare OPDS without ?u= must return private, no-store, got %q", cc)
	}

	// Suwayomi OPDS /api/opds/v1.2/series/{sRow}/chapter/{bRow}/page/0 also runs eink=1.
	var sRow, bRow int64
	if err := store.DB().QueryRowContext(ctx, `SELECT rowid FROM series WHERE id='s-eink'`).Scan(&sRow); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT rowid FROM books WHERE id='b-eink'`).Scan(&bRow); err != nil {
		t.Fatal(err)
	}
	reqSuw := httptest.NewRequest(http.MethodGet, "/api/opds/v1.2/series/"+strconv.FormatInt(sRow, 10)+"/chapter/"+strconv.FormatInt(bRow, 10)+"/page/0?"+query, nil)
	reqSuw.Header.Set("X-API-Key", apiKey)
	wSuw := httptest.NewRecorder()
	handler.ServeHTTP(wSuw, reqSuw)
	if wSuw.Code != http.StatusOK || !bytes.Equal(wSuw.Body.Bytes(), wGet.Body.Bytes()) || wSuw.Header().Get("ETag") != wantETag {
		t.Fatalf("Suwayomi OPDS /api/opds/v1.2 offload mismatch: status=%d etag=%q", wSuw.Code, wSuw.Header().Get("ETag"))
	}

	// 5. /raw permanently ignores all eink* parameters and returns lossless original bytes.
	reqRaw := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1/raw?"+query+"&u=admin", nil)
	reqRaw.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wRaw := httptest.NewRecorder()
	handler.ServeHTTP(wRaw, reqRaw)
	if wRaw.Code != http.StatusOK {
		t.Fatalf("GET /raw status=%d", wRaw.Code)
	}
	if !bytes.Equal(wRaw.Body.Bytes(), origBytes) {
		t.Fatalf("GET /raw did not return lossless original bytes (got %d, want %d)", wRaw.Body.Len(), len(origBytes))
	}
	if wRaw.Header().Get("X-MA-Applied-Ops") != "" || wRaw.Header().Get("X-MA-Offload-Fallback") != "" {
		t.Fatalf("GET /raw must not emit X-MA-* headers, got %v", wRaw.Header())
	}
	if cc := wRaw.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("GET /raw Cache-Control = %q, want private, no-store", cc)
	}

	// 6. Set-Cookie present on offload response forces Cache-Control: private, no-store (01 §3.1).
	wSetCookie := httptest.NewRecorder()
	wSetCookie.Header().Add("Set-Cookie", "fk115_session=refreshed; Path=/; HttpOnly")
	reqSC := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqSC = reqSC.WithContext(withPrincipalContext(reqSC.Context(), authPrincipal{UserID: "admin", Method: "session"}))
	if err := srv.writeEinkOffloadPageResponse(wSetCookie, reqSC, origBytes, "image/png", einkOffloadOutcome{
		meta:          einkimg.EnvelopeMeta{MimeType: "image/png", Preset: "crisp_bw"},
		data:          wGet.Body.Bytes(),
		origSha:       pageDigest(origBytes),
		canonicalHash: spec.CanonicalHash(),
	}); err != nil {
		t.Fatal(err)
	}
	if cc := wSetCookie.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Set-Cookie + eink=1 must force private, no-store, got %q", cc)
	}

	// 7. Disabling eink_server_offload_enabled bypasses existing MAEINK01 cache on BOTH GET and HEAD!
	if err := store.SetSetting(ctx, settingEinkServerOffloadEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.SetSetting(ctx, settingEinkServerOffloadEnabled, "true") }()

	reqDisHead := httptest.NewRequest(http.MethodHead, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqDisHead.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wDisHead := httptest.NewRecorder()
	handler.ServeHTTP(wDisHead, reqDisHead)
	if wDisHead.Code != http.StatusOK ||
		wDisHead.Header().Get("Cache-Control") != "private, no-store" ||
		wDisHead.Header().Get("X-MA-Applied-Ops") != "none" ||
		wDisHead.Header().Get("X-MA-Offload-Fallback") != "1" ||
		strings.Contains(wDisHead.Header().Get("ETag"), "-eink-") {
		t.Fatalf("disabled HEAD failed anti-poisoning checks: status=%d headers=%v", wDisHead.Code, wDisHead.Header())
	}

	reqDisGet := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-eink/pages/1?"+query+"&u=admin", nil)
	reqDisGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
	wDisGet := httptest.NewRecorder()
	handler.ServeHTTP(wDisGet, reqDisGet)
	if wDisGet.Code != http.StatusOK || !bytes.Equal(wDisGet.Body.Bytes(), origBytes) ||
		wDisGet.Header().Get("Cache-Control") != "private, no-store" ||
		wDisGet.Header().Get("X-MA-Applied-Ops") != "none" ||
		wDisGet.Header().Get("X-MA-Offload-Fallback") != "1" ||
		strings.Contains(wDisGet.Header().Get("ETag"), "-eink-") {
		t.Fatalf("disabled GET failed fallback checks: status=%d headers=%v", wDisGet.Code, wDisGet.Header())
	}
}

func TestEinkOffloadClientCancellationReturns499(t *testing.T) {
	srv, store, _, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "cancel-owner", "CancelOwner123!"); err != nil {
		t.Fatal(err)
	}
	libRoot := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-cancel", Name: "Cancel Lib", ProviderType: database.ProviderLocal, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-cancel','lib-cancel','s-cancel','Cancel Series','Cancel Series',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(img, img.Bounds(), image.Black, image.Point{}, draw.Src)
	cbz := makeEinkContractCBZ(t, map[string][]byte{"001.png": makeEinkContractPNG(t, img)})
	rel := filepath.Join("Cancel Series", "01.cbz")
	if err := os.MkdirAll(filepath.Join(libRoot, "Cancel Series"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libRoot, rel), cbz, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-cancel','s-cancel','lib-cancel',?,'s-cancel','','01.cbz',?,1,?,?,'scan')`, filepath.ToSlash(rel), len(cbz), now, now); err != nil {
		t.Fatal(err)
	}

	// Pre-cancel context before calling einkOffloadPage -> must report canceled=true (not fallback=true).
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/books/b-cancel/pages/1?eink=1", nil).WithContext(canceledCtx)
	outcome := srv.einkOffloadPage(req, "b-cancel", 1, makeEinkContractPNG(t, img))
	if !outcome.canceled || outcome.fallback {
		t.Fatalf("pre-canceled einkOffloadPage = %+v, want canceled=true fallback=false", outcome)
	}
}
