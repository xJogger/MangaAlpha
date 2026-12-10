#pragma once

// Zero-STL NeeView-compatible color filter evaluator + 1D / 33^3 tetrahedral 3D LUT engine.
// Pixel format convention for applyColorLut: Android ARGB_8888 memory byte order
// (Premultiplied RGBA: [R_pm, G_pm, B_pm, A], 0 <= R_pm, G_pm, B_pm <= A).

#include "core_arena.h"

namespace manga_filter {

constexpr int32_t kColorLut3dSize = 33;
constexpr size_t kColorLut3dStrideB = 4u;
constexpr size_t kColorLut3dStrideG = static_cast<size_t>(kColorLut3dSize) * kColorLut3dStrideB;
constexpr size_t kColorLut3dStrideR = static_cast<size_t>(kColorLut3dSize) * kColorLut3dStrideG;
constexpr size_t kColorLut3dFloatCount =
    static_cast<size_t>(kColorLut3dSize) * static_cast<size_t>(kColorLut3dSize) *
    static_cast<size_t>(kColorLut3dSize) * 4u;

enum ColorLutMode : int32_t {
    MODE_IDENTITY = 0,
    MODE_1D_LUT = 1,
    MODE_3D_TETRA = 2,
};

// Full NeeView + basic color filter parameter set aligned 1:1 with
// `web/reader/host/ReaderFilterTypes.ts` and `tests/fixtures/manga-filter-golden.json`.
// Stage evaluation order (matching golden fixture `conventions.colorOrder`):
//   Level -> HSV -> ColorSelect -> Monochrome(BT.709) -> ColorTone -> Basic(brightness/contrast/saturation/hue/sepia/grayscale/invert)
struct ColorFilterParams {
    // 1. Level (NeeView LevelEffect.fx)
    bool levelEnabled = false;
    float levelBlack = 0.0f;     // 0..95 (%)
    float levelWhite = 100.0f;   // 5..100 (%), always >= levelBlack + 5
    float levelCenter = 50.0f;   // 5..95 (%)
    float levelMinimum = 0.0f;   // 0..95 (%)
    float levelMaximum = 100.0f; // 5..100 (%), always >= levelMinimum + 1

    // 2. HSV (NeeView HsvEffect.fx, quadratic positive soft gain)
    bool hsvEnabled = false;
    float hsvHue = 0.0f;        // -180..180 degrees
    float hsvSaturation = 0.0f; // -100..100
    float hsvValue = 0.0f;      // -100..100

    // 3. ColorSelect (NeeView ColorSelectEffect.fx; curve is divided by 100.0)
    bool colorSelectEnabled = false;
    float colorSelectHue = 15.0f;   // 0..360 degrees
    float colorSelectRange = 10.0f; // 0..100 (% of hue wheel)
    float colorSelectCurve = 10.0f; // 1..20 (represents 0.01..0.20)

    // 4. Monochrome (BT.709 luminance * tintColor)
    bool monochromeEnabled = false;
    float monochromeIntensity = 100.0f;     // 0..100
    uint32_t monochromeTintRgb = 0xFFFFFFu; // 0xRRGGBB

    // 5. ColorTone (BT.709 desaturation + dark/light ramp)
    bool colorToneEnabled = false;
    uint32_t colorToneDarkRgb = 0x1C1917u;  // 0xRRGGBB
    uint32_t colorToneLightRgb = 0xF3EAD8u; // 0xRRGGBB
    float colorToneAmount = 60.0f;          // 0..100
    float colorToneDesaturation = 80.0f;    // 0..100

    // 6. Basic filters (neutral defaults; supports grayscale/invert + full Web parity)
    float brightness = 100.0f; // 100 = identity
    float contrast = 100.0f;   // 100 = identity
    float saturation = 100.0f; // 100 = identity
    float hueRotate = 0.0f;    // 0 = identity (degrees)
    bool sepia = false;
    bool grayscale = false; // BT.709
    bool invert = false;
};

// Move-only precomputed LUT container. Allocates heap memory ONLY in MODE_3D_TETRA
// (33^3 * 4 floats = ~561 KiB); MODE_IDENTITY and MODE_1D_LUT use zero heap memory.
struct PrecomputedColorLut {
    ColorLutMode mode = MODE_IDENTITY;
    bool hasPreLevel = false;
    ColorFilterParams sanitizedParams{};
    uint8_t lut1d[3][256]{};
    // Maps input byte 0..255 -> [0.0f, 32.0f] 3D LUT coordinate (with optional Level shaper baked in).
    float preLevel[256]{};
    // 33^3 * 4 floats storing [outR_255, outG_255, outB_255, 0.0f] for NEON-aligned loads.
    UniqueBuf<float> lut3d;

    PrecomputedColorLut() noexcept = default;
    ~PrecomputedColorLut() noexcept = default;
    PrecomputedColorLut(const PrecomputedColorLut&) = delete;
    PrecomputedColorLut& operator=(const PrecomputedColorLut&) = delete;
    PrecomputedColorLut(PrecomputedColorLut&&) noexcept = default;
    PrecomputedColorLut& operator=(PrecomputedColorLut&&) noexcept = default;

    size_t heapBytes() const noexcept { return lut3d.byteSize(); }
};

// Clamps and validates all filter ranges to match `sanitizeMangaFilter`.
ColorFilterParams sanitizeColorFilterParams(const ColorFilterParams& params) noexcept;

// Returns true iff at least one stage modifies pixels.
bool hasActiveColorFilter(const ColorFilterParams& params) noexcept;

// Exact NeeView LevelEffect.fx bias curve (double precision).
double computeLevelBias(double p2, double t) noexcept;

// Exact single-channel LevelEffect.fx evaluation for t in [0, 1].
double evaluateLevelChannel(double t, const ColorFilterParams& params) noexcept;

// Computes exact 256-entry 8-bit Level LUT matching `computeLevelCurveLUT(level, 256)`.
void computeLevelCurveLut256(const ColorFilterParams& params, uint8_t outLut[256]) noexcept;

// Exact double-precision reference evaluation of the full color pipeline on
// Straight RGB in [0, 1] -> Straight RGB in [0, 1].
void evaluateNeeViewColor(
    float r,
    float g,
    float b,
    const ColorFilterParams& params,
    float* outR,
    float* outG,
    float* outB) noexcept;

// Builds an optimal MODE_IDENTITY / MODE_1D_LUT / MODE_3D_TETRA lookup table.
FilterStatus buildPrecomputedColorLut(
    const ColorFilterParams& params,
    PrecomputedColorLut* outLut) noexcept;

// Evaluates a precomputed LUT on Straight float RGB in [0, 1] -> Straight float RGB in [0, 1].
void sampleColorLutUnit(
    const PrecomputedColorLut& lut,
    float r,
    float g,
    float b,
    float* outR,
    float* outG,
    float* outB) noexcept;

// Applies `lut` to a Premultiplied RGBA8 image buffer.
// Supports both in-place (`src == dst`) and out-of-place (`src != dst`).
// Handles alpha safely: a==0 -> 0, a==255 -> division-free fast path, 0<a<255 -> unpremul/lookup/repremul/clamp<=a.
FilterStatus applyColorLut(
    const uint8_t* src,
    uint8_t* dst,
    int32_t width,
    int32_t height,
    int32_t srcStride,
    int32_t dstStride,
    const PrecomputedColorLut& lut,
    CancelCheckFn cancelFn = nullptr,
    void* cancelCtx = nullptr) noexcept;

} // namespace manga_filter
