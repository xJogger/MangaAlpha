package httpserver

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

const contractEinkOffloadDir = "../../tests/contracts/eink_offload"

var reContractLowerHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

type einkContractKeyVector struct {
	Name   string `json:"name"`
	Key    string `json:"key"`
	Reason string `json:"reason,omitempty"`
}

type einkContractManifest struct {
	ContractVersion  string `json:"contractVersion"`
	SchemaVersion    string `json:"schemaVersion"`
	KOReaderSettings struct {
		Endpoint                 string   `json:"endpoint"`
		ListEndpoint             string   `json:"listEndpoint"`
		MaxKeyLength             int      `json:"maxKeyLength"`
		MaxValueBytes            int      `json:"maxValueBytes"`
		AllowUnauthenticated     bool     `json:"allowUnauthenticated"`
		AllowedPatterns          []string `json:"allowedPatterns"`
		ForbiddenLocalOnlyFields []string `json:"forbiddenLocalOnlyFields"`
		KeyVectors               struct {
			Valid   []einkContractKeyVector `json:"valid"`
			Invalid []einkContractKeyVector `json:"invalid"`
		} `json:"keyVectors"`
	} `json:"koreaderSettings"`
	EinkOffloadV1 struct {
		Version          int      `json:"version"`
		PipelineRev      int      `json:"pipelineRev"`
		SettingKey       string   `json:"settingKey"`
		EnvelopeMagic    string   `json:"envelopeMagic"`
		Endpoints        []string `json:"endpoints"`
		IgnoredEndpoints []string `json:"ignoredEndpoints"`
		Presets          []string `json:"presets"`
		Ops              []string `json:"ops"`
		AppliedOpsTokens []string `json:"appliedOpsTokens"`
		Resamplers       []string `json:"resamplers"`
		Dithers          []string `json:"dithers"`
		Formats          []string `json:"formats"`
		Fits             []string `json:"fits"`
		Parts            []string `json:"parts"`
		Rotates          []int    `json:"rotates"`
		MaxEdge          int      `json:"maxEdge"`
		MaxPixels        int      `json:"maxPixels"`
		ResponseHeaders  []string `json:"responseHeaders"`
	} `json:"einkOffloadV1"`
	RequiredFields map[string][]string `json:"requiredFields"`
	Files          map[string]string   `json:"files"`
}

type einkContractAuthStatusSample struct {
	Claimed       bool                   `json:"claimed"`
	Authenticated bool                   `json:"authenticated"`
	UserID        string                 `json:"userId"`
	Username      string                 `json:"username"`
	IsAdmin       bool                   `json:"isAdmin"`
	Method        string                 `json:"method"`
	Version       string                 `json:"version"`
	Capabilities  authStatusCapabilities `json:"capabilities"`
}

type einkContractAuthStatusGolden struct {
	Unauthenticated struct {
		Claimed         bool     `json:"claimed"`
		Authenticated   bool     `json:"authenticated"`
		ForbiddenFields []string `json:"forbiddenFields"`
	} `json:"unauthenticated"`
	AuthenticatedSession         einkContractAuthStatusSample `json:"authenticatedSession"`
	AuthenticatedApiKey          einkContractAuthStatusSample `json:"authenticatedApiKey"`
	AuthenticatedOffloadDisabled einkContractAuthStatusSample `json:"authenticatedOffloadDisabled"`
}

type einkContractPresetSpec struct {
	Crop               bool    `json:"crop"`
	Descreen           int     `json:"descreen"`
	DescreenAdaptive   bool    `json:"descreenAdaptive"`
	Resample           string  `json:"resample"`
	USM                int     `json:"usm"`
	USMR               float64 `json:"usmR"`
	USMT               int     `json:"usmT"`
	AutoLevels         bool    `json:"autoLevels"`
	Gray               bool    `json:"gray"`
	Gamma              float64 `json:"gamma"`
	Invert             bool    `json:"invert"`
	AntiRainbow        bool    `json:"antiRainbow"`
	Dither             string  `json:"dither"`
	Fmt                string  `json:"fmt"`
	Q                  int     `json:"q"`
	EffectiveMimeGray  string  `json:"effectiveMimeGray"`
	EffectiveMimeColor string  `json:"effectiveMimeColor"`
}

type einkContractOffloadCase struct {
	Name                            string            `json:"name"`
	Fixture                         string            `json:"fixture"`
	Endpoint                        string            `json:"endpoint"`
	Query                           string            `json:"query"`
	ExpectedContentType             string            `json:"expectedContentType"`
	ExpectGrayscaleNonInterlacedPNG bool              `json:"expectGrayscaleNonInterlacedPng"`
	ExpectedHeaders                 map[string]string `json:"expectedHeaders"`
}

type einkContractPresetsAndQueryGolden struct {
	Presets map[string]einkContractPresetSpec `json:"presets"`
	Cases   []einkContractOffloadCase         `json:"cases"`
}

type einkContractFallbackCase struct {
	Name                     string            `json:"name"`
	Reason                   string            `json:"reason"`
	ExpectedStatus           int               `json:"expectedStatus"`
	RequiredHeaders          map[string]string `json:"requiredHeaders"`
	ForbiddenETagSubstring   string            `json:"forbiddenETagSubstring"`
	MustReturnOriginalBytes  bool              `json:"mustReturnOriginalBytes"`
	MustNotWriteOffloadCache bool              `json:"mustNotWriteOffloadCache"`
}

type einkContractFallbackGolden struct {
	Cases []einkContractFallbackCase `json:"cases"`
}

func readEinkContractFile(t *testing.T, name string) []byte {
	t.Helper()
	p := filepath.Join(contractEinkOffloadDir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read contract fixture %s: %v", p, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("contract fixture %s must end with trailing newline", name)
	}
	return raw
}

func decodeEinkContractStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON token")
		}
		return err
	}
	return nil
}

func assertEinkContractRequiredPaths(t *testing.T, label string, rawJSON []byte, requiredPaths []string) {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		t.Fatalf("%s: unmarshal map: %v", label, err)
	}
	for _, dotPath := range requiredPaths {
		parts := strings.Split(dotPath, ".")
		var cur any = root
		for i, part := range parts {
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s: required field %q parent %q is not a JSON object", label, dotPath, strings.Join(parts[:i], "."))
			}
			val, exists := obj[part]
			if !exists {
				t.Fatalf("%s: missing required field %q", label, dotPath)
			}
			if val == nil {
				t.Fatalf("%s: required field %q must not be null", label, dotPath)
			}
			cur = val
		}
	}
}

func makeEinkContractPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeContractSyntheticImages(t *testing.T) map[string][]byte {
	t.Helper()

	// 1. spread_with_outer_and_gutter: 240x120 with 10px outer white margin and 40px center gutter.
	spread := image.NewRGBA(image.Rect(0, 0, 240, 120))
	draw.Draw(spread, spread.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(spread, image.Rect(10, 10, 100, 110), image.NewUniform(color.RGBA{R: 210, G: 30, B: 30, A: 255}), image.Point{}, draw.Src)
	draw.Draw(spread, image.Rect(140, 10, 230, 110), image.NewUniform(color.RGBA{R: 30, G: 30, B: 210, A: 255}), image.Point{}, draw.Src)

	// 2. fullbleed_spread: 200x100 with zero white margins.
	fullBleed := image.NewRGBA(image.Rect(0, 0, 200, 100))
	draw.Draw(fullBleed, image.Rect(0, 0, 100, 100), image.NewUniform(color.RGBA{R: 180, G: 40, B: 40, A: 255}), image.Point{}, draw.Src)
	draw.Draw(fullBleed, image.Rect(100, 0, 200, 100), image.NewUniform(color.RGBA{R: 40, G: 180, B: 40, A: 255}), image.Point{}, draw.Src)

	// 3. color_page: 160x220 with 10px white margin around colorful artwork [10,150)x[10,210).
	colorPage := image.NewRGBA(image.Rect(0, 0, 160, 220))
	draw.Draw(colorPage, colorPage.Bounds(), image.White, image.Point{}, draw.Src)
	for y := 10; y < 210; y++ {
		for x := 10; x < 150; x++ {
			colorPage.SetRGBA(x, y, color.RGBA{
				R: uint8(40 + (x-10)*180/140),
				G: uint8(30 + (y-10)*170/200),
				B: 160,
				A: 255,
			})
		}
	}

	// 4. webtoon_strip: 120x600 with 20px left/right margins and artwork only in y=[240,350).
	webtoon := image.NewRGBA(image.Rect(0, 0, 120, 600))
	draw.Draw(webtoon, webtoon.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(webtoon, image.Rect(20, 240, 100, 350), image.NewUniform(color.RGBA{R: 60, G: 60, B: 60, A: 255}), image.Point{}, draw.Src)

	return map[string][]byte{
		"spread_with_outer_and_gutter": makeEinkContractPNG(t, spread),
		"fullbleed_spread":             makeEinkContractPNG(t, fullBleed),
		"color_page":                   makeEinkContractPNG(t, colorPage),
		"webtoon_strip":                makeEinkContractPNG(t, webtoon),
	}
}

func makeEinkContractCBZ(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSyntheticOversizedJPEG(w, h uint16) []byte {
	return []byte{
		0xff, 0xd8, // SOI
		0xff, 0xc0, 0x00, 0x0b, 0x08, // SOF0, len=11, 8-bit
		byte(h >> 8), byte(h),
		byte(w >> 8), byte(w),
		0x01, 0x01, 0x11, 0x00,
		0xff, 0xd9, // EOI
	}
}

func makeSynthetic16BitPNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 16 // 16-bit depth
	ihdr[9] = 2  // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr[:]...))
	binary.BigEndian.PutUint32(lenBuf[:], crc)
	buf.Write(lenBuf[:])
	return buf.Bytes()
}

func makeSyntheticAnimatedGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	f1 := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{f1, f2}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSyntheticAnimatedWebP() []byte {
	// Minimal RIFF WEBP header with VP8X animation flag (bit 1 = 0x02) + 16x16 canvas + ANIM chunk.
	var payload bytes.Buffer
	payload.WriteString("WEBP")
	// VP8X chunk (10 bytes): flags=0x02 (animation), 3 reserved, canvasW-1 (24-bit LE), canvasH-1 (24-bit LE)
	payload.WriteString("VP8X")
	payload.Write([]byte{10, 0, 0, 0})
	payload.Write([]byte{0x02, 0, 0, 0, 15, 0, 0, 15, 0, 0})
	// ANIM chunk (6 bytes)
	payload.WriteString("ANIM")
	payload.Write([]byte{6, 0, 0, 0})
	payload.Write([]byte{0, 0, 0, 0, 0, 0})

	var out bytes.Buffer
	out.WriteString("RIFF")
	var riffSize [4]byte
	binary.LittleEndian.PutUint32(riffSize[:], uint32(payload.Len()))
	out.Write(riffSize[:])
	out.Write(payload.Bytes())
	return out.Bytes()
}

func TestEinkOffloadContractManifestIntegrityAndZeroPrivacy(t *testing.T) {
	t.Parallel()

	manifestRaw := readEinkContractFile(t, "schema_manifest.json")
	var manifest einkContractManifest
	if err := decodeEinkContractStrictJSON(manifestRaw, &manifest); err != nil {
		t.Fatalf("strict decode schema_manifest.json: %v", err)
	}
	if manifest.ContractVersion != "v1.2" || manifest.SchemaVersion != "1.2" {
		t.Fatalf("unexpected contract/schema version: %q / %q", manifest.ContractVersion, manifest.SchemaVersion)
	}
	if manifest.EinkOffloadV1.Version != 1 || manifest.EinkOffloadV1.PipelineRev != 2 {
		t.Fatalf("version/pipelineRev = (%d, %d), want (1, 2)", manifest.EinkOffloadV1.Version, manifest.EinkOffloadV1.PipelineRev)
	}
	if manifest.EinkOffloadV1.SettingKey != settingEinkServerOffloadEnabled {
		t.Fatalf("settingKey = %q, want %q", manifest.EinkOffloadV1.SettingKey, settingEinkServerOffloadEnabled)
	}
	if manifest.EinkOffloadV1.EnvelopeMagic != einkimg.EnvelopeMagic {
		t.Fatalf("envelopeMagic = %q, want %q", manifest.EinkOffloadV1.EnvelopeMagic, einkimg.EnvelopeMagic)
	}
	if manifest.EinkOffloadV1.MaxEdge != einkOffloadMaxEdge || manifest.EinkOffloadV1.MaxPixels != einkimg.MaxSourcePixels {
		t.Fatalf("caps = (%d, %d), want (%d, %d)",
			manifest.EinkOffloadV1.MaxEdge, manifest.EinkOffloadV1.MaxPixels, einkOffloadMaxEdge, einkimg.MaxSourcePixels)
	}
	if manifest.KOReaderSettings.MaxKeyLength != maxClientSettingKeyLength ||
		manifest.KOReaderSettings.MaxValueBytes != maxClientSettingValueLength ||
		manifest.KOReaderSettings.AllowUnauthenticated {
		t.Fatalf("koreaderSettings bounds drifted: %+v", manifest.KOReaderSettings)
	}

	entries, err := os.ReadDir(contractEinkOffloadDir)
	if err != nil {
		t.Fatalf("read %s: %v", contractEinkOffloadDir, err)
	}
	var diskGolden []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected subdirectory %q in %s", entry.Name(), contractEinkOffloadDir)
		}
		if strings.HasSuffix(entry.Name(), ".golden.json") {
			diskGolden = append(diskGolden, entry.Name())
		}
	}
	sort.Strings(diskGolden)

	wantGolden := []string{
		"auth_status_capabilities.golden.json",
		"offload_fallback_headers.golden.json",
		"offload_presets_and_query.golden.json",
	}
	if !slices.Equal(diskGolden, wantGolden) {
		t.Fatalf("disk golden files = %v, want %v", diskGolden, wantGolden)
	}
	var manifestGolden []string
	for name := range manifest.Files {
		manifestGolden = append(manifestGolden, name)
	}
	sort.Strings(manifestGolden)
	if !slices.Equal(manifestGolden, wantGolden) {
		t.Fatalf("manifest.files keys = %v, want %v", manifestGolden, wantGolden)
	}

	currentBuildVersion := strings.TrimSpace(buildinfo.Version)
	checkZeroPrivacy := func(name string, raw []byte) {
		t.Helper()
		text := string(raw)
		if currentBuildVersion != "" && strings.Contains(text, currentBuildVersion) {
			t.Fatalf("%s must not hardcode buildinfo.Version (%q)", name, currentBuildVersion)
		}
		for _, forbidden := range []string{"/home/", "192.168.", "MAFB-"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s must not contain sensitive literal %q", name, forbidden)
			}
		}
	}
	checkZeroPrivacy("schema_manifest.json", manifestRaw)

	for _, name := range wantGolden {
		raw := readEinkContractFile(t, name)
		checkZeroPrivacy(name, raw)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := manifest.Files[name]
		if !reContractLowerHex64.MatchString(wantSHA) {
			t.Fatalf("manifest.files[%q] digest %q must be 64 lowercase hex chars", name, wantSHA)
		}
		if gotSHA != wantSHA {
			t.Fatalf("SHA-256 mismatch for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
		assertEinkContractRequiredPaths(t, name, raw, manifest.RequiredFields[name])
	}

	// Verify all manifest koreader.* key vectors match production validateClientSetting.
	val := `{"auto_crop":true}`
	for _, vec := range manifest.KOReaderSettings.KeyVectors.Valid {
		if err := validateClientSetting(vec.Key, &val); err != nil {
			t.Fatalf("valid koreader vector %s (%q) rejected: %v", vec.Name, vec.Key, err)
		}
	}
	for _, vec := range manifest.KOReaderSettings.KeyVectors.Invalid {
		if err := validateClientSetting(vec.Key, &val); err == nil {
			t.Fatalf("invalid koreader vector %s (%q) unexpectedly accepted", vec.Name, vec.Key)
		}
	}
}

func TestEinkOffloadContractEndToEndHTTP(t *testing.T) {
	// Parse all golden contracts strictly first.
	var manifest einkContractManifest
	if err := decodeEinkContractStrictJSON(readEinkContractFile(t, "schema_manifest.json"), &manifest); err != nil {
		t.Fatalf("decode schema_manifest.json: %v", err)
	}
	var authGolden einkContractAuthStatusGolden
	if err := decodeEinkContractStrictJSON(readEinkContractFile(t, "auth_status_capabilities.golden.json"), &authGolden); err != nil {
		t.Fatalf("decode auth_status_capabilities.golden.json: %v", err)
	}
	var presetsGolden einkContractPresetsAndQueryGolden
	if err := decodeEinkContractStrictJSON(readEinkContractFile(t, "offload_presets_and_query.golden.json"), &presetsGolden); err != nil {
		t.Fatalf("decode offload_presets_and_query.golden.json: %v", err)
	}
	var fallbackGolden einkContractFallbackGolden
	if err := decodeEinkContractStrictJSON(readEinkContractFile(t, "offload_fallback_headers.golden.json"), &fallbackGolden); err != nil {
		t.Fatalf("decode offload_fallback_headers.golden.json: %v", err)
	}

	// 1. Verify all 4 preset expansions 1:1 against offload_presets_and_query.golden.json.
	for presetName, want := range presetsGolden.Presets {
		spec, err := parseEinkOffloadQuery(url.Values{"eink_preset": {presetName}})
		if err != nil {
			t.Fatalf("parseEinkOffloadQuery(preset=%s): %v", presetName, err)
		}
		p := spec.params
		if p.Crop != want.Crop || p.Descreen != want.Descreen || p.DescreenAdaptive != want.DescreenAdaptive ||
			p.Kernel != want.Resample || p.USMAmount != want.USM || p.USMRadius != want.USMR || p.USMThreshold != want.USMT ||
			p.AutoLevels != want.AutoLevels || p.Gray != want.Gray || p.Gamma != want.Gamma ||
			p.Invert != want.Invert || p.AntiRainbow != want.AntiRainbow || p.Dither != want.Dither ||
			p.Format != want.Fmt || p.Quality != want.Q {
			t.Fatalf("preset %q mismatch:\n got=%+v\nwant=%+v", presetName, p, want)
		}
		gotGrayMime := "image/jpeg"
		if p.EffectiveFormat() == einkimg.FormatPNG {
			gotGrayMime = "image/png"
		}
		if gotGrayMime != want.EffectiveMimeGray {
			t.Fatalf("preset %q gray mime = %q, want %q", presetName, gotGrayMime, want.EffectiveMimeGray)
		}
		colorSpec, err := parseEinkOffloadQuery(url.Values{"eink_preset": {presetName}, "gray": {"0"}})
		if err != nil {
			t.Fatalf("parseEinkOffloadQuery(preset=%s, gray=0): %v", presetName, err)
		}
		gotColorMime := "image/jpeg"
		if colorSpec.params.EffectiveFormat() == einkimg.FormatPNG {
			gotColorMime = "image/png"
		}
		if gotColorMime != want.EffectiveMimeColor {
			t.Fatalf("preset %q color mime = %q, want %q", presetName, gotColorMime, want.EffectiveMimeColor)
		}
	}

	// 2. Spin up real Server + Store + Archive + Cache for full HTTP contract verification.
	srv, store, _, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	const ownerPass = "ContractOwner123!"
	const readerPass = "ContractReader123!"
	if _, err := store.ClaimAdmin(ctx, "contract-owner", ownerPass); err != nil {
		t.Fatal(err)
	}
	readerUser, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:     "contract-reader",
		Password:     readerPass,
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "contract-owner", true, "contract-test")
	if err != nil {
		t.Fatal(err)
	}
	readerAPIKey, _, err := store.CreateAPIKeyForUser(ctx, readerUser.ID, "koreader-contract")
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()

	// 2a. Verify GET /admin/api/auth/status across unauthenticated, Session Cookie, X-API-Key, X-Auth-Token, Basic, and disabled toggle.
	t.Run("auth_status_capabilities", func(t *testing.T) {
		// Unauthenticated: zero capabilities, zero version/codename.
		reqUnauth := httptest.NewRequest(http.MethodGet, "/admin/api/auth/status", nil)
		wUnauth := httptest.NewRecorder()
		handler.ServeHTTP(wUnauth, reqUnauth)
		if wUnauth.Code != http.StatusOK {
			t.Fatalf("unauth status = %d", wUnauth.Code)
		}
		var unauthBody map[string]any
		if err := json.Unmarshal(wUnauth.Body.Bytes(), &unauthBody); err != nil {
			t.Fatal(err)
		}
		if unauthBody["authenticated"] != false || unauthBody["claimed"] != true {
			t.Fatalf("unexpected unauth auth/status: %+v", unauthBody)
		}
		for _, forbidden := range authGolden.Unauthenticated.ForbiddenFields {
			if _, exists := unauthBody[forbidden]; exists {
				t.Fatalf("unauthenticated /admin/api/auth/status leaked forbidden field %q", forbidden)
			}
		}

		// Session Cookie
		checkAuthedStatus := func(label string, mutate func(*http.Request), wantCaps authStatusCapabilities, wantMethod string) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/admin/api/auth/status", nil)
			mutate(req)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s status = %d body=%s", label, w.Code, w.Body.String())
			}
			var body struct {
				Claimed       bool                   `json:"claimed"`
				Authenticated bool                   `json:"authenticated"`
				Method        string                 `json:"method"`
				Capabilities  authStatusCapabilities `json:"capabilities"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s decode: %v", label, err)
			}
			if !body.Claimed || !body.Authenticated || body.Method != wantMethod {
				t.Fatalf("%s auth flags mismatch: %+v", label, body)
			}
			if !reflect.DeepEqual(body.Capabilities, wantCaps) {
				t.Fatalf("%s capabilities mismatch:\n got=%+v\nwant=%+v", label, body.Capabilities, wantCaps)
			}
		}

		checkAuthedStatus("session_cookie", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		}, authGolden.AuthenticatedSession.Capabilities, "session")

		checkAuthedStatus("x_api_key", func(r *http.Request) {
			r.Header.Set("X-API-Key", readerAPIKey)
		}, authGolden.AuthenticatedApiKey.Capabilities, "apikey")

		checkAuthedStatus("x_auth_token", func(r *http.Request) {
			r.Header.Set("X-Auth-Token", ownerSess)
		}, authGolden.AuthenticatedSession.Capabilities, "session")

		checkAuthedStatus("basic_auth", func(r *http.Request) {
			r.SetBasicAuth("contract-owner", ownerPass)
		}, authGolden.AuthenticatedSession.Capabilities, "basic")

		// Disable eink_server_offload_enabled and verify capabilities.eink_offload_v1.enabled flips to false.
		if err := store.SetSetting(ctx, settingEinkServerOffloadEnabled, "false"); err != nil {
			t.Fatal(err)
		}
		checkAuthedStatus("offload_disabled", func(r *http.Request) {
			r.Header.Set("X-API-Key", readerAPIKey)
		}, authGolden.AuthenticatedOffloadDisabled.Capabilities, "apikey")

		if err := store.SetSetting(ctx, settingEinkServerOffloadEnabled, "true"); err != nil {
			t.Fatal(err)
		}
	})

	// Seed local library + CBZ books for all offload & fallback fixtures.
	libRoot := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-contract", Name: "Contract Lib", ProviderType: database.ProviderLocal, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-contract','lib-contract','s-contract','Contract Series','Contract Series',10,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}

	seedBookWithPage := func(bookID, entryName string, pageBytes []byte, sortNum int) {
		t.Helper()
		cbz := makeEinkContractCBZ(t, map[string][]byte{entryName: pageBytes})
		relPath := filepath.Join("Contract Series", bookID+".cbz")
		fullPath := filepath.Join(libRoot, relPath)
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fullPath, cbz, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,'s-contract','lib-contract',?,'s-contract','',?,?,?, ?,?,'scan')`,
			bookID, filepath.ToSlash(relPath), bookID+".cbz", len(cbz), sortNum, now, now); err != nil {
			t.Fatal(err)
		}
	}

	fixtures := makeContractSyntheticImages(t)
	fixtureBookIDs := make(map[string]string, len(fixtures))
	sortIdx := 1
	for name, rawPNG := range fixtures {
		bookID := "b-" + name
		seedBookWithPage(bookID, "001.png", rawPNG, sortIdx)
		fixtureBookIDs[name] = bookID
		sortIdx++
	}

	// 2b. Verify all 6 offload_presets_and_query.golden.json cases end-to-end over HTTP.
	t.Run("offload_presets_and_query_cases", func(t *testing.T) {
		pngMagic := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
		for _, tc := range presetsGolden.Cases {
			t.Run(tc.Name, func(t *testing.T) {
				bookID := fixtureBookIDs[tc.Fixture]
				reqPath := strings.ReplaceAll(tc.Endpoint, "{bookId}", bookID) + "?" + tc.Query
				req := httptest.NewRequest(http.MethodGet, reqPath, nil)
				req.Header.Set("X-API-Key", readerAPIKey)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("GET %s status=%d body=%s", reqPath, w.Code, w.Body.String())
				}
				if gotCT := w.Header().Get("Content-Type"); gotCT != tc.ExpectedContentType {
					t.Fatalf("Content-Type = %q, want %q", gotCT, tc.ExpectedContentType)
				}
				if fb := w.Header().Get("X-MA-Offload-Fallback"); fb != "" {
					t.Fatalf("unexpected fallback header %q", fb)
				}
				for hdr, wantVal := range tc.ExpectedHeaders {
					if gotVal := w.Header().Get(hdr); gotVal != wantVal {
						t.Fatalf("header %s = %q, want %q", hdr, gotVal, wantVal)
					}
				}
				etag := w.Header().Get("ETag")
				if !strings.Contains(etag, "-eink-") {
					t.Fatalf("expected -eink- ETag, got %q", etag)
				}
				body := w.Body.Bytes()
				if tc.ExpectGrayscaleNonInterlacedPNG {
					if len(body) < 33 || !bytes.Equal(body[:8], pngMagic) || body[24] != 8 || body[25] != 0 || body[28] != 0 {
						t.Fatalf("expected 8-bit grayscale non-interlaced PNG (ColorType=0, Interlace=0)")
					}
					if _, err := png.Decode(bytes.NewReader(body)); err != nil {
						t.Fatalf("png.Decode: %v", err)
					}
				} else if tc.ExpectedContentType == "image/jpeg" {
					if _, err := jpeg.Decode(bytes.NewReader(body)); err != nil {
						t.Fatalf("jpeg.Decode: %v", err)
					}
				}
			})
		}
	})

	// 2c. Verify all 6 offload_fallback_headers.golden.json cases end-to-end over HTTP.
	fallbackPayloads := map[string]struct {
		entryName string
		raw       []byte
	}{
		"offload_disabled":     {"001.png", fixtures["color_page"]},
		"pixel_bomb_40m":       {"001.jpg", makeSyntheticOversizedJPEG(8000, 8000)},
		"pixel_bomb_16bit_png": {"001.png", makeSynthetic16BitPNGHeader(5000, 5000)},
		"animated_gif":         {"001.gif", makeSyntheticAnimatedGIF(t)},
		"animated_webp":        {"001.webp", makeSyntheticAnimatedWebP()},
		"queue_timeout":        {"001.png", fixtures["fullbleed_spread"]},
	}

	countOffloadCacheEntries := func(bookID string) int {
		t.Helper()
		var n int
		if err := store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM cache_entries WHERE cache_type='page' AND cache_key LIKE ?`, bookID+":%:einkv1:%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("offload_fallback_cases", func(t *testing.T) {
		for _, tc := range fallbackGolden.Cases {
			t.Run(tc.Name, func(t *testing.T) {
				payload, ok := fallbackPayloads[tc.Name]
				if !ok {
					t.Fatalf("unmapped fallback test case %q", tc.Name)
				}
				bookID := "b-fb-" + tc.Name
				seedBookWithPage(bookID, payload.entryName, payload.raw, sortIdx)
				sortIdx++

				switch tc.Name {
				case "offload_disabled":
					if err := store.SetSetting(ctx, settingEinkServerOffloadEnabled, "false"); err != nil {
						t.Fatal(err)
					}
					defer func() { _ = store.SetSetting(ctx, settingEinkServerOffloadEnabled, "true") }()
				case "queue_timeout":
					origTimeout := einkOffloadQueueTimeout
					einkOffloadQueueTimeout = 25 * time.Millisecond
					defer func() { einkOffloadQueueTimeout = origTimeout }()
					held := cap(lowBandwidthWorkers)
					for range held {
						lowBandwidthWorkers <- struct{}{}
					}
					defer func() {
						for range held {
							<-lowBandwidthWorkers
						}
					}()
				}

				req := httptest.NewRequest(http.MethodGet, "/api/v1/books/"+bookID+"/pages/1?eink=1&eink_preset=crisp_bw&u="+readerUser.ID, nil)
				req.Header.Set("X-API-Key", readerAPIKey)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)

				if w.Code != tc.ExpectedStatus {
					t.Fatalf("status=%d, want %d (body=%q)", w.Code, tc.ExpectedStatus, w.Body.String())
				}
				for hdr, wantVal := range tc.RequiredHeaders {
					if gotVal := w.Header().Get(hdr); gotVal != wantVal {
						t.Fatalf("header %s = %q, want %q", hdr, gotVal, wantVal)
					}
				}
				if tc.ForbiddenETagSubstring != "" && strings.Contains(w.Header().Get("ETag"), tc.ForbiddenETagSubstring) {
					t.Fatalf("fallback ETag %q must not contain %q", w.Header().Get("ETag"), tc.ForbiddenETagSubstring)
				}
				if tc.MustReturnOriginalBytes && !bytes.Equal(w.Body.Bytes(), payload.raw) {
					t.Fatalf("fallback body len=%d did not match original bytes len=%d", w.Body.Len(), len(payload.raw))
				}
				if tc.MustNotWriteOffloadCache {
					if got := countOffloadCacheEntries(bookID); got != 0 {
						t.Fatalf("fallback unexpectedly wrote %d einkv1 cache entries", got)
					}
				}
			})
		}
	})

	// 2d. Verify all 6 forbiddenLocalOnlyFields from schema_manifest.json are rejected (400 INVALID_CLIENT_SETTING)
	// across top-level value, nested objects/arrays, PATCH changes, and hyphen/uppercase variants, with zero DB persistence.
	t.Run("koreader_forbidden_local_only_fields", func(t *testing.T) {
		if len(manifest.KOReaderSettings.ForbiddenLocalOnlyFields) != 6 {
			t.Fatalf("expected 6 forbiddenLocalOnlyFields in manifest, got %v", manifest.KOReaderSettings.ForbiddenLocalOnlyFields)
		}
		patchSettings := func(body any) *httptest.ResponseRecorder {
			t.Helper()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPatch, "/api/v1/client-settings/user", bytes.NewReader(raw))
			req.Header.Set("X-API-Key", readerAPIKey)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			return w
		}
		listSettings := func() map[string]map[string]any {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/client-settings/user/list", nil)
			req.Header.Set("X-API-Key", readerAPIKey)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("GET client-settings/user/list status=%d body=%s", w.Code, w.Body.String())
			}
			var out map[string]map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		assertRejected := func(label, settingKey string, payload any) {
			t.Helper()
			w := patchSettings(payload)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: status=%d, want 400 (body=%s)", label, w.Code, w.Body.String())
			}
			var errResp map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil {
				t.Fatalf("%s: decode error json: %v", label, err)
			}
			if errResp["error"] != "INVALID_CLIENT_SETTING" {
				t.Fatalf("%s: error=%v, want INVALID_CLIENT_SETTING", label, errResp["error"])
			}
			if listed := listSettings(); listed[settingKey] != nil {
				t.Fatalf("%s: rejected key %q was unexpectedly persisted: %+v", label, settingKey, listed[settingKey])
			}
		}

		for idx, field := range manifest.KOReaderSettings.ForbiddenLocalOnlyFields {
			hyphenUpper := strings.ToUpper(strings.ReplaceAll(field, "_", "-"))
			parts := strings.Split(field, "_")
			for i, p := range parts {
				if len(p) > 0 {
					parts[i] = strings.ToUpper(p[:1]) + p[1:]
				}
			}
			mixedCase := strings.Join(parts, "-")
			key := "koreader.device.forbidden_case_" + string(rune('a'+idx))

			// 1. Top-level object value
			assertRejected(field+"/top_obj", key, map[string]any{
				key: map[string]any{"value": map[string]any{field: "secret-val", "preset": "balanced"}},
			})
			// 2. Top-level JSON string value with uppercase-hyphen variant
			strPayload, _ := json.Marshal(map[string]any{hyphenUpper: "secret-val"})
			assertRejected(field+"/top_str_hyphen_upper", key, map[string]any{
				key: map[string]any{"value": string(strPayload)},
			})
			// 3. Nested object + array value with mixed-case hyphen variant
			assertRejected(field+"/nested_array", key, map[string]any{
				key: map[string]any{"value": map[string]any{
					"profile": map[string]any{
						"entries": []any{map[string]any{mixedCase: true}},
					},
				}},
			})
			// 4. PATCH changes top-level key
			assertRejected(field+"/changes_top", key, map[string]any{
				key: map[string]any{"changes": map[string]any{field: "secret-val"}},
			})
			// 5. PATCH changes top-level hyphen/uppercase variant
			assertRejected(field+"/changes_top_hyphen_upper", key, map[string]any{
				key: map[string]any{"changes": map[string]any{hyphenUpper: "secret-val"}},
			})
			// 6. PATCH changes nested object
			assertRejected(field+"/changes_nested", key, map[string]any{
				key: map[string]any{"changes": map[string]any{
					"network": map[string]any{mixedCase: "secret-val"},
				}},
			})
		}

		// Valid KOReader settings (including a harmless string value equal to "api_key" under a safe field) succeed!
		wOK := patchSettings(map[string]any{
			"koreader.reader.global": map[string]any{
				"value": map[string]any{
					"preset":     "crisp_bw",
					"auto_crop":  true,
					"note_label": "api_key",
				},
			},
		})
		if wOK.Code != http.StatusNoContent {
			t.Fatalf("valid koreader value status=%d, want 204 (body=%s)", wOK.Code, wOK.Body.String())
		}
		wChangesOK := patchSettings(map[string]any{
			"koreader.reader.global": map[string]any{
				"changes": map[string]any{
					"dither": "floyd16",
				},
			},
		})
		if wChangesOK.Code != http.StatusNoContent {
			t.Fatalf("valid koreader changes status=%d, want 204 (body=%s)", wChangesOK.Code, wChangesOK.Body.String())
		}
		listed := listSettings()
		saved, ok := listed["koreader.reader.global"]
		if !ok {
			t.Fatalf("expected koreader.reader.global in list response, got %+v", listed)
		}
		valStr, _ := saved["value"].(string)
		if !strings.Contains(valStr, `"dither":"floyd16"`) || !strings.Contains(valStr, `"preset":"crisp_bw"`) {
			t.Fatalf("unexpected persisted koreader.reader.global value: %s", valStr)
		}
	})
}
