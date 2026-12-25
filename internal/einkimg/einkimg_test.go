package einkimg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"net/url"
	"testing"
)

func encodePNGBytes(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeSyntheticSpreadWithOuterAndGutter(w, h int) *image.RGBA {
	// 240x120 spread:
	// - 10px outer white margin on all sides
	// - Left artwork at [10,100) x [10,110) (red, 90x100)
	// - 40px white center binding gutter at [100,140)
	// - Right artwork at [140,230) x [10,110) (blue, 90x100)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(10, 10, 100, 110), image.NewUniform(color.RGBA{R: 210, G: 30, B: 30, A: 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(140, 10, 230, 110), image.NewUniform(color.RGBA{R: 30, G: 30, B: 210, A: 255}), image.Point{}, draw.Src)
	return img
}

func TestSpreadOuterAndKCCInnerGutterCropAndPreRotationCropRect(t *testing.T) {
	spread := makeSyntheticSpreadWithOuterAndGutter(240, 120)
	raw := encodePNGBytes(t, spread)

	// part=left + crop=1 -> trims outer 10px + 20px inner gutter -> [10,10,90,100]
	pLeft, err := ParseQuery(url.Values{"crop": {"1"}, "part": {"left"}, "fmt": {"png"}})
	if err != nil {
		t.Fatalf("ParseQuery left: %v", err)
	}
	resLeft, err := ProcessBytes(t.Context(), raw, pLeft)
	if err != nil {
		t.Fatalf("ProcessBytes left: %v", err)
	}
	if resLeft.Meta.OrigSize != (Size{W: 240, H: 120}) {
		t.Fatalf("OrigSize = %+v, want 240x120", resLeft.Meta.OrigSize)
	}
	if resLeft.Meta.CropRect != (Rect{X: 10, Y: 10, W: 90, H: 100}) {
		t.Fatalf("left CropRect = %+v, want {10 10 90 100}", resLeft.Meta.CropRect)
	}
	if resLeft.Meta.OutSize != (Size{W: 90, H: 100}) {
		t.Fatalf("left OutSize = %+v, want 90x100", resLeft.Meta.OutSize)
	}
	if !resLeft.Meta.AppliedOps.Cropped || resLeft.Meta.AppliedOps.Rotated {
		t.Fatalf("left AppliedOps = %+v", resLeft.Meta.AppliedOps)
	}

	// part=right + crop=1 + rotate=90 -> CropRect must stay in PRE-ROTATION original coordinates!
	pRightRot, err := ParseQuery(url.Values{"crop": {"1"}, "part": {"right"}, "rotate": {"90"}, "fmt": {"png"}})
	if err != nil {
		t.Fatalf("ParseQuery right+rot: %v", err)
	}
	resRight, err := ProcessBytes(t.Context(), raw, pRightRot)
	if err != nil {
		t.Fatalf("ProcessBytes right+rot: %v", err)
	}
	if resRight.Meta.CropRect != (Rect{X: 140, Y: 10, W: 90, H: 100}) {
		t.Fatalf("right+rot CropRect = %+v, want pre-rotation {140 10 90 100}", resRight.Meta.CropRect)
	}
	if resRight.Meta.OutSize != (Size{W: 100, H: 90}) {
		t.Fatalf("right+rot OutSize = %+v, want rotated 100x90", resRight.Meta.OutSize)
	}
	if !resRight.Meta.AppliedOps.Cropped || !resRight.Meta.AppliedOps.Rotated {
		t.Fatalf("right+rot AppliedOps = %+v, want cropped=true rotated=true", resRight.Meta.AppliedOps)
	}
	decoded, err := png.Decode(bytes.NewReader(resRight.ImageBytes))
	if err != nil {
		t.Fatalf("png.Decode right+rot: %v", err)
	}
	r, _, b, _ := decoded.At(50, 45).RGBA()
	if b < 45000 || r > 15000 {
		t.Fatalf("right+rot center pixel should be blue artwork, got r=%d b=%d", r, b)
	}
}

func TestFullBleedSpreadPartRightAndZeroTrimStillMarkCropped(t *testing.T) {
	// Full-bleed 200x100 spread with ZERO white margins anywhere.
	fullBleed := image.NewRGBA(image.Rect(0, 0, 200, 100))
	draw.Draw(fullBleed, image.Rect(0, 0, 100, 100), image.NewUniform(color.RGBA{R: 180, G: 40, B: 40, A: 255}), image.Point{}, draw.Src)
	draw.Draw(fullBleed, image.Rect(100, 0, 200, 100), image.NewUniform(color.RGBA{R: 40, G: 180, B: 40, A: 255}), image.Point{}, draw.Src)
	raw := encodePNGBytes(t, fullBleed)

	// part=right with crop=0 still deterministically marks cropped=true.
	pPart, err := ParseQuery(url.Values{"part": {"right"}, "crop": {"0"}, "fmt": {"png"}})
	if err != nil {
		t.Fatal(err)
	}
	resPart, err := ProcessBytes(t.Context(), raw, pPart)
	if err != nil {
		t.Fatal(err)
	}
	if !resPart.Meta.AppliedOps.Cropped {
		t.Fatalf("full-bleed part=right must mark cropped=true, got %+v", resPart.Meta.AppliedOps)
	}
	if resPart.Meta.CropRect != (Rect{X: 100, Y: 0, W: 100, H: 100}) {
		t.Fatalf("full-bleed part=right CropRect = %+v, want {100 0 100 100}", resPart.Meta.CropRect)
	}

	// Single full-bleed page with crop=1 (0px trimmed) still deterministically marks cropped=true.
	pZeroTrim, err := ParseQuery(url.Values{"crop": {"1"}, "part": {"full"}, "fmt": {"png"}})
	if err != nil {
		t.Fatal(err)
	}
	resZeroTrim, err := ProcessBytes(t.Context(), raw, pZeroTrim)
	if err != nil {
		t.Fatal(err)
	}
	if !resZeroTrim.Meta.AppliedOps.Cropped {
		t.Fatalf("crop=1 with 0px trimmed must still mark cropped=true, got %+v", resZeroTrim.Meta.AppliedOps)
	}
	if resZeroTrim.Meta.CropRect != (Rect{X: 0, Y: 0, W: 200, H: 100}) {
		t.Fatalf("zero-trim CropRect = %+v, want {0 0 200 100}", resZeroTrim.Meta.CropRect)
	}
}

func TestWebtoonSubrectHorizontalOnlyCropPreservesVerticalBounds(t *testing.T) {
	// Long vertical webtoon strip 120x600:
	// - Entire strip has 20px left/right white margins.
	// - In slice y=[200, 400), artwork exists ONLY in y=[240, 350) (so top 40px and bottom 50px of slice are white).
	// Subrect crop MUST trim left/right 20px margins ONLY and strictly preserve y=200, h=200!
	strip := image.NewRGBA(image.Rect(0, 0, 120, 600))
	draw.Draw(strip, strip.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(strip, image.Rect(20, 240, 100, 350), image.NewUniform(color.RGBA{R: 50, G: 50, B: 50, A: 255}), image.Point{}, draw.Src)
	raw := encodePNGBytes(t, strip)

	p, err := ParseQuery(url.Values{
		"subrect": {"0,200,120,200"},
		"crop":    {"1"},
		"fmt":     {"png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ProcessBytes(t.Context(), raw, p)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Meta.AppliedOps.Cropped {
		t.Fatalf("subrect must mark cropped=true, got %+v", res.Meta.AppliedOps)
	}
	wantRect := Rect{X: 20, Y: 200, W: 80, H: 200}
	if res.Meta.CropRect != wantRect {
		t.Fatalf("subrect CropRect = %+v, want %+v (horizontal trim only, preserving y/h)", res.Meta.CropRect, wantRect)
	}
	if res.Meta.OutSize != (Size{W: 80, H: 200}) {
		t.Fatalf("subrect OutSize = %+v, want 80x200", res.Meta.OutSize)
	}
}

func TestCropComicMarginsPageNumberProtection(t *testing.T) {
	page := image.NewRGBA(image.Rect(0, 0, 100, 200))
	draw.Draw(page, page.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(page, image.Rect(10, 15, 90, 170), image.NewUniform(color.RGBA{R: 80, G: 130, B: 190, A: 255}), image.Point{}, draw.Src)
	// Narrow isolated page number in the bottom 10%.
	draw.Draw(page, image.Rect(45, 186, 55, 192), image.Black, image.Point{}, draw.Src)

	got := CropComicMargins(page, page.Bounds())
	want := image.Rect(10, 15, 90, 170)
	if got != want {
		t.Fatalf("CropComicMargins = %v, want %v", got, want)
	}
}

func TestRotate90OrientationAndFlags(t *testing.T) {
	// 40x20 image with distinct corner colors: top-left=red, top-right=green, bottom-left=blue, bottom-right=yellow.
	src := image.NewRGBA(image.Rect(0, 0, 40, 20))
	draw.Draw(src, image.Rect(0, 0, 20, 10), image.NewUniform(color.RGBA{R: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(src, image.Rect(20, 0, 40, 10), image.NewUniform(color.RGBA{G: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(src, image.Rect(0, 10, 20, 20), image.NewUniform(color.RGBA{B: 255, A: 255}), image.Point{}, draw.Src)
	draw.Draw(src, image.Rect(20, 10, 40, 20), image.NewUniform(color.RGBA{R: 255, G: 255, A: 255}), image.Point{}, draw.Src)

	p, err := ParseQuery(url.Values{"rotate": {"90"}, "fmt": {"png"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ProcessImage(t.Context(), src, p)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Meta.AppliedOps.Rotated || res.Meta.AppliedOps.Cropped {
		t.Fatalf("AppliedOps = %+v, want rotated=true cropped=false", res.Meta.AppliedOps)
	}
	if res.Meta.OutSize != (Size{W: 20, H: 40}) {
		t.Fatalf("OutSize = %+v, want 20x40", res.Meta.OutSize)
	}
	decoded, err := png.Decode(bytes.NewReader(res.ImageBytes))
	if err != nil {
		t.Fatal(err)
	}
	// After 90 deg CW: original bottom-left (blue) moves to top-left (0..9, 0..19),
	// and original top-left (red) moves to top-right (10..19, 0..19).
	rTL, gTL, bTL, _ := decoded.At(4, 4).RGBA()
	if bTL < 60000 || rTL > 5000 || gTL > 5000 {
		t.Fatalf("rotated top-left = (%d,%d,%d), want blue", rTL, gTL, bTL)
	}
	rTR, gTR, bTR, _ := decoded.At(15, 4).RGBA()
	if rTR < 60000 || gTR > 5000 || bTR > 5000 {
		t.Fatalf("rotated top-right = (%d,%d,%d), want red", rTR, gTR, bTR)
	}
}

func TestDitherFloyd16AndBayer16GrayscaleNonInterlacedPNG(t *testing.T) {
	// Smooth 256x64 gradient covering all 256 shades.
	grad := image.NewRGBA(image.Rect(0, 0, 256, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 256; x++ {
			v := uint8(x)
			grad.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
		}
	}
	raw := encodePNGBytes(t, grad)

	pngMagic := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

	for _, dither := range []string{DitherFloyd16, DitherAtkinson16, DitherBayer16} {
		t.Run(dither, func(t *testing.T) {
			p, err := ParseQuery(url.Values{
				"gray":   {"1"},
				"dither": {dither},
				"fmt":    {"auto"},
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := ProcessBytes(t.Context(), raw, p)
			if err != nil {
				t.Fatal(err)
			}
			if !res.Meta.AppliedOps.Dithered || !res.Meta.AppliedOps.Filtered {
				t.Fatalf("AppliedOps = %+v, want dithered=true filtered=true", res.Meta.AppliedOps)
			}
			if res.Meta.MimeType != "image/png" {
				t.Fatalf("fmt=auto with %s must force image/png, got %q", dither, res.Meta.MimeType)
			}
			// Verify PNG magic and IHDR chunk: 8-bit depth, ColorType=0 (grayscale), Interlace=0 (non-interlaced).
			if len(res.ImageBytes) < 33 || !bytes.Equal(res.ImageBytes[:8], pngMagic) {
				t.Fatalf("missing PNG magic bytes")
			}
			if string(res.ImageBytes[12:16]) != "IHDR" {
				t.Fatalf("first chunk = %q, want IHDR", string(res.ImageBytes[12:16]))
			}
			ihdrW := binary.BigEndian.Uint32(res.ImageBytes[16:20])
			ihdrH := binary.BigEndian.Uint32(res.ImageBytes[20:24])
			bitDepth := res.ImageBytes[24]
			colorType := res.ImageBytes[25]
			interlace := res.ImageBytes[28]
			if ihdrW != 256 || ihdrH != 64 || bitDepth != 8 || colorType != 0 || interlace != 0 {
				t.Fatalf("IHDR = %dx%d depth=%d colorType=%d interlace=%d, want 256x64 depth=8 colorType=0 interlace=0",
					ihdrW, ihdrH, bitDepth, colorType, interlace)
			}

			decoded, err := png.Decode(bytes.NewReader(res.ImageBytes))
			if err != nil {
				t.Fatalf("png.Decode: %v", err)
			}
			grayImg, ok := decoded.(*image.Gray)
			if !ok {
				t.Fatalf("decoded type = %T, want *image.Gray", decoded)
			}
			seen := make(map[uint8]bool)
			for i, px := range grayImg.Pix {
				if px%17 != 0 {
					t.Fatalf("%s produced non-16-level pixel %d at index %d", dither, px, i)
				}
				seen[px] = true
			}
			if len(seen) < 10 {
				t.Fatalf("%s collapsed dynamic range: only %d distinct levels", dither, len(seen))
			}
			// Endpoints must stay clean pure black (0) and pure white (255).
			if grayImg.GrayAt(0, 32).Y != 0 || grayImg.GrayAt(255, 32).Y != 255 {
				t.Fatalf("%s corrupted endpoints: left=%d right=%d", dither, grayImg.GrayAt(0, 32).Y, grayImg.GrayAt(255, 32).Y)
			}
		})
	}
}

func TestSecurityGuardrailsPixelBomb16BitAndAnimations(t *testing.T) {
	// 1. 40M+ pixel JPEG header (8000x8000 = 64M > 40M) without allocating pixels.
	jpeg64M := makeSyntheticJPEGDimensions(t, 8000, 8000)
	if _, _, err := CheckImageSafe(jpeg64M); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("64M JPEG err = %v, want ErrImageTooLarge", err)
	}

	// 2. Single edge > 32768 (40000x100 = 4M pixels, but width 40000 > 32768).
	jpegWide := makeSyntheticJPEGDimensions(t, 40000, 100)
	if _, _, err := CheckImageSafe(jpegWide); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("width>32768 JPEG err = %v, want ErrImageTooLarge", err)
	}

	// 3. 16-bit PNG with 5000x5000 = 25M pixels -> doubled = 50M > 40M -> must reject!
	png16Bit25M := makeMinimalPNGHeader(5000, 5000, 16, 2)
	if _, _, err := CheckImageSafe(png16Bit25M); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("16-bit 25M PNG err = %v, want ErrImageTooLarge", err)
	}
	// Same 5000x5000 as 8-bit PNG (25M <= 40M) passes CheckImageSafe.
	png8Bit25M := makeMinimalPNGHeader(5000, 5000, 8, 2)
	if _, _, err := CheckImageSafe(png8Bit25M); err != nil {
		t.Fatalf("8-bit 25M PNG err = %v, want nil", err)
	}

	// 4. Multi-frame GIF rejected; single-frame GIF accepted.
	palette := color.Palette{color.Black, color.White}
	frame := image.NewPaletted(image.Rect(0, 0, 16, 16), palette)
	var animGIF bytes.Buffer
	if err := gif.EncodeAll(&animGIF, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckImageSafe(animGIF.Bytes()); !errors.Is(err, ErrAnimatedImage) {
		t.Fatalf("animated GIF err = %v, want ErrAnimatedImage", err)
	}
	var stillGIF bytes.Buffer
	if err := gif.Encode(&stillGIF, frame, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckImageSafe(stillGIF.Bytes()); err != nil {
		t.Fatalf("still GIF err = %v, want nil", err)
	}

	// 5. Animated WebP detection (VP8X with animation bit 0x02 or ANIM chunk).
	animWebP := make([]byte, 30)
	copy(animWebP[0:4], "RIFF")
	binary.LittleEndian.PutUint32(animWebP[4:8], 22)
	copy(animWebP[8:12], "WEBP")
	copy(animWebP[12:16], "VP8X")
	binary.LittleEndian.PutUint32(animWebP[16:20], 10)
	animWebP[20] = 0x02 // animation flag
	if !IsAnimatedWebP(animWebP) {
		t.Fatal("expected IsAnimatedWebP=true for VP8X animation flag")
	}
}

func makeSyntheticJPEGDimensions(t *testing.T, w, h uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1)), nil); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	idx := bytes.Index(raw, []byte{0xff, 0xc0})
	if idx < 0 || idx+9 >= len(raw) {
		t.Fatalf("SOF0 marker not found in synthetic JPEG")
	}
	binary.BigEndian.PutUint16(raw[idx+5:idx+7], h)
	binary.BigEndian.PutUint16(raw[idx+7:idx+9], w)
	return raw
}

func makeMinimalPNGHeader(w, h uint32, bitDepth, colorType byte) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], 13)
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = bitDepth
	ihdr[9] = colorType
	buf.Write(ihdr[:])
	var crcBuf [4]byte
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr[:])
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func TestEnvelopeMAEINK01RoundTripAndValidation(t *testing.T) {
	meta := EnvelopeMeta{
		AppliedOps: AppliedOps{
			Cropped:  true,
			Rotated:  true,
			Filtered: true,
			Fitted:   true,
			Dithered: true,
		},
		OrigSize: Size{W: 2400, H: 1600},
		CropRect: Rect{X: 1200, Y: 40, W: 1120, H: 1520},
		OutSize:  Size{W: 1072, H: 1448},
		Preset:   PresetCrispBW,
		MimeType: "image/png",
	}
	payload := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}

	env, err := EncodeEnvelope(meta, payload)
	if err != nil {
		t.Fatalf("EncodeEnvelope: %v", err)
	}
	if string(env[:8]) != EnvelopeMagic {
		t.Fatalf("magic = %q, want %q", string(env[:8]), EnvelopeMagic)
	}
	gotMeta, gotPayload, err := DecodeEnvelope(env)
	if err != nil {
		t.Fatalf("DecodeEnvelope: %v", err)
	}
	if gotMeta != meta {
		t.Fatalf("meta mismatch:\ngot:  %+v\nwant: %+v", gotMeta, meta)
	}
	if !bytes.Equal(gotPayload, payload) {
		t.Fatalf("payload mismatch: got %x want %x", gotPayload, payload)
	}

	// Reject malformed envelopes.
	for name, bad := range map[string][]byte{
		"too_short":     []byte("MAEINK01"),
		"bad_magic":     []byte("BADMAGIC\x00\x00\x00\x02{}"),
		"zero_meta_len": []byte("MAEINK01\x00\x00\x00\x00"),
		"truncated":     []byte("MAEINK01\x00\x00\x00\x20{\"preset\":\"fast\"}"),
		"oversize_meta": []byte("MAEINK01\x7f\xff\xff\xff{}"),
		"bad_json":      []byte("MAEINK01\x00\x00\x00\x05{bad!"),
	} {
		if _, _, err := DecodeEnvelope(bad); !errors.Is(err, ErrInvalidEnvelope) {
			t.Errorf("%s: err = %v, want ErrInvalidEnvelope", name, err)
		}
	}
}

func TestStreamingScratchBudgetUnder1MiBAndAllKernelsAndFilters(t *testing.T) {
	// Verify streaming scratch stays strictly < 1 MiB across extreme widths & worst-case filter params.
	for _, tc := range []struct {
		preW, preH, dstW, dstH, ch, descreen int
		kernel                               string
	}{
		{4096, 4096, 1440, 1920, 3, 100, KernelLanczos3},
		{16384, 2000, 16384, 2000, 3, 100, KernelLanczos3},
		{32768, 1000, 16384, 500, 3, 100, KernelLanczos3},
		{8192, 4000, 2048, 1000, 1, 100, KernelMitchell},
	} {
		if got := EstimatePass12ScratchBytes(tc.preW, tc.preH, tc.dstW, tc.dstH, tc.ch, tc.descreen, tc.kernel); got >= 1<<20 {
			t.Fatalf("Pass12 scratch for %+v = %d bytes, must be < 1 MiB", tc, got)
		}
		if got := EstimateUSMScratchBytes(tc.dstW, tc.dstH, tc.ch, 3.0); got >= 1<<20 {
			t.Fatalf("USM scratch for %+v = %d bytes, must be < 1 MiB", tc, got)
		}
	}

	// Verify pre-downsampling stays disabled (>= 0.13x) for normal reading ratios
	// and only triggers 2x (< 0.13x) / 4x (< 0.065x) for extreme thumbnail ratios.
	if f := selectPreDownsampleFactor(1000, 1000, 600, 600); f != 1 {
		t.Fatalf("scale 0.6 preFactor = %d, want 1", f)
	}
	if f := selectPreDownsampleFactor(1000, 1000, 400, 400); f != 1 {
		t.Fatalf("scale 0.4 preFactor = %d, want 1", f)
	}
	if f := selectPreDownsampleFactor(1000, 1000, 130, 130); f != 1 {
		t.Fatalf("scale 0.13 preFactor = %d, want 1", f)
	}
	if f := selectPreDownsampleFactor(1000, 1000, 100, 100); f != 2 {
		t.Fatalf("scale 0.10 preFactor = %d, want 2", f)
	}
	if f := selectPreDownsampleFactor(2000, 2000, 100, 100); f != 4 {
		t.Fatalf("scale 0.05 preFactor = %d, want 4", f)
	}

	// Build a high-frequency striped test image (320x320) to exercise descreen,
	// all 6 unified kernels (plus bicubic alias), USM, anti-rainbow, manual levels + gamma + invert.
	src := image.NewRGBA(image.Rect(0, 0, 320, 320))
	for y := 0; y < 320; y++ {
		for x := 0; x < 320; x++ {
			v := uint8(60)
			if (x+y)%2 == 0 {
				v = 200
			}
			src.SetRGBA(x, y, color.RGBA{R: v, G: uint8(min(255, int(v)/2+30)), B: 140, A: 255})
		}
	}

	for _, kernel := range []string{KernelCatmullRom, "bicubic", KernelMitchell, KernelLanczos3, KernelSpline36, KernelBilinear, KernelArea} {
		p, err := ParseQuery(url.Values{
			"w":            {"72"},
			"h":            {"72"},
			"fit":          {"contain"},
			"kernel":       {kernel},
			"descreen":     {"40"},
			"usm":          {"80"},
			"usm_r":        {"1.2"},
			"usm_t":        {"4"},
			"levels":       {"5,95,45"},
			"gamma":        {"1.2"},
			"invert":       {"1"},
			"anti_rainbow": {"1"},
			"fmt":          {"jpeg"},
			"q":            {"80"},
		})
		if err != nil {
			t.Fatalf("kernel %s ParseQuery: %v", kernel, err)
		}
		res, err := ProcessImage(t.Context(), src, p)
		if err != nil {
			t.Fatalf("kernel %s ProcessImage: %v", kernel, err)
		}
		if res.Meta.OutSize != (Size{W: 72, H: 72}) || res.Meta.MimeType != "image/jpeg" {
			t.Fatalf("kernel %s meta = %+v", kernel, res.Meta)
		}
		if !res.Meta.AppliedOps.Fitted || !res.Meta.AppliedOps.Filtered || res.Meta.AppliedOps.Dithered {
			t.Fatalf("kernel %s AppliedOps = %+v", kernel, res.Meta.AppliedOps)
		}
		if _, err := jpeg.Decode(bytes.NewReader(res.ImageBytes)); err != nil {
			t.Fatalf("kernel %s invalid jpeg: %v", kernel, err)
		}
	}

	// Verify hue-preserving luminance scaling on color image with gamma > 1.
	colorSrc := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(colorSrc, colorSrc.Bounds(), image.NewUniform(color.RGBA{R: 200, G: 100, B: 50, A: 255}), image.Point{}, draw.Src)
	pColor, err := ParseQuery(url.Values{"gray": {"0"}, "gamma": {"1.5"}, "fmt": {"png"}})
	if err != nil {
		t.Fatal(err)
	}
	resColor, err := ProcessImage(t.Context(), colorSrc, pColor)
	if err != nil {
		t.Fatal(err)
	}
	decColor, err := png.Decode(bytes.NewReader(resColor.ImageBytes))
	if err != nil {
		t.Fatal(err)
	}
	cr, cg, cb, _ := decColor.At(8, 8).RGBA()
	r8, g8, b8 := cr>>8, cg>>8, cb>>8
	if !(r8 < 200 && r8 > g8 && g8 > b8 && b8 > 0) {
		t.Fatalf("hue-preserving color gamma produced (%d,%d,%d)", r8, g8, b8)
	}
	// Ratio R/G should stay close to 2.0 and G/B close to 2.0.
	if float64(r8)/float64(g8) < 1.85 || float64(r8)/float64(g8) > 2.15 {
		t.Fatalf("color hue ratio R/G drifted: (%d,%d,%d)", r8, g8, b8)
	}
}

func TestPresetsCanonicalHashAndContextCancellation(t *testing.T) {
	if DefaultQuality != 85 || DefaultUSMRadius != 1.0 {
		t.Fatalf("defaults drifted from v1.2 §3.3: DefaultQuality=%d DefaultUSMRadius=%v, want 85 / 1.0",
			DefaultQuality, DefaultUSMRadius)
	}

	// Verify ExpandPreset strictly aligns with frozen pipeline_rev=2 contract.
	wantPresets := map[string]struct {
		crop             bool
		descreen         int
		descreenAdaptive bool
		kernel           string
		usm              int
		usmR             float64
		autoLevels       bool
		gamma            float64
		dither           string
		quality          int
	}{
		PresetBalanced: {crop: true, descreen: 20, descreenAdaptive: true, kernel: KernelMitchell, usm: 30, usmR: 1.10, autoLevels: true, gamma: 1.0, dither: DitherNone, quality: 85},
		PresetCrispBW:  {crop: true, descreen: 25, descreenAdaptive: true, kernel: KernelMitchell, usm: 40, usmR: 1.15, autoLevels: true, gamma: 1.0, dither: DitherFloyd16, quality: 85},
		PresetFast:     {crop: true, descreen: 0, descreenAdaptive: false, kernel: KernelCatmullRom, usm: 0, usmR: 1.0, autoLevels: true, gamma: 1.0, dither: DitherNone, quality: 82},
		PresetCustom:   {crop: false, descreen: 0, descreenAdaptive: false, kernel: KernelCatmullRom, usm: 0, usmR: 1.0, autoLevels: false, gamma: 1.0, dither: DitherNone, quality: 85},
	}

	hashes := make(map[string]string)
	for _, preset := range []string{PresetBalanced, PresetCrispBW, PresetFast, PresetCustom} {
		p, ok := ExpandPreset(preset)
		if !ok {
			t.Fatalf("ExpandPreset(%q) failed", preset)
		}
		w := wantPresets[preset]
		if p.Crop != w.crop || p.Descreen != w.descreen || p.DescreenAdaptive != w.descreenAdaptive ||
			p.Kernel != w.kernel || p.USMAmount != w.usm || p.USMRadius != w.usmR || p.USMThreshold != 4 ||
			p.AutoLevels != w.autoLevels || p.Gamma != w.gamma || p.Dither != w.dither ||
			p.Format != FormatAuto || p.Quality != w.quality {
			t.Fatalf("ExpandPreset(%q) = %+v, want %+v", preset, p, w)
		}
		norm, err := p.Normalize()
		if err != nil {
			t.Fatalf("Normalize(%q): %v", preset, err)
		}
		h := norm.CanonicalHash()
		if len(h) != 64 {
			t.Fatalf("CanonicalHash(%q) len = %d", preset, len(h))
		}
		if prev, dup := hashes[h]; dup {
			t.Fatalf("preset %q collided with %q", preset, prev)
		}
		hashes[h] = preset
	}

	// Explicit fmt=jpeg without explicit dither must normalize implicit preset dithering to none.
	pJPEG, err := ParseQuery(url.Values{"preset": {"crisp_bw"}, "fmt": {"jpeg"}})
	if err != nil {
		t.Fatal(err)
	}
	if pJPEG.Dither != DitherNone || pJPEG.EffectiveFormat() != FormatJPEG {
		t.Fatalf("crisp_bw + fmt=jpeg without dither = %+v, want dither=none jpeg", pJPEG)
	}

	// Equivalent query formats ("jpg" vs "jpeg", "bicubic" vs "catmullrom", "gamma=1" vs "gamma=1.00") must produce identical CanonicalHash.
	p1, err := ParseQuery(url.Values{"preset": {"fast"}, "kernel": {"bicubic"}, "fmt": {"jpg"}, "gamma": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := ParseQuery(url.Values{"preset": {"fast"}, "kernel": {"catmullrom"}, "fmt": {"jpeg"}, "gamma": {"1.00"}})
	if err != nil {
		t.Fatal(err)
	}
	if p1.CanonicalHash() != p2.CanonicalHash() {
		t.Fatalf("equivalent queries diverged: %s vs %s", p1.CanonicalHash(), p2.CanonicalHash())
	}

	// Changing descreen_adaptive must alter CanonicalHash.
	pAdaptOn, err := ParseQuery(url.Values{"preset": {"crisp_bw"}, "descreen_adaptive": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	pAdaptOff, err := ParseQuery(url.Values{"preset": {"crisp_bw"}, "descreen_adaptive": {"0"}})
	if err != nil {
		t.Fatal(err)
	}
	if pAdaptOn.CanonicalHash() == pAdaptOff.CanonicalHash() {
		t.Fatalf("descreen_adaptive=1 and descreen_adaptive=0 must not share CanonicalHash")
	}

	// Non-custom preset=fast + explicit descreen>0 without descreen_adaptive auto-enables adaptive gating,
	// while bare fast, fast+descreen_adaptive=0, fast+descreen=0, and custom+descreen>0 preserve fixed/off behavior.
	pFastWithDescreen, err := ParseQuery(url.Values{"preset": {"fast"}, "descreen": {"25"}})
	if err != nil {
		t.Fatal(err)
	}
	if pFastWithDescreen.Descreen != 25 || !pFastWithDescreen.DescreenAdaptive {
		t.Fatalf("preset=fast&descreen=25 = %+v, want Descreen=25 DescreenAdaptive=true", pFastWithDescreen)
	}
	pFastExplicitOff, err := ParseQuery(url.Values{"preset": {"fast"}, "descreen": {"25"}, "descreen_adaptive": {"0"}})
	if err != nil {
		t.Fatal(err)
	}
	if pFastExplicitOff.Descreen != 25 || pFastExplicitOff.DescreenAdaptive {
		t.Fatalf("preset=fast&descreen=25&descreen_adaptive=0 = %+v, want DescreenAdaptive=false", pFastExplicitOff)
	}
	pFastZeroDescreen, err := ParseQuery(url.Values{"preset": {"fast"}, "descreen": {"0"}})
	if err != nil {
		t.Fatal(err)
	}
	if pFastZeroDescreen.Descreen != 0 || pFastZeroDescreen.DescreenAdaptive {
		t.Fatalf("preset=fast&descreen=0 = %+v, want DescreenAdaptive=false", pFastZeroDescreen)
	}
	pCustomWithDescreen, err := ParseQuery(url.Values{"preset": {"custom"}, "descreen": {"25"}})
	if err != nil {
		t.Fatal(err)
	}
	if pCustomWithDescreen.Descreen != 25 || pCustomWithDescreen.DescreenAdaptive {
		t.Fatalf("preset=custom&descreen=25 = %+v, want DescreenAdaptive=false", pCustomWithDescreen)
	}

	// fit=original must NOT set AppliedOps.Fitted even when w/h are non-zero.
	pOrig, err := ParseQuery(url.Values{"w": {"800"}, "h": {"1200"}, "fit": {"original"}})
	if err != nil {
		t.Fatal(err)
	}
	if pOrig.AppliedOps().Fitted {
		t.Fatalf("fit=original must set fitted=false")
	}

	// Canceled context must abort cleanly.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	img := image.NewGray(image.Rect(0, 0, 64, 64))
	if _, err := ProcessImage(ctx, img, DefaultParams()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ProcessImage err = %v, want context.Canceled", err)
	}
}

func TestMultiTileUSMSeamlessAtBoundary(t *testing.T) {
	// Width 4120 triggers multi-tile USM (tileWMax=2048); verify column 2047..2049 seam has zero discontinuity
	// against a horizontal-only reference stripe repeated uniformly across the seam.
	const w, h = 4120, 12
	gray := image.NewGray(image.Rect(0, 0, w, h))
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			v := uint8(80)
			if y >= h/2 {
				v = 200
			}
			gray.SetGray(x, y, color.Gray{Y: v})
			rgba.SetRGBA(x, y, color.RGBA{R: v, G: v / 2, B: 100, A: 255})
		}
	}
	if err := applyUSMGray(t.Context(), gray, 100, 1.5, 2); err != nil {
		t.Fatalf("applyUSMGray: %v", err)
	}
	if err := applyUSMRGBA(t.Context(), rgba, 100, 1.5, 2); err != nil {
		t.Fatalf("applyUSMRGBA: %v", err)
	}
	// Since input is horizontally constant, every column along a row must match identically across tile seam x=2048.
	for y := 0; y < h; y++ {
		wantG := gray.GrayAt(100, y).Y
		wantC := rgba.RGBAAt(100, y)
		for x := 2040; x <= 2056; x++ {
			if got := gray.GrayAt(x, y).Y; got != wantG {
				t.Fatalf("gray USM tile seam mismatch at (%d,%d): got %d want %d", x, y, got, wantG)
			}
			if got := rgba.RGBAAt(x, y); got != wantC {
				t.Fatalf("rgba USM tile seam mismatch at (%d,%d): got %+v want %+v", x, y, got, wantC)
			}
		}
	}
}

func makeMinimalGrayTIFFHeader(w, h, bitsPerSample uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{'I', 'I'})
	_ = binary.Write(&buf, binary.LittleEndian, uint16(42))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	// 5 IFD entries sorted by tag ID: ImageWidth, ImageLength, BitsPerSample, Compression, Photometric
	_ = binary.Write(&buf, binary.LittleEndian, uint16(5))
	writeEntry := func(tag, typ uint16, count, val uint32) {
		_ = binary.Write(&buf, binary.LittleEndian, tag)
		_ = binary.Write(&buf, binary.LittleEndian, typ)
		_ = binary.Write(&buf, binary.LittleEndian, count)
		_ = binary.Write(&buf, binary.LittleEndian, val)
	}
	writeEntry(256, 4, 1, w)
	writeEntry(257, 4, 1, h)
	writeEntry(258, 3, 1, bitsPerSample)
	writeEntry(259, 3, 1, 1) // uncompressed
	writeEntry(262, 3, 1, 1) // BlackIsZero
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	return buf.Bytes()
}

func TestSubrectOverflowAnd16BitTIFFGuard(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 100, 100))

	// Signed int overflow in Subrect.X/Y must return ErrEmptySubrect instead of flipping image.Rect.
	for _, sr := range []*Rect{
		{X: math.MaxInt - 5, Y: 0, W: 100, H: 50},
		{X: 0, Y: math.MaxInt - 5, W: 50, H: 100},
		{X: 100, Y: 0, W: 10, H: 10},
		{X: 0, Y: 100, W: 10, H: 10},
	} {
		p := DefaultParams()
		p.Subrect = sr
		if _, err := ResolveRegion(t.Context(), img, p); !errors.Is(err, ErrEmptySubrect) {
			t.Fatalf("ResolveRegion(%+v) err = %v, want ErrEmptySubrect", sr, err)
		}
	}

	// Partial overlap near edge must clamp safely without overflow even with huge W/H.
	pClamp := DefaultParams()
	pClamp.Subrect = &Rect{X: 80, Y: 90, W: math.MaxInt, H: math.MaxInt}
	got, err := ResolveRegion(t.Context(), img, pClamp)
	if err != nil {
		t.Fatalf("ResolveRegion partial clamp: %v", err)
	}
	want := image.Rect(80, 90, 100, 100)
	if got != want {
		t.Fatalf("ResolveRegion partial clamp = %v, want %v", got, want)
	}

	// 16-bit TIFF exceeding 20M pixels (5000x5000 = 25M) must be rejected by CheckImageSafe,
	// whereas 8-bit 25M TIFF and 16-bit 16M TIFF (4000x4000) remain allowed.
	tiff16TooBig := makeMinimalGrayTIFFHeader(5000, 5000, 16)
	if _, fmtName, err := CheckImageSafe(tiff16TooBig); !errors.Is(err, ErrImageTooLarge) || fmtName != "tiff" {
		t.Fatalf("CheckImageSafe(16-bit 25M TIFF) = (%q, %v), want (tiff, ErrImageTooLarge)", fmtName, err)
	}
	tiff8Allowed := makeMinimalGrayTIFFHeader(5000, 5000, 8)
	if _, fmtName, err := CheckImageSafe(tiff8Allowed); err != nil || fmtName != "tiff" {
		t.Fatalf("CheckImageSafe(8-bit 25M TIFF) = (%q, %v), want (tiff, nil)", fmtName, err)
	}
	tiff16Allowed := makeMinimalGrayTIFFHeader(4000, 4000, 16)
	if _, fmtName, err := CheckImageSafe(tiff16Allowed); err != nil || fmtName != "tiff" {
		t.Fatalf("CheckImageSafe(16-bit 16M TIFF) = (%q, %v), want (tiff, nil)", fmtName, err)
	}
}
