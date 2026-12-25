package einkimg

// INVARIANT(§5.4)

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

const (
	PresetBalanced = "balanced"
	PresetCrispBW  = "crisp_bw"
	PresetFast     = "fast"
	PresetCustom   = "custom"

	FitContain  = "contain"
	FitWidth    = "width"
	FitHeight   = "height"
	FitCover    = "cover"
	FitOriginal = "original"

	PartFull  = "full"
	PartLeft  = "left"
	PartRight = "right"

	KernelCatmullRom = "catmullrom"
	KernelMitchell   = "mitchell"
	KernelLanczos3   = "lanczos3"
	KernelSpline36   = "spline36"
	KernelBilinear   = "bilinear"
	KernelArea       = "area"

	DitherNone       = "none"
	DitherFloyd16    = "floyd16"
	DitherAtkinson16 = "atkinson16"
	DitherBayer16    = "bayer16"

	FormatAuto = "auto"
	FormatPNG  = "png"
	FormatJPEG = "jpeg"

	MaxSourcePixels = 40_000_000
	MaxSourceEdge   = 32768
	MaxOutputPixels = 40_000_000
	MaxOutputEdge   = 32768

	DefaultQuality      = 85
	MinQuality          = 50
	MaxQuality          = 95
	DefaultUSMRadius    = 1.0
	MinUSMRadius        = 0.3
	MaxUSMRadius        = 3.0
	DefaultUSMThreshold = 4
	MaxUSMThreshold     = 20
	MaxUSMAmount        = 200
	MaxDescreen         = 100
)

var (
	ErrInvalidParams     = errors.New("einkimg: invalid parameters")
	ErrImageTooLarge     = errors.New("einkimg: image exceeds pixel or edge limit")
	ErrAnimatedImage     = errors.New("einkimg: animated image is not supported")
	ErrUnsupportedFormat = errors.New("einkimg: unsupported image format")
	ErrEmptySubrect      = errors.New("einkimg: subrect does not intersect image bounds")
	ErrInvalidEnvelope   = errors.New("einkimg: invalid MAEINK01 envelope")
)

// Size represents pixel dimensions (width x height).
type Size struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Rect represents a 0-based pixel rectangle in pre-rotation original image coordinates.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// Levels represents manual NeeView-compatible tone levels (black 0..95%, white 5..100%, center 5..95%).
// Identity is {Black: 0, White: 100, Center: 50}. Zero value normalizes to identity.
type Levels struct {
	Black  float64 `json:"black"`
	White  float64 `json:"white"`
	Center float64 `json:"center"`
}

// IsIdentity reports whether l is either zero-value or exact identity (0, 100, 50).
func (l Levels) IsIdentity() bool {
	if l.Black == 0 && l.White == 0 && l.Center == 0 {
		return true
	}
	return math.Abs(l.Black) <= 1e-6 && math.Abs(l.White-100) <= 1e-6 && math.Abs(l.Center-50) <= 1e-6
}

// AppliedOps records the deterministic 5-tuple of logical operations enabled by Params.
type AppliedOps struct {
	Cropped  bool `json:"cropped"`
	Rotated  bool `json:"rotated"`
	Filtered bool `json:"filtered"`
	Fitted   bool `json:"fitted"`
	Dithered bool `json:"dithered"`
}

// EnvelopeMeta is the JSON metadata header stored in MAEINK01 binary envelopes.
type EnvelopeMeta struct {
	AppliedOps AppliedOps `json:"appliedOps"`
	OrigSize   Size       `json:"origSize"`
	CropRect   Rect       `json:"cropRect"`
	OutSize    Size       `json:"outSize"`
	Preset     string     `json:"preset"`
	MimeType   string     `json:"mimeType"`
}

// Result holds the encoded image bytes alongside its MAEINK01 metadata.
type Result struct {
	Meta       EnvelopeMeta
	ImageBytes []byte
}

// Params configures the pure-Go e-ink image processing pipeline.
type Params struct {
	Preset string

	Width   int
	Height  int
	Fit     string
	Crop    bool
	Part    string
	Subrect *Rect
	Rotate  int

	Kernel           string
	Gray             bool
	AutoLevels       bool
	Levels           Levels
	Gamma            float64
	Invert           bool
	Descreen         int
	DescreenAdaptive bool
	USMAmount        int
	USMRadius        float64
	USMThreshold     int
	AntiRainbow      bool
	Dither           string

	Format  string
	Quality int
}

// DefaultParams returns neutral normalized parameters ("custom" preset).
func DefaultParams() Params {
	return Params{
		Preset:       PresetCustom,
		Fit:          FitContain,
		Part:         PartFull,
		Kernel:       KernelCatmullRom,
		Levels:       Levels{Black: 0, White: 100, Center: 50},
		Gamma:        1.0,
		USMRadius:    DefaultUSMRadius,
		USMThreshold: DefaultUSMThreshold,
		Dither:       DitherNone,
		Format:       FormatAuto,
		Quality:      DefaultQuality,
	}
}

// ExpandPreset expands a named e-ink offload preset into concrete Params
// matching the frozen eink_offload_v1 pipeline_rev=2 contract table.
func ExpandPreset(name string) (Params, bool) {
	p := DefaultParams()
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", PresetCustom:
		p.Preset = PresetCustom
		p.Fit = FitContain
		p.Crop = false
		p.Descreen = 0
		p.DescreenAdaptive = false
		p.Kernel = KernelCatmullRom
		p.USMAmount = 0
		p.USMRadius = DefaultUSMRadius
		p.USMThreshold = DefaultUSMThreshold
		p.AutoLevels = false
		p.Gamma = 1.0
		p.Dither = DitherNone
		p.Format = FormatAuto
		p.Quality = DefaultQuality
		return p, true
	case PresetBalanced:
		p.Preset = PresetBalanced
		p.Fit = FitContain
		p.Crop = true
		p.Gray = true
		p.AutoLevels = true
		p.Gamma = 1.0
		p.Kernel = KernelMitchell
		p.Descreen = 20
		p.DescreenAdaptive = true
		p.USMAmount = 30
		p.USMRadius = 1.10
		p.USMThreshold = DefaultUSMThreshold
		p.Dither = DitherNone
		p.Format = FormatAuto
		p.Quality = DefaultQuality
		return p, true
	case PresetCrispBW:
		p.Preset = PresetCrispBW
		p.Fit = FitContain
		p.Crop = true
		p.Gray = true
		p.AutoLevels = true
		p.Gamma = 1.0
		p.Kernel = KernelMitchell
		p.Descreen = 25
		p.DescreenAdaptive = true
		p.USMAmount = 40
		p.USMRadius = 1.15
		p.USMThreshold = DefaultUSMThreshold
		p.Dither = DitherFloyd16
		p.Format = FormatAuto
		p.Quality = DefaultQuality
		return p, true
	case PresetFast:
		p.Preset = PresetFast
		p.Fit = FitContain
		p.Crop = true
		p.Gray = true
		p.AutoLevels = true
		p.Gamma = 1.0
		p.Kernel = KernelCatmullRom
		p.Descreen = 0
		p.DescreenAdaptive = false
		p.USMAmount = 0
		p.USMRadius = DefaultUSMRadius
		p.USMThreshold = DefaultUSMThreshold
		p.Dither = DitherNone
		p.Format = FormatAuto
		p.Quality = 82
		return p, true
	default:
		return Params{}, false
	}
}

func parseBoolFlag(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%w: invalid bool %q", ErrInvalidParams, raw)
	}
}

func parseFiniteFloat(raw string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%w: invalid float %q", ErrInvalidParams, raw)
	}
	return v, nil
}

// ParseQuery parses e-ink offload URL query parameters with preset expansion and explicit overrides.
func ParseQuery(q url.Values) (Params, error) {
	presetName := strings.TrimSpace(q.Get("preset"))
	p, ok := ExpandPreset(presetName)
	if !ok {
		return Params{}, fmt.Errorf("%w: unknown preset %q", ErrInvalidParams, presetName)
	}

	if raw := strings.TrimSpace(q.Get("w")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid w %q", ErrInvalidParams, raw)
		}
		p.Width = v
	}
	if raw := strings.TrimSpace(q.Get("h")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid h %q", ErrInvalidParams, raw)
		}
		p.Height = v
	}
	if raw := strings.TrimSpace(q.Get("fit")); raw != "" {
		p.Fit = raw
	}
	if raw := strings.TrimSpace(q.Get("crop")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.Crop = v
	}
	if raw := strings.TrimSpace(q.Get("part")); raw != "" {
		p.Part = raw
	}
	if raw := strings.TrimSpace(q.Get("subrect")); raw != "" {
		parts := strings.Split(raw, ",")
		if len(parts) != 4 {
			return Params{}, fmt.Errorf("%w: invalid subrect %q", ErrInvalidParams, raw)
		}
		vals := make([]int, 4)
		for i, s := range parts {
			v, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil {
				return Params{}, fmt.Errorf("%w: invalid subrect %q", ErrInvalidParams, raw)
			}
			vals[i] = v
		}
		p.Subrect = &Rect{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}
	}
	if raw := strings.TrimSpace(q.Get("rotate")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid rotate %q", ErrInvalidParams, raw)
		}
		p.Rotate = v
	}
	if raw := strings.TrimSpace(q.Get("kernel")); raw != "" {
		p.Kernel = raw
	}
	if raw := strings.TrimSpace(q.Get("gray")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.Gray = v
	}
	if raw := strings.TrimSpace(q.Get("auto_levels")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.AutoLevels = v
	}
	if raw := strings.TrimSpace(q.Get("levels")); raw != "" {
		parts := strings.Split(raw, ",")
		if len(parts) != 2 && len(parts) != 3 {
			return Params{}, fmt.Errorf("%w: invalid levels %q", ErrInvalidParams, raw)
		}
		black, err := parseFiniteFloat(parts[0])
		if err != nil {
			return Params{}, err
		}
		white, err := parseFiniteFloat(parts[1])
		if err != nil {
			return Params{}, err
		}
		center := 50.0
		if len(parts) == 3 {
			center, err = parseFiniteFloat(parts[2])
			if err != nil {
				return Params{}, err
			}
		}
		p.Levels = Levels{Black: black, White: white, Center: center}
	}
	if raw := strings.TrimSpace(q.Get("gamma")); raw != "" {
		v, err := parseFiniteFloat(raw)
		if err != nil {
			return Params{}, err
		}
		p.Gamma = v
	}
	if raw := strings.TrimSpace(q.Get("invert")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.Invert = v
	}
	explicitDescreen := false
	if raw := strings.TrimSpace(q.Get("descreen")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid descreen %q", ErrInvalidParams, raw)
		}
		p.Descreen = v
		explicitDescreen = true
	}
	explicitAdaptive := false
	if raw := strings.TrimSpace(q.Get("descreen_adaptive")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.DescreenAdaptive = v
		explicitAdaptive = true
	}
	if p.Preset != PresetCustom && explicitDescreen && !explicitAdaptive && p.Descreen > 0 {
		p.DescreenAdaptive = true
	}
	if raw := strings.TrimSpace(q.Get("usm")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid usm %q", ErrInvalidParams, raw)
		}
		p.USMAmount = v
	}
	if raw := strings.TrimSpace(q.Get("usm_r")); raw != "" {
		v, err := parseFiniteFloat(raw)
		if err != nil {
			return Params{}, err
		}
		p.USMRadius = v
	}
	if raw := strings.TrimSpace(q.Get("usm_t")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid usm_t %q", ErrInvalidParams, raw)
		}
		p.USMThreshold = v
	}
	if raw := strings.TrimSpace(q.Get("anti_rainbow")); raw != "" {
		v, err := parseBoolFlag(raw)
		if err != nil {
			return Params{}, err
		}
		p.AntiRainbow = v
	}
	explicitDither := false
	if raw := strings.TrimSpace(q.Get("dither")); raw != "" {
		p.Dither = raw
		explicitDither = true
	}
	if raw := strings.TrimSpace(q.Get("fmt")); raw != "" {
		p.Format = raw
	}
	if raw := strings.TrimSpace(q.Get("q")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return Params{}, fmt.Errorf("%w: invalid q %q", ErrInvalidParams, raw)
		}
		p.Quality = v
	}
	// Prevent lossy JPEG DCT artifacts from destroying implicit preset dithering
	// when the caller explicitly requests JPEG without explicitly specifying dither.
	if !explicitDither {
		if f := strings.ToLower(strings.TrimSpace(p.Format)); f == FormatJPEG || f == "jpg" {
			p.Dither = DitherNone
		}
	}

	return p.Normalize()
}

// Normalize validates and canonicalizes p into deterministic bounds and enums.
func (p Params) Normalize() (Params, error) {
	out := p
	if p.Subrect != nil {
		cp := *p.Subrect
		out.Subrect = &cp
	}

	switch strings.ToLower(strings.TrimSpace(out.Preset)) {
	case "", PresetCustom:
		out.Preset = PresetCustom
	case PresetBalanced:
		out.Preset = PresetBalanced
	case PresetCrispBW:
		out.Preset = PresetCrispBW
	case PresetFast:
		out.Preset = PresetFast
	default:
		return Params{}, fmt.Errorf("%w: unsupported preset %q", ErrInvalidParams, out.Preset)
	}

	if out.Width < 0 || out.Width > MaxOutputEdge || out.Height < 0 || out.Height > MaxOutputEdge {
		return Params{}, fmt.Errorf("%w: target dimensions %dx%d out of range", ErrInvalidParams, out.Width, out.Height)
	}

	switch strings.ToLower(strings.TrimSpace(out.Fit)) {
	case "", FitContain:
		out.Fit = FitContain
	case FitWidth:
		out.Fit = FitWidth
	case FitHeight:
		out.Fit = FitHeight
	case FitCover:
		out.Fit = FitCover
	case FitOriginal:
		out.Fit = FitOriginal
	default:
		return Params{}, fmt.Errorf("%w: unsupported fit %q", ErrInvalidParams, out.Fit)
	}

	switch strings.ToLower(strings.TrimSpace(out.Part)) {
	case "", PartFull:
		out.Part = PartFull
	case PartLeft:
		out.Part = PartLeft
	case PartRight:
		out.Part = PartRight
	default:
		return Params{}, fmt.Errorf("%w: unsupported part %q", ErrInvalidParams, out.Part)
	}

	if out.Subrect != nil {
		if out.Subrect.X < 0 || out.Subrect.Y < 0 || out.Subrect.W <= 0 || out.Subrect.H <= 0 ||
			out.Subrect.W > MaxSourceEdge || out.Subrect.H > MaxSourceEdge {
			return Params{}, fmt.Errorf("%w: invalid subrect %+v", ErrInvalidParams, *out.Subrect)
		}
	}

	switch out.Rotate {
	case 0, 90, 180, 270:
	case -90:
		out.Rotate = 270
	default:
		return Params{}, fmt.Errorf("%w: unsupported rotate %d", ErrInvalidParams, out.Rotate)
	}

	switch strings.ToLower(strings.TrimSpace(out.Kernel)) {
	case "", KernelCatmullRom, "bicubic":
		out.Kernel = KernelCatmullRom
	case KernelMitchell:
		out.Kernel = KernelMitchell
	case KernelLanczos3:
		out.Kernel = KernelLanczos3
	case KernelSpline36:
		out.Kernel = KernelSpline36
	case KernelBilinear:
		out.Kernel = KernelBilinear
	case KernelArea:
		out.Kernel = KernelArea
	default:
		return Params{}, fmt.Errorf("%w: unsupported kernel %q", ErrInvalidParams, out.Kernel)
	}

	if out.Levels.Black == 0 && out.Levels.White == 0 && out.Levels.Center == 0 {
		out.Levels = Levels{Black: 0, White: 100, Center: 50}
	} else {
		if math.IsNaN(out.Levels.Black) || math.IsInf(out.Levels.Black, 0) ||
			math.IsNaN(out.Levels.White) || math.IsInf(out.Levels.White, 0) ||
			math.IsNaN(out.Levels.Center) || math.IsInf(out.Levels.Center, 0) {
			return Params{}, fmt.Errorf("%w: non-finite levels", ErrInvalidParams)
		}
		if out.Levels.Black < 0 || out.Levels.Black > 95 ||
			out.Levels.White < 5 || out.Levels.White > 100 ||
			out.Levels.White < out.Levels.Black+5 ||
			out.Levels.Center < 5 || out.Levels.Center > 95 {
			return Params{}, fmt.Errorf("%w: levels out of range %+v", ErrInvalidParams, out.Levels)
		}
		if out.Levels.Black == 0 {
			out.Levels.Black = 0
		}
	}

	if out.Gamma == 0 {
		out.Gamma = 1.0
	}
	if math.IsNaN(out.Gamma) || math.IsInf(out.Gamma, 0) || out.Gamma < 0.1 || out.Gamma > 10.0 {
		return Params{}, fmt.Errorf("%w: gamma %v out of range [0.1, 10]", ErrInvalidParams, out.Gamma)
	}
	if math.Abs(out.Gamma-1.0) <= 1e-9 {
		out.Gamma = 1.0
	}

	if out.Descreen < 0 || out.Descreen > MaxDescreen {
		return Params{}, fmt.Errorf("%w: descreen %d out of range [0, 100]", ErrInvalidParams, out.Descreen)
	}
	if out.USMAmount < 0 || out.USMAmount > MaxUSMAmount {
		return Params{}, fmt.Errorf("%w: usm %d out of range [0, 200]", ErrInvalidParams, out.USMAmount)
	}
	if out.USMRadius == 0 {
		out.USMRadius = DefaultUSMRadius
	}
	if math.IsNaN(out.USMRadius) || math.IsInf(out.USMRadius, 0) || out.USMRadius < MinUSMRadius || out.USMRadius > MaxUSMRadius {
		return Params{}, fmt.Errorf("%w: usm_r %v out of range [0.3, 3.0]", ErrInvalidParams, out.USMRadius)
	}
	if out.USMThreshold < 0 || out.USMThreshold > MaxUSMThreshold {
		return Params{}, fmt.Errorf("%w: usm_t %d out of range [0, 20]", ErrInvalidParams, out.USMThreshold)
	}

	switch strings.ToLower(strings.TrimSpace(out.Dither)) {
	case "", DitherNone:
		out.Dither = DitherNone
	case DitherFloyd16:
		out.Dither = DitherFloyd16
	case DitherAtkinson16:
		out.Dither = DitherAtkinson16
	case DitherBayer16:
		out.Dither = DitherBayer16
	default:
		return Params{}, fmt.Errorf("%w: unsupported dither %q", ErrInvalidParams, out.Dither)
	}

	switch strings.ToLower(strings.TrimSpace(out.Format)) {
	case "", FormatAuto:
		out.Format = FormatAuto
	case FormatPNG:
		out.Format = FormatPNG
	case FormatJPEG, "jpg":
		out.Format = FormatJPEG
	default:
		return Params{}, fmt.Errorf("%w: unsupported format %q", ErrInvalidParams, out.Format)
	}

	if out.Quality == 0 {
		out.Quality = DefaultQuality
	}
	if out.Quality < MinQuality || out.Quality > MaxQuality {
		return Params{}, fmt.Errorf("%w: quality %d out of range [50, 95]", ErrInvalidParams, out.Quality)
	}

	return out, nil
}

// HasNonIdentityLevels reports whether manual levels deviate from identity (0, 100, 50).
func (p Params) HasNonIdentityLevels() bool {
	return !p.Levels.IsIdentity()
}

// AppliedOps returns the deterministic 5-tuple of logical operations enabled by p.
func (p Params) AppliedOps() AppliedOps {
	norm, err := p.Normalize()
	if err != nil {
		norm = p
		if norm.Gamma == 0 {
			norm.Gamma = 1.0
		}
	}
	return AppliedOps{
		Cropped:  norm.Crop || (norm.Part != "" && norm.Part != PartFull) || norm.Subrect != nil,
		Rotated:  norm.Rotate != 0,
		Fitted:   (norm.Width > 0 || norm.Height > 0) && norm.Fit != FitOriginal,
		Filtered: norm.Gray || norm.AutoLevels || norm.HasNonIdentityLevels() || math.Abs(norm.Gamma-1.0) > 1e-6 || norm.Invert || norm.Descreen > 0 || norm.USMAmount > 0 || norm.AntiRainbow,
		Dithered: norm.Gray && norm.Dither != "" && norm.Dither != DitherNone,
	}
}

// EffectiveFormat returns the concrete output format ("png" or "jpeg").
// When fmt=auto and gray=1 with dither!=none, 8-bit grayscale non-interlaced PNG is forced.
func (p Params) EffectiveFormat() string {
	norm, err := p.Normalize()
	if err == nil {
		p = norm
	}
	if p.Format == FormatPNG {
		return FormatPNG
	}
	if p.Format == FormatJPEG {
		return FormatJPEG
	}
	if p.Gray && p.Dither != "" && p.Dither != DitherNone {
		return FormatPNG
	}
	return FormatJPEG
}

// CanonicalHash returns a deterministic 64-char lowercase hex SHA-256 digest of
// all normalized effective parameters for cache key partitioning.
func (p Params) CanonicalHash() string {
	norm, err := p.Normalize()
	if err != nil {
		norm = p
	}
	effFormat := norm.EffectiveFormat()
	effDither := DitherNone
	if norm.Gray {
		effDither = norm.Dither
	}
	effAntiRainbow := !norm.Gray && norm.AntiRainbow
	effQuality := 0
	if effFormat == FormatJPEG {
		effQuality = norm.Quality
	}
	effUSMRadius := uint64(0)
	effUSMThreshold := 0
	if norm.USMAmount > 0 {
		effUSMRadius = math.Float64bits(norm.USMRadius)
		effUSMThreshold = norm.USMThreshold
	}
	effWidth, effHeight := norm.Width, norm.Height
	if norm.Fit == FitOriginal {
		effWidth, effHeight = 0, 0
	}

	canonical := struct {
		V                string
		Preset           string
		W, H             int
		Fit              string
		Crop             bool
		Part             string
		Subrect          *Rect
		Rotate           int
		Kernel           string
		Gray             bool
		AutoLevels       bool
		LvlB, LvlW       uint64
		LvlC             uint64
		Gamma            uint64
		Invert           bool
		Descreen         int
		DescreenAdaptive bool
		USMAmount        int
		USMRadius        uint64
		USMThreshold     int
		AntiRainbow      bool
		Dither           string
		Format           string
		Quality          int
	}{
		V:                "einkimg-v2",
		Preset:           norm.Preset,
		W:                effWidth,
		H:                effHeight,
		Fit:              norm.Fit,
		Crop:             norm.Crop,
		Part:             norm.Part,
		Subrect:          norm.Subrect,
		Rotate:           norm.Rotate,
		Kernel:           norm.Kernel,
		Gray:             norm.Gray,
		AutoLevels:       norm.AutoLevels,
		LvlB:             math.Float64bits(norm.Levels.Black),
		LvlW:             math.Float64bits(norm.Levels.White),
		LvlC:             math.Float64bits(norm.Levels.Center),
		Gamma:            math.Float64bits(norm.Gamma),
		Invert:           norm.Invert,
		Descreen:         norm.Descreen,
		DescreenAdaptive: norm.DescreenAdaptive,
		USMAmount:        norm.USMAmount,
		USMRadius:        effUSMRadius,
		USMThreshold:     effUSMThreshold,
		AntiRainbow:      effAntiRainbow,
		Dither:           effDither,
		Format:           effFormat,
		Quality:          effQuality,
	}
	raw, _ := json.Marshal(canonical)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
