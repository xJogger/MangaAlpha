package einkimg

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// IsAnimatedWebP inspects WebP RIFF chunks without decoding pixels to reject animated WebP streams.
func IsAnimatedWebP(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	for data = data[12:]; len(data) >= 8; {
		size := uint64(binary.LittleEndian.Uint32(data[4:8]))
		chunk := string(data[:4])
		if chunk == "ANIM" || chunk == "ANMF" || (chunk == "VP8X" && len(data) > 8 && data[8]&0x02 != 0) {
			return true
		}
		next := 8 + size + size%2
		if next > uint64(len(data)) {
			break
		}
		data = data[next:]
	}
	return false
}

// IsSingleFrameGIF walks GIF block headers without decoding pixels or allocating frames.
func IsSingleFrameGIF(data []byte) bool {
	if len(data) < 13 {
		return false
	}
	offset := 13
	if flags := data[10]; flags&0x80 != 0 {
		offset += 3 << (1 + (flags & 7))
	}
	frames := 0
	for offset < len(data) {
		switch data[offset] {
		case 0x3b: // Trailer
			return frames == 1
		case 0x21: // Extension label followed by sub-blocks
			offset += 2
		case 0x2c: // Image descriptor, local palette and LZW code size
			if frames == 1 || len(data)-offset < 10 {
				return false
			}
			frames++
			flags := data[offset+9]
			offset += 11
			if flags&0x80 != 0 {
				offset += 3 << (1 + (flags & 7))
			}
		default:
			return false
		}
		for offset < len(data) {
			size := int(data[offset])
			offset += 1 + size
			if size == 0 {
				break
			}
		}
	}
	return false
}

// Is16BitColorModel reports whether a decoded color model uses 16-bit channels
// (requiring 2x per-channel memory compared to 8-bit buffers across PNG/TIFF/etc.).
func Is16BitColorModel(cm color.Model) bool {
	return cm == color.RGBA64Model ||
		cm == color.NRGBA64Model ||
		cm == color.Gray16Model
}

// Is16BitPNG reports whether a PNG stream uses 16-bit channels (8 bytes/pixel decoded).
func Is16BitPNG(data []byte, cfg image.Config) bool {
	if len(data) > 24 && data[24] == 16 {
		return true
	}
	return Is16BitColorModel(cfg.ColorModel)
}

// CheckImageSafe inspects encoded image headers without decoding full pixel buffers.
// Enforces the 40M pixel bomb cap (halved to 20M for 16-bit PNG/TIFF color models),
// single-edge <= 32768, and rejects multi-frame GIF and animated WebP inputs.
func CheckImageSafe(data []byte) (image.Config, string, error) {
	if len(data) == 0 {
		return image.Config{}, "", ErrUnsupportedFormat
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return image.Config{}, "", fmt.Errorf("%w: %v", ErrUnsupportedFormat, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > MaxSourceEdge || cfg.Height > MaxSourceEdge ||
		cfg.Width > MaxSourcePixels/cfg.Height {
		return image.Config{}, format, ErrImageTooLarge
	}
	switch format {
	case "gif":
		if !IsSingleFrameGIF(data) {
			return image.Config{}, format, ErrAnimatedImage
		}
	case "webp":
		if IsAnimatedWebP(data) {
			return image.Config{}, format, ErrAnimatedImage
		}
	case "png", "jpeg", "bmp", "tiff":
	default:
		return image.Config{}, format, fmt.Errorf("%w: %s", ErrUnsupportedFormat, format)
	}
	is16Bit := Is16BitColorModel(cfg.ColorModel) || (format == "png" && Is16BitPNG(data, cfg))
	if is16Bit && cfg.Width > (MaxSourcePixels/2)/cfg.Height {
		return image.Config{}, format, ErrImageTooLarge
	}
	return cfg, format, nil
}

// DecodeSafe validates headers via CheckImageSafe before decoding pixel buffers.
func DecodeSafe(data []byte) (image.Image, string, error) {
	cfg, format, err := CheckImageSafe(data)
	if err != nil {
		return nil, format, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, format, fmt.Errorf("einkimg: decode %s: %w", format, err)
	}
	if img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil, format, ErrImageTooLarge
	}
	return img, format, nil
}
