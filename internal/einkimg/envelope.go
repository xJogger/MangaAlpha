package einkimg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
)

const (
	EnvelopeMagic        = "MAEINK01"
	envelopeHeaderBytes  = 8 + 4 // 8B magic + uint32 big-endian metaLen
	maxEnvelopeMetaBytes = 1 << 20
)

// EncodeEnvelope packs metadata JSON and image bytes into the MAEINK01 binary envelope:
// 8B ASCII magic "MAEINK01" + uint32 big-endian metaLen + JSON(EnvelopeMeta) + imageBytes.
func EncodeEnvelope(meta EnvelopeMeta, imageBytes []byte) ([]byte, error) {
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("einkimg: marshal envelope meta: %w", err)
	}
	if len(metaJSON) == 0 || len(metaJSON) > maxEnvelopeMetaBytes {
		return nil, ErrInvalidEnvelope
	}
	out := make([]byte, envelopeHeaderBytes+len(metaJSON)+len(imageBytes))
	copy(out[:8], EnvelopeMagic)
	binary.BigEndian.PutUint32(out[8:12], uint32(len(metaJSON)))
	copy(out[12:12+len(metaJSON)], metaJSON)
	copy(out[12+len(metaJSON):], imageBytes)
	return out, nil
}

// DecodeEnvelope unpacks and validates a MAEINK01 binary envelope.
func DecodeEnvelope(raw []byte) (EnvelopeMeta, []byte, error) {
	if len(raw) < envelopeHeaderBytes {
		return EnvelopeMeta{}, nil, ErrInvalidEnvelope
	}
	if string(raw[:8]) != EnvelopeMagic {
		return EnvelopeMeta{}, nil, ErrInvalidEnvelope
	}
	metaLen := binary.BigEndian.Uint32(raw[8:12])
	if metaLen == 0 || metaLen > maxEnvelopeMetaBytes {
		return EnvelopeMeta{}, nil, ErrInvalidEnvelope
	}
	metaEnd := uint64(envelopeHeaderBytes) + uint64(metaLen)
	if metaEnd > uint64(len(raw)) {
		return EnvelopeMeta{}, nil, ErrInvalidEnvelope
	}
	var meta EnvelopeMeta
	if err := json.Unmarshal(raw[envelopeHeaderBytes:metaEnd], &meta); err != nil {
		return EnvelopeMeta{}, nil, fmt.Errorf("%w: %v", ErrInvalidEnvelope, err)
	}
	imgBytes := append([]byte(nil), raw[metaEnd:]...)
	return meta, imgBytes, nil
}

// EncodeEnvelope serializes r into MAEINK01 binary envelope format.
func (r Result) EncodeEnvelope() ([]byte, error) {
	return EncodeEnvelope(r.Meta, r.ImageBytes)
}

// EncodeImage encodes img into non-interlaced PNG (8-bit ColorType=0 for *image.Gray)
// or JPEG according to p.EffectiveFormat() and p.Quality.
func EncodeImage(img image.Image, p Params) ([]byte, string, error) {
	norm, err := p.Normalize()
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	if norm.EffectiveFormat() == FormatPNG {
		enc := png.Encoder{CompressionLevel: png.DefaultCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, "", fmt.Errorf("einkimg: encode png: %w", err)
		}
		return buf.Bytes(), "image/png", nil
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: norm.Quality}); err != nil {
		return nil, "", fmt.Errorf("einkimg: encode jpeg: %w", err)
	}
	return buf.Bytes(), "image/jpeg", nil
}

// RenderRegion renders an explicit source rectangle to exact target dimensions (dstW x dstH)
// using the full streaming descreen -> resample -> anti_rainbow -> USM -> LUT -> dither pipeline.
// Used directly by internal/kobo and ProcessImage.
func RenderRegion(ctx context.Context, src image.Image, region image.Rectangle, dstW, dstH int, p Params) (image.Image, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	norm, err := p.Normalize()
	if err != nil {
		return nil, err
	}
	clamped := region.Intersect(src.Bounds())
	if clamped.Empty() || dstW <= 0 || dstH <= 0 {
		return nil, ErrInvalidParams
	}
	if dstW > MaxOutputEdge || dstH > MaxOutputEdge || dstW > MaxOutputPixels/dstH {
		return nil, ErrImageTooLarge
	}

	var vw, vh int
	if norm.Rotate == 90 || norm.Rotate == 270 {
		vw, vh = clamped.Dy(), clamped.Dx()
	} else {
		vw, vh = clamped.Dx(), clamped.Dy()
	}
	preFactor := selectPreDownsampleFactor(vw, vh, dstW, dstH)
	view := newOrientedView(src, clamped, norm.Rotate, preFactor)

	srcSigma, hasDescreen, effUSM := ResolveScaleAdaptiveSpatial(vw, vh, dstW, dstH, norm.Descreen, norm.USMAmount, norm.DescreenAdaptive)
	preSigma, hasPreDescreen := resolvePreSpaceDescreenSigma(srcSigma, hasDescreen, preFactor)

	out, err := runDescreenAndResample(ctx, &view, dstW, dstH, norm.Gray, hasPreDescreen, preSigma, norm.Kernel)
	if err != nil {
		return nil, err
	}

	if norm.Gray {
		grayImg := out.(*image.Gray)
		if effUSM > 0 {
			if err := applyUSMGray(ctx, grayImg, effUSM, norm.USMRadius, norm.USMThreshold); err != nil {
				return nil, err
			}
		}
		if err := applyToneLUTGray(ctx, grayImg, norm); err != nil {
			return nil, err
		}
		switch norm.Dither {
		case DitherFloyd16:
			if err := applyDitherFloyd16(ctx, grayImg); err != nil {
				return nil, err
			}
		case DitherAtkinson16:
			if err := applyDitherAtkinson16(ctx, grayImg); err != nil {
				return nil, err
			}
		case DitherBayer16:
			if err := applyDitherBayer16(ctx, grayImg); err != nil {
				return nil, err
			}
		}
		return grayImg, nil
	}

	rgbaImg := out.(*image.RGBA)
	if norm.AntiRainbow {
		if err := applyAntiRainbowRGB(ctx, rgbaImg); err != nil {
			return nil, err
		}
	}
	if effUSM > 0 {
		if err := applyUSMRGBA(ctx, rgbaImg, effUSM, norm.USMRadius, norm.USMThreshold); err != nil {
			return nil, err
		}
	}
	if err := applyToneLUTRGBA(ctx, rgbaImg, norm); err != nil {
		return nil, err
	}
	return rgbaImg, nil
}

// ProcessImage runs the complete e-ink offload pipeline on a decoded image.Image.
func ProcessImage(ctx context.Context, src image.Image, p Params) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if src == nil || src.Bounds().Empty() {
		return Result{}, ErrInvalidParams
	}
	norm, err := p.Normalize()
	if err != nil {
		return Result{}, err
	}

	orig := src.Bounds()
	origW, origH := orig.Dx(), orig.Dy()
	if origW > MaxSourceEdge || origH > MaxSourceEdge || origW > MaxSourcePixels/origH {
		return Result{}, ErrImageTooLarge
	}

	region, err := ResolveRegion(ctx, src, norm)
	if err != nil {
		return Result{}, err
	}

	var rotW, rotH int
	if norm.Rotate == 90 || norm.Rotate == 270 {
		rotW, rotH = region.Dy(), region.Dx()
	} else {
		rotW, rotH = region.Dx(), region.Dy()
	}
	dstW, dstH, err := ComputeTargetSize(rotW, rotH, norm)
	if err != nil {
		return Result{}, err
	}

	rendered, err := RenderRegion(ctx, src, region, dstW, dstH, norm)
	if err != nil {
		return Result{}, err
	}
	encoded, mimeType, err := EncodeImage(rendered, norm)
	if err != nil {
		return Result{}, err
	}

	meta := EnvelopeMeta{
		AppliedOps: norm.AppliedOps(),
		OrigSize:   Size{W: origW, H: origH},
		CropRect: Rect{
			X: region.Min.X - orig.Min.X,
			Y: region.Min.Y - orig.Min.Y,
			W: region.Dx(),
			H: region.Dy(),
		},
		OutSize:  Size{W: rendered.Bounds().Dx(), H: rendered.Bounds().Dy()},
		Preset:   norm.Preset,
		MimeType: mimeType,
	}
	return Result{Meta: meta, ImageBytes: encoded}, nil
}

// ProcessBytes validates encoded input bytes (pixel-bomb & animation guardrails),
// decodes, transforms, and encodes the output with MAEINK01 metadata.
func ProcessBytes(ctx context.Context, raw []byte, p Params) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	norm, err := p.Normalize()
	if err != nil {
		return Result{}, err
	}
	src, _, err := DecodeSafe(raw)
	if err != nil {
		return Result{}, err
	}
	return ProcessImage(ctx, src, norm)
}
