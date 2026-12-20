package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"
	"runtime"
	"strconv"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// maxResamplePixels caps decoded+resized pixels at 40M to guard against pixel-bomb OOMs,
// and low_bw=1 query separation isolates compressed vs original page caches. INVARIANT(§3.2, §5.2)
const (
	lowBandwidthWidth    = 1280
	maxResamplePixels    = 40_000_000
	lowBandwidthCacheAge = 5 * time.Minute
)

var (
	lowBandwidthWorkers = make(chan struct{}, max(2, min(4, runtime.NumCPU())))
	errJPEGTooLarge     = errors.New("resampled JPEG is not smaller")
)

func (s *Server) useLowBandwidth(r *http.Request) bool {
	switch r.URL.Query().Get("low_bw") {
	case "1":
		return true
	case "0":
		return false
	}
	principal, _ := s.currentPrincipal(r)
	mode, policy, err := s.store.UserLowBandwidth(r.Context(), principal.UserID)
	return err == nil && database.EffectiveLowBandwidth(policy, mode)
}

func (s *Server) lowBandwidthPage(r *http.Request, bookID string, pageNumber int, original []byte) []byte {
	ctx := r.Context()
	var key string
	if s.cache != nil {
		key = bookID + ":" + strconv.Itoa(pageNumber) + ":" + pageDigest(original) + ":lowbw:w1280q75c1"
		if data, hit, _ := s.cache.GetFresh(ctx, cache.TypePage, key, lowBandwidthCacheAge); hit {
			return data
		}
	}
	select {
	case lowBandwidthWorkers <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	defer func() { <-lowBandwidthWorkers }()
	if ctx.Err() != nil {
		return nil
	}
	if s.cache != nil {
		if data, hit, _ := s.cache.GetFresh(ctx, cache.TypePage, key, lowBandwidthCacheAge); hit {
			return data
		}
	}
	data := resamplePage(original)
	if data != nil && s.cache != nil && ctx.Err() == nil {
		maxBytes := s.store.Int64Setting(ctx, "page_cache_max_bytes", 1<<30)
		optCtx := database.WithOptionalCacheWrites(ctx, s.logger)
		putCtx, cancel := context.WithTimeout(optCtx, 250*time.Millisecond)
		defer cancel()
		if err := s.cache.Put(putCtx, cache.TypePage, key, data, maxBytes); err != nil {
			_ = database.OptionalCacheWriteError(optCtx, "upsert low_bandwidth page cache entry", err)
		}
	}
	return data
}

// resamplePage checks image.DecodeConfig pixel bounds (40M total, 16-bit PNG doubled,
// height <= 65535) under lowBandwidthWorkers before allocating full pixel buffers. INVARIANT(§5.2)
func resamplePage(original []byte) []byte {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(original))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxResamplePixels/cfg.Height {
		return nil
	}
	width, height := cfg.Width, cfg.Height
	decodedPixels := width * height
	if width > lowBandwidthWidth {
		width = lowBandwidthWidth
		height = max(1, int(int64(cfg.Height)*int64(width)/int64(cfg.Width)))
	}
	if height > 65535 {
		return nil // JPEG cannot represent a larger dimension.
	}
	resizedPixels := 0
	if width != cfg.Width {
		resizedPixels = width * height
	}
	switch format {
	case "gif":
		if !singleGIFFrame(original) {
			return nil
		}
	case "webp":
		if animatedWebP(original) {
			return nil
		}
	case "png":
		if len(original) > 24 && original[24] == 16 {
			decodedPixels *= 2 // The PNG decoder can use 8 bytes per pixel.
		}
	case "jpeg":
	default:
		return nil
	}
	if decodedPixels+resizedPixels > maxResamplePixels {
		return nil
	}

	img, _, err := image.Decode(bytes.NewReader(original))
	if err != nil || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil
	}
	if opaque, ok := img.(interface{ Opaque() bool }); ok && !opaque.Opaque() {
		return nil
	}
	if width != cfg.Width {
		scaled := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), img, img.Bounds(), draw.Src, nil)
		img = scaled
	}
	out := smallerJPEG{limit: len(original)}
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 75}); err != nil {
		return nil
	}
	return out.Bytes()
}

type smallerJPEG struct {
	bytes.Buffer
	limit int
}

func (w *smallerJPEG) Write(p []byte) (int, error) {
	if len(p) >= w.limit-w.Len() {
		return 0, errJPEGTooLarge
	}
	return w.Buffer.Write(p)
}

func animatedWebP(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	for data = data[12:]; len(data) >= 8; {
		size := uint64(binary.LittleEndian.Uint32(data[4:8]))
		chunk := string(data[:4])
		if chunk == "ANIM" || chunk == "ANMF" || chunk == "VP8X" && len(data) > 8 && data[8]&0x02 != 0 {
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

// singleGIFFrame walks GIF block metadata without decoding pixels or allocating frames.
func singleGIFFrame(data []byte) bool {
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

func pageDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func writePageImage(w http.ResponseWriter, data []byte, mimeType string, lowBandwidth bool) error {
	variant := ""
	if lowBandwidth {
		w.Header().Set("X-FK115-Low-Bandwidth", "1")
		variant = "-lowbw"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("ETag", `"`+pageDigest(data)+variant+`"`)
	_, err := w.Write(data)
	return err
}
