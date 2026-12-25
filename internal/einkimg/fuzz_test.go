package einkimg

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"testing"
)

func FuzzEinkOffloadPipeline(f *testing.F) {
	// Seed valid small PNGs, malformed bytes, query strings, and MAEINK01 envelopes.
	small := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 24; x++ {
			small.SetRGBA(x, y, color.RGBA{R: uint8(x * 10), G: uint8(y * 15), B: 128, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, small)
	seedPNG := pngBuf.Bytes()

	f.Add(seedPNG, "preset=crisp_bw&w=16&h=16&part=right&dither=atkinson16&kernel=spline36")
	f.Add(seedPNG, "preset=balanced&rotate=90&descreen=25&descreen_adaptive=1&usm=60&usm_r=1.15&usm_t=4&kernel=bilinear")
	f.Add(seedPNG, "preset=fast&subrect=2,2,12,10&crop=1&gray=1&dither=bayer16&fmt=auto")
	f.Add(seedPNG, "gray=0&anti_rainbow=1&levels=5,95,45&gamma=1.4&invert=1&kernel=mitchell&w=10&h=10")
	f.Add(seedPNG, "fit=original&w=100&h=100&crop=0")
	f.Add([]byte("MAEINK01\x00\x00\x00\x02{}"), "preset=invalid&gamma=NaN")
	f.Add([]byte{0xff, 0xd8, 0xff, 0xc0, 0, 11, 8, 0x1f, 0x40, 0x1f, 0x40, 1, 1, 0x11, 0}, "crop=1")
	f.Add([]byte("not an image"), "subrect=0,0,999999,999999")

	f.Fuzz(func(t *testing.T, raw []byte, rawQuery string) {
		if len(raw) > 256<<10 || len(rawQuery) > 2048 {
			return
		}

		// 1. Envelope decoder must never panic on arbitrary bytes.
		_, _, _ = DecodeEnvelope(raw)

		// 2. Header guard must never panic on arbitrary bytes.
		_, _, _ = CheckImageSafe(raw)

		// 3. Query parser & CanonicalHash must never panic.
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return
		}
		params, err := ParseQuery(q)
		if err != nil {
			return
		}
		if h := params.CanonicalHash(); len(h) != 64 {
			t.Fatalf("CanonicalHash length = %d, want 64", len(h))
		}

		// Cap output dimensions in fuzz execution to keep iterations fast and bounded.
		if params.Width > 256 {
			params.Width = 256
		}
		if params.Height > 256 {
			params.Height = 256
		}

		// 4. Full pipeline execution + MAEINK01 roundtrip when valid.
		res, err := ProcessBytes(context.Background(), raw, params)
		if err != nil {
			return
		}
		if res.Meta.OutSize.W <= 0 || res.Meta.OutSize.H <= 0 {
			t.Fatalf("invalid OutSize: %+v", res.Meta.OutSize)
		}
		if res.Meta.AppliedOps != params.AppliedOps() {
			t.Fatalf("AppliedOps mismatch: got %+v want %+v", res.Meta.AppliedOps, params.AppliedOps())
		}
		env, err := res.EncodeEnvelope()
		if err != nil {
			t.Fatalf("EncodeEnvelope failed on valid Result: %v", err)
		}
		gotMeta, gotImg, err := DecodeEnvelope(env)
		if err != nil {
			t.Fatalf("DecodeEnvelope failed on self-encoded envelope: %v", err)
		}
		if gotMeta != res.Meta || !bytes.Equal(gotImg, res.ImageBytes) {
			t.Fatalf("envelope roundtrip mismatch")
		}
	})
}
