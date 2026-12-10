package feedback

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"
)

const (
	// MaxImageBytes caps each uploaded screenshot at 3 MiB.
	MaxImageBytes = 3 << 20

	// MaxImageDimension caps both width and height at 16384 pixels.
	MaxImageDimension = 16384

	// MaxSubmitImages caps the number of images per feedback submission.
	MaxSubmitImages = 3
)

// ErrImageInvalid indicates an unsupported, oversized, animated, or corrupt image upload.
var ErrImageInvalid = errors.New("图片校验失败")

var (
	pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
	gif87aMagic  = []byte("GIF87a")
	gif89aMagic  = []byte("GIF89a")
)

// SanitizeAndStripImageEXIF validates a PNG, JPEG, or static WebP image strictly at the
// binary chunk/segment level (no full pixel canvas decoding, zero CGO) and losslessly strips
// privacy-bearing metadata chunks/segments:
//   - JPEG: drops APP1 (0xE1 EXIF/XMP), APP13 (0xED IPTC/Photoshop), COM (0xFE)
//   - PNG:  drops eXIf, tEXt, zTXt, iTXt, tIME, and rejects animated PNG (APNG acTL/fcTL/fdAT)
//   - WebP: drops EXIF and XMP , rejects VP8X animation bit (0x02) or ANIM/ANMF chunks,
//     and clears VP8X EXIF/XMP bits (0x0C)
//
// SVG, GIF, APNG, animated WebP, oversized (> 3 MiB), or > 16384px images are rejected.
func SanitizeAndStripImageEXIF(raw []byte) ([]byte, string, error) {
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("%w：图片内容为空", ErrImageInvalid)
	}
	if len(raw) > MaxImageBytes {
		return nil, "", fmt.Errorf("%w：单张图片不能超过 3 MiB", ErrImageInvalid)
	}
	if looksLikeSVG(raw) {
		return nil, "", fmt.Errorf("%w：不支持 SVG 图片格式", ErrImageInvalid)
	}
	if bytes.HasPrefix(raw, gif87aMagic) || bytes.HasPrefix(raw, gif89aMagic) {
		return nil, "", fmt.Errorf("%w：不支持 GIF 图片格式", ErrImageInvalid)
	}

	switch {
	case bytes.HasPrefix(raw, pngSignature):
		out, err := stripPNGMetadata(raw)
		if err != nil {
			return nil, "", err
		}
		return out, "image/png", nil
	case len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF:
		out, err := stripJPEGMetadata(raw)
		if err != nil {
			return nil, "", err
		}
		return out, "image/jpeg", nil
	case len(raw) >= 12 && string(raw[0:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		out, err := stripStaticWebPMetadata(raw)
		if err != nil {
			return nil, "", err
		}
		return out, "image/webp", nil
	default:
		return nil, "", fmt.Errorf("%w：仅支持 PNG、JPEG 或静态 WebP 图片", ErrImageInvalid)
	}
}

func looksLikeSVG(raw []byte) bool {
	head := raw
	if len(head) > 512 {
		head = head[:512]
	}
	head = bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
	trimmed := strings.ToLower(strings.TrimSpace(string(head)))
	return strings.HasPrefix(trimmed, "<svg") ||
		strings.HasPrefix(trimmed, "<?xml") ||
		strings.HasPrefix(trimmed, "<!doctype svg")
}

func validateImageDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("%w：图片尺寸无效", ErrImageInvalid)
	}
	if width > MaxImageDimension || height > MaxImageDimension {
		return fmt.Errorf("%w：图片宽高超出上限 %dpx（实际 %dx%d）", ErrImageInvalid, MaxImageDimension, width, height)
	}
	return nil
}

func stripPNGMetadata(raw []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "png" {
		return nil, fmt.Errorf("%w：PNG 文件头解析失败", ErrImageInvalid)
	}
	if err := validateImageDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}

	out := bytes.NewBuffer(make([]byte, 0, len(raw)))
	out.Write(pngSignature)

	pos := len(pngSignature)
	chunkIndex := 0
	seenIHDR := false
	seenIDAT := false
	seenIEND := false

	for pos < len(raw) {
		if pos+12 > len(raw) {
			return nil, fmt.Errorf("%w：PNG 数据块不完整", ErrImageInvalid)
		}
		chunkLen := binary.BigEndian.Uint32(raw[pos : pos+4])
		if chunkLen > 0x7FFFFFFF {
			return nil, fmt.Errorf("%w：PNG 数据块长度非法", ErrImageInvalid)
		}
		totalLen := int64(12) + int64(chunkLen)
		if int64(pos)+totalLen > int64(len(raw)) {
			return nil, fmt.Errorf("%w：PNG 数据块截断", ErrImageInvalid)
		}

		chunkTypeBytes := raw[pos+4 : pos+8]
		for _, b := range chunkTypeBytes {
			if !((b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')) {
				return nil, fmt.Errorf("%w：PNG 数据块类型非法", ErrImageInvalid)
			}
		}
		chunkType := string(chunkTypeBytes)

		dataEnd := pos + 8 + int(chunkLen)
		storedCRC := binary.BigEndian.Uint32(raw[dataEnd : dataEnd+4])
		calcCRC := crc32.ChecksumIEEE(raw[pos+4 : dataEnd])
		if storedCRC != calcCRC {
			return nil, fmt.Errorf("%w：PNG 数据块 CRC 校验失败", ErrImageInvalid)
		}

		if chunkIndex == 0 {
			if chunkType != "IHDR" {
				return nil, fmt.Errorf("%w：PNG 缺少首块 IHDR", ErrImageInvalid)
			}
			seenIHDR = true
		}
		if chunkType == "acTL" || chunkType == "fcTL" || chunkType == "fdAT" {
			return nil, fmt.Errorf("%w：不支持动态 PNG（APNG）图片", ErrImageInvalid)
		}
		if chunkType == "IDAT" {
			seenIDAT = true
		}

		drop := false
		switch chunkType {
		case "eXIf", "tEXt", "zTXt", "iTXt", "tIME":
			drop = true
		}
		if !drop {
			out.Write(raw[pos : dataEnd+4])
		}

		pos = dataEnd + 4
		chunkIndex++

		if chunkType == "IEND" {
			if chunkLen != 0 {
				return nil, fmt.Errorf("%w：PNG IEND 块长度异常", ErrImageInvalid)
			}
			seenIEND = true
			break
		}
	}

	if !seenIHDR || !seenIDAT || !seenIEND {
		return nil, fmt.Errorf("%w：PNG 结构不完整", ErrImageInvalid)
	}
	res := out.Bytes()
	if len(res) > MaxImageBytes {
		return nil, fmt.Errorf("%w：单张图片不能超过 3 MiB", ErrImageInvalid)
	}
	return res, nil
}

func stripJPEGMetadata(raw []byte) ([]byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "jpeg" {
		return nil, fmt.Errorf("%w：JPEG 文件头解析失败", ErrImageInvalid)
	}
	if err := validateImageDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}

	out := bytes.NewBuffer(make([]byte, 0, len(raw)))
	out.Write([]byte{0xFF, 0xD8})

	pos := 2
	seenSOS := false
	seenEOI := false

	for pos < len(raw) {
		if raw[pos] != 0xFF {
			return nil, fmt.Errorf("%w：JPEG 标记段格式异常", ErrImageInvalid)
		}
		for pos < len(raw) && raw[pos] == 0xFF {
			pos++
		}
		if pos >= len(raw) {
			return nil, fmt.Errorf("%w：JPEG 标记段截断", ErrImageInvalid)
		}
		marker := raw[pos]
		pos++

		if marker == 0x00 || marker == 0xD8 {
			return nil, fmt.Errorf("%w：JPEG 包含非法标记 0x%02X", ErrImageInvalid, marker)
		}
		if marker == 0xD9 {
			out.Write([]byte{0xFF, 0xD9})
			seenEOI = true
			break
		}
		// Standalone markers without payload length.
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			out.Write([]byte{0xFF, marker})
			continue
		}

		if pos+2 > len(raw) {
			return nil, fmt.Errorf("%w：JPEG 段长度截断", ErrImageInvalid)
		}
		segLen := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(raw) {
			return nil, fmt.Errorf("%w：JPEG 段长度越界", ErrImageInvalid)
		}

		if marker == 0xDA { // SOS (Start of Scan)
			seenSOS = true
			out.Write([]byte{0xFF, 0xDA})
			out.Write(raw[pos : pos+segLen])
			pos += segLen

			entropyStart := pos
			foundNextMarker := false
			for pos < len(raw) {
				if raw[pos] != 0xFF {
					pos++
					continue
				}
				markerStart := pos
				for pos < len(raw) && raw[pos] == 0xFF {
					pos++
				}
				if pos >= len(raw) {
					return nil, fmt.Errorf("%w：JPEG 扫描数据未正常结束", ErrImageInvalid)
				}
				next := raw[pos]
				if next == 0x00 || (next >= 0xD0 && next <= 0xD7) {
					pos++
					continue
				}
				out.Write(raw[entropyStart:markerStart])
				pos = markerStart
				foundNextMarker = true
				break
			}
			if !foundNextMarker {
				return nil, fmt.Errorf("%w：JPEG 缺少结束标记 EOI", ErrImageInvalid)
			}
			continue
		}

		// Drop APP1 (0xE1 EXIF/XMP), APP13 (0xED IPTC/Photoshop), and COM (0xFE comment).
		switch marker {
		case 0xE1, 0xED, 0xFE:
			// Strip segment.
		default:
			out.Write([]byte{0xFF, marker})
			out.Write(raw[pos : pos+segLen])
		}
		pos += segLen
	}

	if !seenSOS || !seenEOI {
		return nil, fmt.Errorf("%w：JPEG 结构不完整", ErrImageInvalid)
	}
	res := out.Bytes()
	if len(res) > MaxImageBytes {
		return nil, fmt.Errorf("%w：单张图片不能超过 3 MiB", ErrImageInvalid)
	}
	return res, nil
}

func stripStaticWebPMetadata(raw []byte) ([]byte, error) {
	if len(raw) < 20 {
		return nil, fmt.Errorf("%w：WebP 文件过短", ErrImageInvalid)
	}
	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if riffSize < 12 || int64(8)+int64(riffSize) > int64(len(raw)) {
		return nil, fmt.Errorf("%w：WebP RIFF 长度非法", ErrImageInvalid)
	}
	riffEnd := 8 + int(riffSize)

	out := bytes.NewBuffer(make([]byte, 0, len(raw)))
	out.WriteString("RIFF")
	out.Write([]byte{0, 0, 0, 0}) // placeholder for updated RIFF size
	out.WriteString("WEBP")

	pos := 12
	chunkIndex := 0
	var width, height int
	hasImage := false

	writeChunk := func(fourCC string, payload []byte) {
		out.WriteString(fourCC)
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(payload)))
		out.Write(sz[:])
		out.Write(payload)
		if len(payload)%2 == 1 {
			out.WriteByte(0)
		}
	}

	for pos < riffEnd {
		if pos+8 > riffEnd {
			return nil, fmt.Errorf("%w：WebP 块头截断", ErrImageInvalid)
		}
		fourCC := string(raw[pos : pos+4])
		chunkSize := binary.LittleEndian.Uint32(raw[pos+4 : pos+8])
		dataStart := pos + 8
		dataEnd64 := int64(dataStart) + int64(chunkSize)
		if dataEnd64 > int64(riffEnd) {
			return nil, fmt.Errorf("%w：WebP 块数据越界", ErrImageInvalid)
		}
		dataEnd := int(dataEnd64)
		payload := raw[dataStart:dataEnd]

		nextPos := dataEnd
		if chunkSize%2 == 1 {
			if nextPos < riffEnd {
				nextPos++
			}
		}

		if chunkIndex == 0 {
			switch fourCC {
			case "VP8 ":
				w, h, err := parseWebPVP8Dimensions(payload)
				if err != nil {
					return nil, err
				}
				width, height = w, h
				hasImage = true
				writeChunk(fourCC, payload)
			case "VP8L":
				w, h, err := parseWebPVP8LDimensions(payload)
				if err != nil {
					return nil, err
				}
				width, height = w, h
				hasImage = true
				writeChunk(fourCC, payload)
			case "VP8X":
				if chunkSize != 10 {
					return nil, fmt.Errorf("%w：WebP VP8X 块长度异常", ErrImageInvalid)
				}
				flags := payload[0]
				if flags&0x02 != 0 {
					return nil, fmt.Errorf("%w：不支持动态 WebP 图片", ErrImageInvalid)
				}
				w := int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
				h := int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
				if err := validateImageDimensions(w, h); err != nil {
					return nil, err
				}
				width, height = w, h
				var vp8x [10]byte
				copy(vp8x[:], payload)
				// Clear EXIF (0x08) and XMP (0x04) bits.
				vp8x[0] &^= 0x0C
				writeChunk(fourCC, vp8x[:])
			default:
				return nil, fmt.Errorf("%w：WebP 首块类型不受支持（%s）", ErrImageInvalid, fourCC)
			}
		} else {
			switch fourCC {
			case "VP8X":
				return nil, fmt.Errorf("%w：WebP 包含重复 VP8X 块", ErrImageInvalid)
			case "ANIM", "ANMF":
				return nil, fmt.Errorf("%w：不支持动态 WebP 图片", ErrImageInvalid)
			case "EXIF", "XMP ":
				// Strip privacy metadata chunks.
			case "VP8 ":
				if _, _, err := parseWebPVP8Dimensions(payload); err != nil {
					return nil, err
				}
				hasImage = true
				writeChunk(fourCC, payload)
			case "VP8L":
				if _, _, err := parseWebPVP8LDimensions(payload); err != nil {
					return nil, err
				}
				hasImage = true
				writeChunk(fourCC, payload)
			default:
				writeChunk(fourCC, payload)
			}
		}

		pos = nextPos
		chunkIndex++
	}

	if !hasImage || width <= 0 || height <= 0 {
		return nil, fmt.Errorf("%w：WebP 缺少有效静态图像数据", ErrImageInvalid)
	}
	res := out.Bytes()
	if len(res) > MaxImageBytes {
		return nil, fmt.Errorf("%w：单张图片不能超过 3 MiB", ErrImageInvalid)
	}
	binary.LittleEndian.PutUint32(res[4:8], uint32(len(res)-8))
	return res, nil
}

func parseWebPVP8Dimensions(payload []byte) (int, int, error) {
	if len(payload) < 10 {
		return 0, 0, fmt.Errorf("%w：WebP VP8 帧头不完整", ErrImageInvalid)
	}
	// Bit 0 of frame tag is 0 for keyframes.
	if payload[0]&0x01 != 0 {
		return 0, 0, fmt.Errorf("%w：WebP VP8 非关键帧", ErrImageInvalid)
	}
	if payload[3] != 0x9D || payload[4] != 0x01 || payload[5] != 0x2A {
		return 0, 0, fmt.Errorf("%w：WebP VP8 起始码无效", ErrImageInvalid)
	}
	w := int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3FFF)
	h := int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3FFF)
	if err := validateImageDimensions(w, h); err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

func parseWebPVP8LDimensions(payload []byte) (int, int, error) {
	if len(payload) < 5 {
		return 0, 0, fmt.Errorf("%w：WebP VP8L 帧头不完整", ErrImageInvalid)
	}
	if payload[0] != 0x2F {
		return 0, 0, fmt.Errorf("%w：WebP VP8L 签名无效", ErrImageInvalid)
	}
	bits := binary.LittleEndian.Uint32(payload[1:5])
	if (bits>>29)&0x07 != 0 {
		return 0, 0, fmt.Errorf("%w：WebP VP8L 版本不受支持", ErrImageInvalid)
	}
	w := int(bits&0x3FFF) + 1
	h := int((bits>>14)&0x3FFF) + 1
	if err := validateImageDimensions(w, h); err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

func imageExtForMIME(mimeType string) string {
	switch mimeType {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".bin"
	}
}
