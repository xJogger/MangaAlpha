package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/einkimg"
)

const (
	settingEinkServerOffloadEnabled = "eink_server_offload_enabled"

	einkOffloadMinEdge          = 64
	einkOffloadMaxEdge          = 3200
	einkOffloadMaxScaledPixels  = 24_000_000
	einkOffloadDefaultQuality   = 85
	einkOffloadFastQuality      = 82
	einkOffloadDefaultUSMRadius = 1.0
	einkOffloadDefaultUSMThresh = 4
	einkOffloadMaxGamma         = 4.0
)

var einkOffloadQueueTimeout = 3 * time.Second

type einkOffloadV1Capabilities struct {
	Enabled          bool     `json:"enabled"`
	Version          int      `json:"version"`
	Endpoints        []string `json:"endpoints"`
	Presets          []string `json:"presets"`
	Ops              []string `json:"ops"`
	AppliedOpsTokens []string `json:"applied_ops_tokens"`
	Resamplers       []string `json:"resamplers"`
	Dithers          []string `json:"dithers"`
	Formats          []string `json:"formats"`
	MaxEdge          int      `json:"max_edge"`
	MaxPixels        int      `json:"max_pixels"`
}

type authStatusCapabilities struct {
	KOReaderSettings bool                      `json:"koreader_settings"`
	EinkOffloadV1    einkOffloadV1Capabilities `json:"eink_offload_v1"`
}

func (s *Server) einkServerOffloadEnabled(ctx context.Context) bool {
	if s == nil || s.store == nil {
		return true
	}
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return true
	}
	raw, ok := settings[settingEinkServerOffloadEnabled]
	if !ok {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(raw), "false")
}

func (s *Server) buildAuthStatusCapabilities(ctx context.Context) authStatusCapabilities {
	return authStatusCapabilities{
		KOReaderSettings: true,
		EinkOffloadV1: einkOffloadV1Capabilities{
			Enabled: s.einkServerOffloadEnabled(ctx),
			Version: 1,
			Endpoints: []string{
				"/api/v1/books/{bookId}/pages/{pageNumber}",
				"/opds/v1.2/books/{bookId}/pages/{pageNumber}",
			},
			Presets: []string{
				einkimg.PresetBalanced,
				einkimg.PresetCrispBW,
				einkimg.PresetFast,
				einkimg.PresetCustom,
			},
			Ops: []string{
				"crop",
				"part",
				"subrect",
				"rotate",
				"descreen",
				"resample",
				"usm",
				"levels",
				"gamma",
				"invert",
				"grayscale",
				"anti_rainbow",
				"dither",
			},
			AppliedOpsTokens: []string{
				"cropped",
				"rotated",
				"filtered",
				"fitted",
				"dithered",
			},
			Resamplers: []string{
				einkimg.KernelCatmullRom,
				einkimg.KernelMitchell,
				einkimg.KernelLanczos3,
				einkimg.KernelArea,
			},
			Dithers: []string{
				einkimg.DitherNone,
				einkimg.DitherFloyd16,
				einkimg.DitherBayer16,
			},
			Formats: []string{
				einkimg.FormatAuto,
				einkimg.FormatPNG,
				einkimg.FormatJPEG,
			},
			MaxEdge:   einkOffloadMaxEdge,
			MaxPixels: einkimg.MaxSourcePixels,
		},
	}
}

func isEinkOffloadRequest(r *http.Request) bool {
	return r != nil && strings.TrimSpace(r.URL.Query().Get("eink")) == "1"
}

type einkNormSubrect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type einkOffloadSpec struct {
	params  einkimg.Params
	subrect *einkNormSubrect
}

// expandEinkOffloadPreset expands an eink_preset name according to the frozen
// eink_offload_v1 contract table (§3.3). Unrecognized or empty names default to balanced.
func expandEinkOffloadPreset(raw string) einkimg.Params {
	p := einkimg.Params{
		Preset:       einkimg.PresetBalanced,
		Fit:          einkimg.FitContain,
		Part:         einkimg.PartFull,
		Kernel:       einkimg.KernelCatmullRom,
		Gray:         true,
		Levels:       einkimg.Levels{Black: 0, White: 100, Center: 50},
		Gamma:        1.0,
		USMRadius:    einkOffloadDefaultUSMRadius,
		USMThreshold: einkOffloadDefaultUSMThresh,
		Dither:       einkimg.DitherNone,
		Format:       einkimg.FormatAuto,
		Quality:      einkOffloadDefaultQuality,
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case einkimg.PresetCrispBW:
		p.Preset = einkimg.PresetCrispBW
		p.Crop = true
		p.Descreen = 40
		p.Kernel = einkimg.KernelLanczos3
		p.USMAmount = 35
		p.AutoLevels = true
		p.Dither = einkimg.DitherFloyd16
		p.Quality = einkOffloadDefaultQuality
	case einkimg.PresetFast:
		p.Preset = einkimg.PresetFast
		p.Crop = true
		p.Descreen = 0
		p.Kernel = einkimg.KernelCatmullRom
		p.USMAmount = 0
		p.AutoLevels = true
		p.Dither = einkimg.DitherNone
		p.Quality = einkOffloadFastQuality
	case einkimg.PresetCustom:
		p.Preset = einkimg.PresetCustom
		p.Crop = false
		p.Descreen = 0
		p.Kernel = einkimg.KernelCatmullRom
		p.USMAmount = 0
		p.AutoLevels = false
		p.Dither = einkimg.DitherNone
		p.Quality = einkOffloadDefaultQuality
	default: // balanced
		p.Preset = einkimg.PresetBalanced
		p.Crop = true
		p.Descreen = 20
		p.Kernel = einkimg.KernelCatmullRom
		p.USMAmount = 25
		p.AutoLevels = true
		p.Dither = einkimg.DitherNone
		p.Quality = einkOffloadDefaultQuality
	}
	return p
}

func parseLooseBoolFlag(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func parseLooseFiniteFloat(raw string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampIntRange(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// parseEinkOffloadQuery parses eink_offload_v1 query parameters using loose clamping
// and whitelist normalization (§3.2). Only unrenderable subrect specifications return an
// error so callers gracefully fall back to the original image instead of returning 400/500.
func parseEinkOffloadQuery(q url.Values) (einkOffloadSpec, error) {
	presetRaw := q.Get("eink_preset")
	if strings.TrimSpace(presetRaw) == "" {
		presetRaw = q.Get("preset")
	}
	p := expandEinkOffloadPreset(presetRaw)

	if raw := strings.TrimSpace(q.Get("w")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			if v > 0 {
				p.Width = clampIntRange(v, einkOffloadMinEdge, einkOffloadMaxEdge)
			} else {
				p.Width = 0
			}
		}
	}
	if raw := strings.TrimSpace(q.Get("h")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			if v > 0 {
				p.Height = clampIntRange(v, einkOffloadMinEdge, einkOffloadMaxEdge)
			} else {
				p.Height = 0
			}
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(q.Get("fit"))); raw != "" {
		switch raw {
		case einkimg.FitContain, einkimg.FitWidth, einkimg.FitHeight, einkimg.FitOriginal:
			p.Fit = raw
		}
	}
	if raw := strings.TrimSpace(q.Get("crop")); raw != "" {
		if b, ok := parseLooseBoolFlag(raw); ok {
			p.Crop = b
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(q.Get("part"))); raw != "" {
		switch raw {
		case einkimg.PartFull, einkimg.PartLeft, einkimg.PartRight:
			p.Part = raw
		}
	}

	var subrect *einkNormSubrect
	if raw := strings.TrimSpace(q.Get("subrect")); raw != "" {
		parts := strings.Split(raw, ",")
		if len(parts) != 4 {
			return einkOffloadSpec{}, fmt.Errorf("%w: malformed subrect", einkimg.ErrInvalidParams)
		}
		var vals [4]float64
		for i, seg := range parts {
			v, ok := parseLooseFiniteFloat(seg)
			if !ok {
				return einkOffloadSpec{}, fmt.Errorf("%w: non-finite subrect", einkimg.ErrInvalidParams)
			}
			vals[i] = v
		}
		if vals[2] <= 0 || vals[3] <= 0 {
			return einkOffloadSpec{}, einkimg.ErrEmptySubrect
		}
		x0 := clampFloat(vals[0], 0, 1)
		y0 := clampFloat(vals[1], 0, 1)
		x1 := clampFloat(vals[0]+vals[2], 0, 1)
		y1 := clampFloat(vals[1]+vals[3], 0, 1)
		if x1 <= x0 || y1 <= y0 {
			return einkOffloadSpec{}, einkimg.ErrEmptySubrect
		}
		subrect = &einkNormSubrect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
		// subrect is mutually exclusive with part and takes precedence when both are supplied.
		p.Part = einkimg.PartFull
	}

	if raw := strings.TrimSpace(q.Get("rotate")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			switch v {
			case 0, 90, 180, 270:
				p.Rotate = v
			case -90:
				p.Rotate = 270
			}
		}
	}
	if raw := strings.TrimSpace(q.Get("descreen")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			p.Descreen = clampIntRange(v, 0, einkimg.MaxDescreen)
		}
	}
	resampleRaw := strings.ToLower(strings.TrimSpace(q.Get("resample")))
	if resampleRaw == "" {
		resampleRaw = strings.ToLower(strings.TrimSpace(q.Get("kernel")))
	}
	if resampleRaw != "" {
		switch resampleRaw {
		case einkimg.KernelCatmullRom, einkimg.KernelMitchell, einkimg.KernelLanczos3, einkimg.KernelArea:
			p.Kernel = resampleRaw
		}
	}
	if raw := strings.TrimSpace(q.Get("usm")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			p.USMAmount = clampIntRange(v, 0, einkimg.MaxUSMAmount)
		}
	}
	if raw := strings.TrimSpace(q.Get("usm_r")); raw != "" {
		if v, ok := parseLooseFiniteFloat(raw); ok {
			p.USMRadius = clampFloat(v, einkimg.MinUSMRadius, einkimg.MaxUSMRadius)
		}
	}
	if raw := strings.TrimSpace(q.Get("usm_t")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			p.USMThreshold = clampIntRange(v, 0, einkimg.MaxUSMThreshold)
		}
	}
	if raw := strings.TrimSpace(q.Get("gray")); raw != "" {
		if b, ok := parseLooseBoolFlag(raw); ok {
			p.Gray = b
		}
	}
	if raw := strings.TrimSpace(q.Get("auto_levels")); raw != "" {
		if b, ok := parseLooseBoolFlag(raw); ok {
			p.AutoLevels = b
		}
	}
	if raw := strings.TrimSpace(q.Get("levels")); raw != "" {
		parts := strings.Split(raw, ",")
		if len(parts) == 2 || len(parts) == 3 {
			b, okB := parseLooseFiniteFloat(parts[0])
			w, okW := parseLooseFiniteFloat(parts[1])
			c, okC := 50.0, true
			if len(parts) == 3 {
				c, okC = parseLooseFiniteFloat(parts[2])
			}
			if okB && okW && okC {
				b = clampFloat(b, 0, 100)
				w = clampFloat(w, 0, 100)
				c = clampFloat(c, 5, 95)
				if b < w {
					b = clampFloat(b, 0, 95)
					w = clampFloat(w, math.Max(5, b+5), 100)
					lvl := einkimg.Levels{Black: b, White: w, Center: c}
					if !lvl.IsIdentity() {
						p.Levels = lvl
						// Explicit non-default manual levels take precedence over auto_levels.
						p.AutoLevels = false
					}
				}
			}
		}
	}
	if raw := strings.TrimSpace(q.Get("gamma")); raw != "" {
		if v, ok := parseLooseFiniteFloat(raw); ok {
			v = clampFloat(v, 0.1, einkOffloadMaxGamma)
			if math.Abs(v-1.0) <= 1e-6 {
				v = 1.0
			}
			p.Gamma = v
		}
	}
	if raw := strings.TrimSpace(q.Get("invert")); raw != "" {
		if b, ok := parseLooseBoolFlag(raw); ok {
			p.Invert = b
		}
	}
	if raw := strings.TrimSpace(q.Get("anti_rainbow")); raw != "" {
		if b, ok := parseLooseBoolFlag(raw); ok {
			p.AntiRainbow = b
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(q.Get("dither"))); raw != "" {
		switch raw {
		case einkimg.DitherNone, einkimg.DitherFloyd16, einkimg.DitherBayer16:
			p.Dither = raw
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(q.Get("fmt"))); raw != "" {
		switch raw {
		case einkimg.FormatAuto, einkimg.FormatPNG, einkimg.FormatJPEG:
			p.Format = raw
		case "jpg":
			p.Format = einkimg.FormatJPEG
		}
	}
	if raw := strings.TrimSpace(q.Get("q")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			p.Quality = clampIntRange(v, einkimg.MinQuality, einkimg.MaxQuality)
		}
	}

	// Enforce grayscale / color mutual exclusions per §3.2 and §3.3.
	if !p.Gray {
		p.Dither = einkimg.DitherNone
	} else {
		p.AntiRainbow = false
	}

	norm, err := p.Normalize()
	if err != nil {
		return einkOffloadSpec{}, err
	}
	return einkOffloadSpec{params: norm, subrect: subrect}, nil
}

func (spec einkOffloadSpec) CanonicalHash() string {
	norm := spec.params
	effFormat := norm.EffectiveFormat()
	effDither := einkimg.DitherNone
	if norm.Gray {
		effDither = norm.Dither
	}
	effAntiRainbow := !norm.Gray && norm.AntiRainbow
	effQuality := 0
	if effFormat == einkimg.FormatJPEG {
		effQuality = norm.Quality
	}
	effUSMRadius := uint64(0)
	effUSMThreshold := 0
	if norm.USMAmount > 0 {
		effUSMRadius = math.Float64bits(norm.USMRadius)
		effUSMThreshold = norm.USMThreshold
	}
	effWidth, effHeight := norm.Width, norm.Height
	if norm.Fit == einkimg.FitOriginal {
		effWidth, effHeight = 0, 0
	}
	var srBits *[4]uint64
	if spec.subrect != nil {
		b := [4]uint64{
			math.Float64bits(spec.subrect.X),
			math.Float64bits(spec.subrect.Y),
			math.Float64bits(spec.subrect.W),
			math.Float64bits(spec.subrect.H),
		}
		srBits = &b
	}

	canonical := struct {
		V            string
		Preset       string
		W, H         int
		Fit          string
		Crop         bool
		Part         string
		Subrect      *[4]uint64
		Rotate       int
		Kernel       string
		Gray         bool
		AutoLevels   bool
		LvlB, LvlW   uint64
		LvlC         uint64
		Gamma        uint64
		Invert       bool
		Descreen     int
		USMAmount    int
		USMRadius    uint64
		USMThreshold int
		AntiRainbow  bool
		Dither       string
		Format       string
		Quality      int
	}{
		V:            "einkv1",
		Preset:       norm.Preset,
		W:            effWidth,
		H:            effHeight,
		Fit:          norm.Fit,
		Crop:         norm.Crop,
		Part:         norm.Part,
		Subrect:      srBits,
		Rotate:       norm.Rotate,
		Kernel:       norm.Kernel,
		Gray:         norm.Gray,
		AutoLevels:   norm.AutoLevels,
		LvlB:         math.Float64bits(norm.Levels.Black),
		LvlW:         math.Float64bits(norm.Levels.White),
		LvlC:         math.Float64bits(norm.Levels.Center),
		Gamma:        math.Float64bits(norm.Gamma),
		Invert:       norm.Invert,
		Descreen:     norm.Descreen,
		USMAmount:    norm.USMAmount,
		USMRadius:    effUSMRadius,
		USMThreshold: effUSMThreshold,
		AntiRainbow:  effAntiRainbow,
		Dither:       effDither,
		Format:       effFormat,
		Quality:      effQuality,
	}
	raw, _ := json.Marshal(canonical)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func einkOffloadCacheKey(bookID string, pageNumber int, origDigest, canonicalHash string) string {
	return bookID + ":" + strconv.Itoa(pageNumber) + ":" + origDigest + ":einkv1:" + canonicalHash
}

func einkOffloadETag(origDigest, canonicalHash string) string {
	hash8 := canonicalHash
	if len(hash8) > 8 {
		hash8 = hash8[:8]
	}
	return `"` + origDigest + "-eink-" + hash8 + `"`
}

func formatAppliedOps(ops einkimg.AppliedOps) string {
	var tokens []string
	if ops.Cropped {
		tokens = append(tokens, "cropped")
	}
	if ops.Rotated {
		tokens = append(tokens, "rotated")
	}
	if ops.Filtered {
		tokens = append(tokens, "filtered")
	}
	if ops.Fitted {
		tokens = append(tokens, "fitted")
	}
	if ops.Dithered {
		tokens = append(tokens, "dithered")
	}
	if len(tokens) == 0 {
		return "none"
	}
	return strings.Join(tokens, ",")
}

func applyEinkOffloadHeaders(w http.ResponseWriter, meta einkimg.EnvelopeMeta) {
	w.Header().Set("X-MA-Applied-Ops", formatAppliedOps(meta.AppliedOps))
	w.Header().Set("X-MA-Orig-Size", fmt.Sprintf("%dx%d", meta.OrigSize.W, meta.OrigSize.H))
	w.Header().Set("X-MA-Crop-Rect", fmt.Sprintf("%d,%d,%d,%d", meta.CropRect.X, meta.CropRect.Y, meta.CropRect.W, meta.CropRect.H))
	w.Header().Set("X-MA-Out-Size", fmt.Sprintf("%dx%d", meta.OutSize.W, meta.OutSize.H))
	w.Header().Set("X-MA-Offload-Preset", meta.Preset)
	w.Header().Del("X-MA-Offload-Fallback")
}

func (s *Server) lookupCachedEinkEnvelope(ctx context.Context, key string) (einkimg.EnvelopeMeta, []byte, bool) {
	if s == nil || s.cache == nil || key == "" {
		return einkimg.EnvelopeMeta{}, nil, false
	}
	optCtx := database.WithOptionalCacheWrites(ctx, s.logger)
	envRaw, hit, err := s.cache.Get(optCtx, cache.TypePage, key)
	if err != nil || !hit || len(envRaw) == 0 {
		return einkimg.EnvelopeMeta{}, nil, false
	}
	meta, imgBytes, err := einkimg.DecodeEnvelope(envRaw)
	if err != nil || len(imgBytes) == 0 || meta.MimeType == "" {
		return einkimg.EnvelopeMeta{}, nil, false
	}
	return meta, imgBytes, true
}

func (s *Server) storeCachedEinkEnvelope(ctx context.Context, key string, meta einkimg.EnvelopeMeta, imgBytes []byte) {
	if s == nil || s.cache == nil || key == "" || len(imgBytes) == 0 || ctx.Err() != nil {
		return
	}
	envRaw, err := einkimg.EncodeEnvelope(meta, imgBytes)
	if err != nil || len(envRaw) == 0 {
		return
	}
	maxBytes := int64(1 << 30)
	if s.store != nil {
		maxBytes = s.store.Int64Setting(ctx, "page_cache_max_bytes", 1<<30)
	}
	optCtx := database.WithOptionalCacheWrites(ctx, s.logger)
	putCtx, cancel := context.WithTimeout(optCtx, 250*time.Millisecond)
	defer cancel()
	if err := s.cache.Put(putCtx, cache.TypePage, key, envRaw, maxBytes); err != nil {
		_ = database.OptionalCacheWriteError(optCtx, "upsert eink offload page cache entry", err)
	}
}

func resolveNormSubrect(sr *einkNormSubrect, origW, origH int) (*einkimg.Rect, error) {
	if sr == nil {
		return nil, nil
	}
	if origW <= 0 || origH <= 0 {
		return nil, einkimg.ErrEmptySubrect
	}
	x0 := int(math.Round(sr.X * float64(origW)))
	y0 := int(math.Round(sr.Y * float64(origH)))
	x1 := int(math.Round((sr.X + sr.W) * float64(origW)))
	y1 := int(math.Round((sr.Y + sr.H) * float64(origH)))
	x0 = max(0, min(origW-1, x0))
	y0 = max(0, min(origH-1, y0))
	x1 = max(x0+1, min(origW, x1))
	y1 = max(y0+1, min(origH, y1))
	if x1 <= x0 || y1 <= y0 {
		return nil, einkimg.ErrEmptySubrect
	}
	return &einkimg.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}, nil
}

func processEinkOffload(ctx context.Context, original []byte, spec einkOffloadSpec) (einkimg.EnvelopeMeta, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}
	src, _, err := einkimg.DecodeSafe(original)
	if err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}
	orig := src.Bounds()
	origW, origH := orig.Dx(), orig.Dy()
	if origW <= 0 || origH <= 0 {
		return einkimg.EnvelopeMeta{}, nil, einkimg.ErrInvalidParams
	}

	runParams := spec.params
	if spec.subrect != nil {
		pxRect, err := resolveNormSubrect(spec.subrect, origW, origH)
		if err != nil {
			return einkimg.EnvelopeMeta{}, nil, err
		}
		runParams.Subrect = pxRect
		runParams.Part = einkimg.PartFull
	}

	region, err := einkimg.ResolveRegion(ctx, src, runParams)
	if err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}

	rotW, rotH := region.Dx(), region.Dy()
	if runParams.Rotate == 90 || runParams.Rotate == 270 {
		rotW, rotH = region.Dy(), region.Dx()
	}
	dstW, dstH, err := einkimg.ComputeTargetSize(rotW, rotH, runParams)
	if err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}
	if (runParams.Width > 0 || runParams.Height > 0) && runParams.Fit != einkimg.FitOriginal {
		scaleCap := 1.0
		if maxE := max(dstW, dstH); maxE > einkOffloadMaxEdge {
			scaleCap = min(scaleCap, float64(einkOffloadMaxEdge)/float64(maxE))
		}
		if pixels := int64(dstW) * int64(dstH); pixels > einkOffloadMaxScaledPixels {
			scaleCap = min(scaleCap, math.Sqrt(float64(einkOffloadMaxScaledPixels)/float64(pixels)))
		}
		if scaleCap < 1.0 {
			dstW = max(1, int(math.Floor(float64(dstW)*scaleCap)))
			dstH = max(1, int(math.Floor(float64(dstH)*scaleCap)))
		}
	}

	rendered, err := einkimg.RenderRegion(ctx, src, region, dstW, dstH, runParams)
	if err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}
	encoded, outMime, err := einkimg.EncodeImage(rendered, runParams)
	if err != nil {
		return einkimg.EnvelopeMeta{}, nil, err
	}

	meta := einkimg.EnvelopeMeta{
		AppliedOps: runParams.AppliedOps(),
		OrigSize:   einkimg.Size{W: origW, H: origH},
		CropRect: einkimg.Rect{
			X: region.Min.X - orig.Min.X,
			Y: region.Min.Y - orig.Min.Y,
			W: region.Dx(),
			H: region.Dy(),
		},
		OutSize:  einkimg.Size{W: rendered.Bounds().Dx(), H: rendered.Bounds().Dy()},
		Preset:   runParams.Preset,
		MimeType: outMime,
	}
	return meta, encoded, nil
}

type einkOffloadOutcome struct {
	meta          einkimg.EnvelopeMeta
	data          []byte
	origSha       string
	canonicalHash string
	fallback      bool
	canceled      bool
	cacheHit      bool
}

func (s *Server) einkOffloadPage(r *http.Request, bookID string, pageNumber int, original []byte) einkOffloadOutcome {
	ctx := r.Context()
	if ctx.Err() != nil {
		return einkOffloadOutcome{canceled: true}
	}
	// Master switch takes precedence even when MAEINK01 envelopes already exist in cache.
	if !s.einkServerOffloadEnabled(ctx) {
		return einkOffloadOutcome{fallback: true}
	}
	spec, err := parseEinkOffloadQuery(r.URL.Query())
	if err != nil {
		return einkOffloadOutcome{fallback: true}
	}

	origSha := pageDigest(original)
	canonHash := spec.CanonicalHash()
	cacheKey := einkOffloadCacheKey(bookID, pageNumber, origSha, canonHash)

	if meta, imgBytes, hit := s.lookupCachedEinkEnvelope(ctx, cacheKey); hit {
		return einkOffloadOutcome{
			meta:          meta,
			data:          imgBytes,
			origSha:       origSha,
			canonicalHash: canonHash,
			cacheHit:      true,
		}
	}

	// Fast header-only safety check before acquiring a global transcode slot.
	if _, _, err := einkimg.CheckImageSafe(original); err != nil {
		return einkOffloadOutcome{fallback: true}
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, einkOffloadQueueTimeout)
	release, acquired := acquirePageTranscodeSlot(waitCtx)
	cancelWait()
	if !acquired {
		if ctx.Err() != nil {
			return einkOffloadOutcome{canceled: true}
		}
		return einkOffloadOutcome{fallback: true}
	}
	defer release()

	if ctx.Err() != nil {
		return einkOffloadOutcome{canceled: true}
	}
	if meta, imgBytes, hit := s.lookupCachedEinkEnvelope(ctx, cacheKey); hit {
		return einkOffloadOutcome{
			meta:          meta,
			data:          imgBytes,
			origSha:       origSha,
			canonicalHash: canonHash,
			cacheHit:      true,
		}
	}

	meta, encoded, err := processEinkOffload(ctx, original, spec)
	if err != nil {
		if ctx.Err() != nil {
			return einkOffloadOutcome{canceled: true}
		}
		return einkOffloadOutcome{fallback: true}
	}
	if ctx.Err() != nil {
		return einkOffloadOutcome{canceled: true}
	}

	s.storeCachedEinkEnvelope(ctx, cacheKey, meta, encoded)
	return einkOffloadOutcome{
		meta:          meta,
		data:          encoded,
		origSha:       origSha,
		canonicalHash: canonHash,
	}
}

func (s *Server) writeEinkOffloadPageResponse(w http.ResponseWriter, r *http.Request, original []byte, origMime string, outcome einkOffloadOutcome) error {
	if outcome.fallback {
		if origMime == "" {
			origMime = http.DetectContentType(original)
		}
		// Never emit -eink- ETag or allow HTTP caching of degraded fallback responses.
		w.Header().Del("ETag")
		w.Header().Set("X-MA-Applied-Ops", "none")
		w.Header().Set("X-MA-Offload-Fallback", "1")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", origMime)
		w.Header().Set("Content-Length", strconv.Itoa(len(original)))
		_, err := w.Write(original)
		return err
	}

	principal, _ := s.currentPrincipal(r)
	uid := r.URL.Query().Get("u")
	etag := einkOffloadETag(outcome.origSha, outcome.canonicalHash)
	applyEinkOffloadHeaders(w, outcome.meta)
	writePrivateAuthVary(w, r, principal)
	w.Header().Set("ETag", etag)
	if uid != "" && uid == principal.UserID && len(w.Header().Values("Set-Cookie")) == 0 {
		w.Header().Set("Cache-Control", "private, max-age=3600")
	} else {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	if matchesETag(r, etag, false) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	w.Header().Set("Content-Type", outcome.meta.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(outcome.data)))
	_, err := w.Write(outcome.data)
	return err
}

// serveKomgaEinkPageHead handles HEAD /api/v1/books/{bookID}/pages/{pageNumber}?eink=1
// strictly from existing page and MAEINK01 envelope caches without opening archives.
func (s *Server) serveKomgaEinkPageHead(w http.ResponseWriter, r *http.Request, book database.Book, pageNumber int) {
	ctx := r.Context()
	if !s.einkServerOffloadEnabled(ctx) {
		w.Header().Del("ETag")
		w.Header().Set("X-MA-Applied-Ops", "none")
		w.Header().Set("X-MA-Offload-Fallback", "1")
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	spec, err := parseEinkOffloadQuery(r.URL.Query())
	if err != nil {
		w.Header().Del("ETag")
		w.Header().Set("X-MA-Applied-Ops", "none")
		w.Header().Set("X-MA-Offload-Fallback", "1")
		w.Header().Set("Cache-Control", "private, no-store")
		w.WriteHeader(http.StatusOK)
		return
	}

	if origBytes, hit := s.lookupCachedBookPage(ctx, book, pageNumber); hit && len(origBytes) > 0 {
		origSha := pageDigest(origBytes)
		canonHash := spec.CanonicalHash()
		envKey := einkOffloadCacheKey(book.ID, pageNumber, origSha, canonHash)
		if meta, imgBytes, envHit := s.lookupCachedEinkEnvelope(ctx, envKey); envHit {
			principal, _ := s.currentPrincipal(r)
			uid := r.URL.Query().Get("u")
			etag := einkOffloadETag(origSha, canonHash)
			applyEinkOffloadHeaders(w, meta)
			writePrivateAuthVary(w, r, principal)
			w.Header().Set("ETag", etag)
			if uid != "" && uid == principal.UserID && len(w.Header().Values("Set-Cookie")) == 0 {
				w.Header().Set("Cache-Control", "private, max-age=3600")
			} else {
				w.Header().Set("Cache-Control", "private, no-store")
			}
			if matchesETag(r, etag, false) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", meta.MimeType)
			w.Header().Set("Content-Length", strconv.Itoa(len(imgBytes)))
			w.WriteHeader(http.StatusOK)
			return
		}
	}

	// Cache miss: never unpack archive and never forge unoffloaded ETag or Content-Length.
	w.Header().Del("ETag")
	w.Header().Set("Cache-Control", "private, no-store")
	if spec.params.EffectiveFormat() == einkimg.FormatPNG {
		w.Header().Set("Content-Type", "image/png")
	} else {
		w.Header().Set("Content-Type", "image/jpeg")
	}
	w.WriteHeader(http.StatusOK)
}
