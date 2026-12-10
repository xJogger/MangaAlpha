package feedback

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/webp"
)

func makeTestRGBA(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{
				R: uint8((x * 13) % 255),
				G: uint8((y * 19) % 255),
				B: uint8(((x + y) * 7) % 255),
				A: 255,
			})
		}
	}
	return img
}

func makePNGChunk(chunkType string, data []byte) []byte {
	var buf bytes.Buffer
	var sz [4]byte
	binary.BigEndian.PutUint32(sz[:], uint32(len(data)))
	buf.Write(sz[:])
	buf.WriteString(chunkType)
	buf.Write(data)
	crc := crc32.ChecksumIEEE(append([]byte(chunkType), data...))
	binary.BigEndian.PutUint32(sz[:], crc)
	buf.Write(sz[:])
	return buf.Bytes()
}

func makeJPEGSegment(marker byte, payload []byte) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, marker})
	var sz [2]byte
	binary.BigEndian.PutUint16(sz[:], uint16(len(payload)+2))
	buf.Write(sz[:])
	buf.Write(payload)
	return buf.Bytes()
}

func makeRIFFChunk(fourCC string, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(fourCC)
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(len(payload)))
	buf.Write(sz[:])
	buf.Write(payload)
	if len(payload)%2 == 1 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func makeWebPContainer(chunks ...[]byte) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.Write(c)
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(body.Len()))
	out.Write(sz[:])
	out.Write(body.Bytes())
	return out.Bytes()
}

// minimalStaticVP8L1x1 is a valid 1x1 lossless WebP VP8L bitstream payload
// (signature 0x2F, 1x1, no alpha, version 0, single black pixel).
var minimalStaticVP8L1x1 = []byte{
	0x2f, 0x00, 0x00, 0x00, 0x00,
	0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00,
}

// minimalStaticVP8Payload builds a valid 32x24 VP8 keyframe header for container/dimension tests.
func minimalStaticVP8Payload(w, h uint16) []byte {
	payload := make([]byte, 24)
	payload[0] = 0x10 // keyframe (bit 0 == 0)
	payload[3] = 0x9D
	payload[4] = 0x01
	payload[5] = 0x2A
	binary.LittleEndian.PutUint16(payload[6:8], w&0x3FFF)
	binary.LittleEndian.PutUint16(payload[8:10], h&0x3FFF)
	return payload
}

func TestStripPNGMetadataPreservesPixelsAndDropsPrivacyChunks(t *testing.T) {
	var base bytes.Buffer
	srcImg := makeTestRGBA(24, 18)
	if err := png.Encode(&base, srcImg); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()

	// Insert eXIf, tEXt, zTXt, iTXt, tIME right after IHDR (offset 8 + 25 = 33).
	ihdrEnd := 8 + 12 + int(binary.BigEndian.Uint32(raw[8:12]))
	var dirty bytes.Buffer
	dirty.Write(raw[:ihdrEnd])
	dirty.Write(makePNGChunk("eXIf", []byte("MM\x00*GPS_LAT_SECRET_42")))
	dirty.Write(makePNGChunk("tEXt", []byte("Author\x00SECRET_AUTHOR_NAME")))
	dirty.Write(makePNGChunk("zTXt", []byte("Comment\x00\x00SECRET_ZTXT_BODY")))
	dirty.Write(makePNGChunk("iTXt", []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00<xmp>SECRET_XMP</xmp>")))
	dirty.Write(makePNGChunk("tIME", []byte{0x07, 0xEA, 0x0C, 0x0A, 0x12, 0x00, 0x00}))
	dirty.Write(raw[ihdrEnd:])
	// Append trailing bytes after IEND to verify they are discarded too.
	dirty.WriteString("TRAILING_SECRET_PAYLOAD")

	cleaned, mimeType, err := SanitizeAndStripImageEXIF(dirty.Bytes())
	if err != nil {
		t.Fatalf("SanitizeAndStripImageEXIF(PNG): %v", err)
	}
	if mimeType != "image/png" {
		t.Fatalf("mimeType = %q, want image/png", mimeType)
	}
	for _, secret := range []string{
		"GPS_LAT_SECRET_42", "SECRET_AUTHOR_NAME", "SECRET_ZTXT_BODY",
		"SECRET_XMP", "TRAILING_SECRET_PAYLOAD", "eXIf", "tEXt", "zTXt", "iTXt", "tIME",
	} {
		if bytes.Contains(cleaned, []byte(secret)) {
			t.Fatalf("cleaned PNG still contains %q", secret)
		}
	}

	decoded, err := png.Decode(bytes.NewReader(cleaned))
	if err != nil {
		t.Fatalf("cleaned PNG failed png.Decode: %v", err)
	}
	if decoded.Bounds() != srcImg.Bounds() {
		t.Fatalf("bounds = %v, want %v", decoded.Bounds(), srcImg.Bounds())
	}
	for y := range 18 {
		for x := range 24 {
			if decoded.At(x, y) != srcImg.At(x, y) {
				t.Fatalf("pixel mismatch at (%d,%d)", x, y)
			}
		}
	}
}

func TestStripJPEGMetadataDropsAPP1APP13COMAndPreservesImage(t *testing.T) {
	var base bytes.Buffer
	srcImg := makeTestRGBA(32, 24)
	if err := jpeg.Encode(&base, srcImg, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()

	// Inject APP1 (EXIF & XMP), APP13 (IPTC/Photoshop), COM right after SOI (FF D8),
	// plus keep APP0 JFIF and append trailing garbage after EOI.
	var dirty bytes.Buffer
	dirty.Write(raw[:2]) // SOI
	dirty.Write(makeJPEGSegment(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")))
	dirty.Write(makeJPEGSegment(0xE1, []byte("Exif\x00\x00GPS_CAMERA_SERIAL_9999")))
	dirty.Write(makeJPEGSegment(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<xmp>XMP_SECRET</xmp>")))
	dirty.Write(makeJPEGSegment(0xED, []byte("Photoshop 3.0\x00IPTC_PRIVATE_BYLINE")))
	dirty.Write(makeJPEGSegment(0xFE, []byte("JPEG_COMMENT_SECRET")))
	dirty.Write(raw[2:])
	dirty.WriteString("TRAILING_AFTER_EOI_SECRET")

	cleaned, mimeType, err := SanitizeAndStripImageEXIF(dirty.Bytes())
	if err != nil {
		t.Fatalf("SanitizeAndStripImageEXIF(JPEG): %v", err)
	}
	if mimeType != "image/jpeg" {
		t.Fatalf("mimeType = %q, want image/jpeg", mimeType)
	}
	for _, secret := range []string{
		"GPS_CAMERA_SERIAL_9999", "XMP_SECRET", "IPTC_PRIVATE_BYLINE",
		"JPEG_COMMENT_SECRET", "TRAILING_AFTER_EOI_SECRET",
	} {
		if bytes.Contains(cleaned, []byte(secret)) {
			t.Fatalf("cleaned JPEG still contains %q", secret)
		}
	}
	if !bytes.Contains(cleaned, []byte("JFIF\x00")) {
		t.Fatalf("cleaned JPEG dropped benign APP0 JFIF segment")
	}

	origDecoded, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	cleanDecoded, err := jpeg.Decode(bytes.NewReader(cleaned))
	if err != nil {
		t.Fatalf("cleaned JPEG failed jpeg.Decode: %v", err)
	}
	if cleanDecoded.Bounds() != origDecoded.Bounds() {
		t.Fatalf("bounds = %v, want %v", cleanDecoded.Bounds(), origDecoded.Bounds())
	}
	for y := range 24 {
		for x := range 32 {
			if cleanDecoded.At(x, y) != origDecoded.At(x, y) {
				t.Fatalf("lossless strip altered JPEG pixel at (%d,%d)", x, y)
			}
		}
	}
}

func TestStripStaticWebPStripsEXIFXMPAndClearsVP8XBits(t *testing.T) {
	// VP8X flags: ICCP (0x20) | EXIF (0x08) | XMP (0x04) = 0x2C, canvas 1x1 (encoded as 0,0).
	vp8x := [10]byte{0x2C, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	dirty := makeWebPContainer(
		makeRIFFChunk("VP8X", vp8x[:]),
		makeRIFFChunk("ICCP", []byte("FAKE_ICC")),
		makeRIFFChunk("VP8L", minimalStaticVP8L1x1),
		makeRIFFChunk("EXIF", []byte("EXIF_GPS_ODD!")), // odd length (13 bytes) tests RIFF padding
		makeRIFFChunk("XMP ", []byte("<x:xmpmeta>SECRET_WEBP_XMP</x:xmpmeta>")),
	)

	cleaned, mimeType, err := SanitizeAndStripImageEXIF(dirty)
	if err != nil {
		t.Fatalf("SanitizeAndStripImageEXIF(WebP): %v", err)
	}
	if mimeType != "image/webp" {
		t.Fatalf("mimeType = %q, want image/webp", mimeType)
	}
	for _, secret := range []string{"EXIF_GPS_ODD!", "SECRET_WEBP_XMP", "EXIF", "XMP "} {
		if bytes.Contains(cleaned, []byte(secret)) {
			t.Fatalf("cleaned WebP still contains %q", secret)
		}
	}
	if !bytes.Contains(cleaned, []byte("ICCP")) {
		t.Fatalf("cleaned WebP unexpectedly dropped ICCP chunk")
	}

	// Verify updated RIFF file size and VP8X flag bits: 0x0C cleared, 0x20 preserved.
	gotRiffSize := binary.LittleEndian.Uint32(cleaned[4:8])
	if int(gotRiffSize) != len(cleaned)-8 {
		t.Fatalf("RIFF size = %d, want %d", gotRiffSize, len(cleaned)-8)
	}
	if string(cleaned[12:16]) != "VP8X" {
		t.Fatalf("expected VP8X first chunk, got %q", string(cleaned[12:16]))
	}
	gotFlags := cleaned[20]
	if gotFlags != 0x20 {
		t.Fatalf("VP8X flags = 0x%02X, want 0x20 (EXIF/XMP bits 0x0C cleared, ICCP kept)", gotFlags)
	}

	// Verify cleaned WebP is decodable by golang.org/x/image/webp.
	cfg, err := webp.DecodeConfig(bytes.NewReader(cleaned))
	if err != nil {
		t.Fatalf("webp.DecodeConfig(cleaned): %v", err)
	}
	if cfg.Width != 1 || cfg.Height != 1 {
		t.Fatalf("decoded WebP dimensions = %dx%d, want 1x1", cfg.Width, cfg.Height)
	}

	// Also verify simple VP8 and VP8L containers without VP8X pass cleanly.
	simpleVP8L := makeWebPContainer(makeRIFFChunk("VP8L", minimalStaticVP8L1x1))
	if out, mt, err := SanitizeAndStripImageEXIF(simpleVP8L); err != nil || mt != "image/webp" || len(out) == 0 {
		t.Fatalf("simple VP8L failed: mt=%q len=%d err=%v", mt, len(out), err)
	}
	simpleVP8 := makeWebPContainer(makeRIFFChunk("VP8 ", minimalStaticVP8Payload(32, 24)))
	if out, mt, err := SanitizeAndStripImageEXIF(simpleVP8); err != nil || mt != "image/webp" || len(out) == 0 {
		t.Fatalf("simple VP8 failed: mt=%q len=%d err=%v", mt, len(out), err)
	}
}

func TestSanitizeImageRejectsForbiddenFormatsAnimationAndBounds(t *testing.T) {
	// 1. GIF
	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, makeTestRGBA(4, 4), nil); err != nil {
		t.Fatal(err)
	}

	// 2. Animated WebP via VP8X animation flag (0x02)
	animVP8X := [10]byte{0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	animWebPByFlag := makeWebPContainer(
		makeRIFFChunk("VP8X", animVP8X[:]),
		makeRIFFChunk("ANIM", []byte{0, 0, 0, 0, 0, 0}),
		makeRIFFChunk("VP8L", minimalStaticVP8L1x1),
	)

	// 3. Disguised animated WebP (animation bit cleared, but ANMF chunk present)
	disguisedVP8X := [10]byte{0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	animWebPByChunk := makeWebPContainer(
		makeRIFFChunk("VP8X", disguisedVP8X[:]),
		makeRIFFChunk("ANMF", make([]byte, 16)),
		makeRIFFChunk("VP8L", minimalStaticVP8L1x1),
	)

	// 4. Oversized dimensions (> 16384) via VP8X canvas width = 16385 (encoded as 16384 = 0x004000)
	hugeVP8X := [10]byte{0x00, 0, 0, 0, 0x00, 0x40, 0x00, 0, 0, 0}
	hugeWebP := makeWebPContainer(
		makeRIFFChunk("VP8X", hugeVP8X[:]),
		makeRIFFChunk("VP8L", minimalStaticVP8L1x1),
	)

	// 5. Oversized dimensions (> 16384) via PNG IHDR header (without allocating giant pixel buffer)
	var hugeIHDR [13]byte
	binary.BigEndian.PutUint32(hugeIHDR[0:4], 16385)
	binary.BigEndian.PutUint32(hugeIHDR[4:8], 16)
	hugeIHDR[8] = 8 // bit depth
	hugeIHDR[9] = 2 // RGB
	var hugePNG bytes.Buffer
	hugePNG.Write(pngSignature)
	hugePNG.Write(makePNGChunk("IHDR", hugeIHDR[:]))
	hugePNG.Write(makePNGChunk("IDAT", []byte{0x78, 0x9C, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01}))
	hugePNG.Write(makePNGChunk("IEND", nil))

	// 6. Oversized file (> 3 MiB)
	oversized := make([]byte, MaxImageBytes+1)
	copy(oversized, pngSignature)

	// 7. Animated PNG (APNG with acTL chunk before IDAT, and disguised fcTL/fdAT chunks)
	var basePNG bytes.Buffer
	if err := png.Encode(&basePNG, makeTestRGBA(4, 4)); err != nil {
		t.Fatal(err)
	}
	baseRaw := basePNG.Bytes()
	ihdrEnd := 8 + 12 + int(binary.BigEndian.Uint32(baseRaw[8:12]))

	buildPNGWithChunk := func(chunkType string, payload []byte) []byte {
		var buf bytes.Buffer
		buf.Write(baseRaw[:ihdrEnd])
		buf.Write(makePNGChunk(chunkType, payload))
		buf.Write(baseRaw[ihdrEnd:])
		return buf.Bytes()
	}
	var acTLPayload [8]byte
	binary.BigEndian.PutUint32(acTLPayload[0:4], 2) // num_frames=2
	binary.BigEndian.PutUint32(acTLPayload[4:8], 0) // num_plays=infinite
	apngWithAcTL := buildPNGWithChunk("acTL", acTLPayload[:])
	apngWithFcTL := buildPNGWithChunk("fcTL", make([]byte, 26))
	apngWithFdAT := buildPNGWithChunk("fdAT", make([]byte, 8))

	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"svg plain", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"svg xml bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte(`<?xml version="1.0"?><svg></svg>`)...)},
		{"gif89a", gifBuf.Bytes()},
		{"gif87a magic", []byte("GIF87a\x01\x00\x01\x00\x00\x00\x00;")},
		{"apng acTL chunk", apngWithAcTL},
		{"apng fcTL chunk", apngWithFcTL},
		{"apng fdAT chunk", apngWithFdAT},
		{"animated webp flag", animWebPByFlag},
		{"animated webp ANMF chunk", animWebPByChunk},
		{"oversized webp dimension", hugeWebP},
		{"oversized png dimension", hugePNG.Bytes()},
		{"oversized > 3 MiB", oversized},
		{"plain text", []byte("not an image at all")},
		{"truncated jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}},
		{"truncated png", append(append([]byte(nil), pngSignature...), 0, 0, 0, 13, 'I', 'H', 'D', 'R')},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, mt, err := SanitizeAndStripImageEXIF(tc.raw)
			if err == nil {
				t.Fatalf("expected rejection for %s, got mt=%q len=%d", tc.name, mt, len(out))
			}
			if !errors.Is(err, ErrImageInvalid) {
				t.Fatalf("expected ErrImageInvalid for %s, got %v", tc.name, err)
			}
		})
	}
}
