#pragma once

// INVARIANT(§6.10)
// Zero-STL 3-pass streaming spatial anti-moire filter pipeline:
//   Pass 1: Premultiplied 1D separable Gaussian low-pass descreen (sliding ring buffer)
//   Pass 2: Separable 6-kernel resampling with subrect [top, bottom] & dotKeep support
//   Pass 3: Target-space 1D separable BT.709 USM sharpening with halo padding for webtoon strips
//
// Pixel format convention: Android ARGB_8888 memory byte order
// (Premultiplied RGBA: [R_pm, G_pm, B_pm, A], 0 <= R_pm, G_pm, B_pm <= A).
// Per-invocation extra heap memory is strictly bounded below 2 MB via row-streaming
// ring buffers and automatic column-band tiling for ultra-wide images.

#include "core_arena.h"

namespace manga_filter {

enum ResizeKernel : int32_t {
    KERNEL_LANCZOS3 = 0,
    KERNEL_SPLINE36 = 1, // Exact zimg piecewise cubic (13/11, -6/11, 1/11, ...)
    KERNEL_MITCHELL = 2, // Mitchell-Netravali (B = 1/3, C = 1/3)
    KERNEL_BICUBIC = 3,  // Catmull-Rom (B = 0, C = 0.5)
    KERNEL_BILINEAR = 4, // Triangle
    KERNEL_AREA = 5,     // Box / Area average (legacy compat)
};

// Strict scratch heap ceiling per spatial filter invocation (< 2 MB).
constexpr size_t kSpatialMaxScratchBytes = 1800u * 1024u;

struct SpatialFilterParams {
    // Pass 1: Low-pass Gaussian descreen strength (0..100; 0 disables Pass 1).
    float descreen = 0.0f;

    // Pass 2: Separable 6-kernel resampling.
    ResizeKernel kernel = KERNEL_LANCZOS3;
    // When true, never upscale beyond source resolution (clamps target / uses point sampling on upscaled axes).
    bool dotKeep = false;

    // Source vertical subrect [subrectTop, subrectBottom] mapped to [0, dstH] (in source pixel coordinates).
    // When both are 0.0 (default), covers the entire source height [0.0, (double)srcH].
    double subrectTop = 0.0;
    double subrectBottom = 0.0;

    // Pass 3: Target-space 1D separable USM sharpening.
    bool sharpenEnabled = false;
    float sharpenAmount = 0.0f;    // 0..200 (%)
    float sharpenRadius = 1.2f;    // 0.3..3.0 px
    float sharpenThreshold = 4.0f; // 0..20 (8-bit BT.709 luma delta)

    // Scale-adaptive anti-moire gating (default false preserves legacy fixed-strength callers/fixtures).
    bool scaleAdaptive = false;
    // Optional explicit scale ratio r = dst/src (> 0) used by webtoon strip tiling so all strips
    // share the full-page horizontal scale ratio and keep seamless boundaries.
    double overrideScaleRatio = 0.0;
};

struct ScaleAdaptiveSpatialResult {
    double scaleRatio = 1.0;
    double alpha = 1.0;
    double effSigma = 0.0;
    bool hasDescreen = false;
    float effUsmAmount = 0.0f;
    bool hasUsm = false;
};

// Clamps spatial parameters to valid bounds matching ReaderFilterTypes.ts.
SpatialFilterParams sanitizeSpatialFilterParams(const SpatialFilterParams& params) noexcept;

// Resolves effective descreen sigma and USM amount for the given source/target geometry.
ScaleAdaptiveSpatialResult resolveScaleAdaptiveSpatial(
    int32_t srcW,
    double subH,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& params) noexcept;

// Evaluates the 1D resampling kernel weight for normalized distance x.
double evaluateResizeKernel(double x, ResizeKernel kernel) noexcept;

// Returns the nominal support radius of the kernel (1.0, 2.0, or 3.0).
double resizeKernelSupport(ResizeKernel kernel) noexcept;

// Computes effective target dimensions respecting `dotKeep` (never exceeding source size).
void computeEffectiveTargetSize(
    int32_t srcW,
    int32_t srcH,
    double subrectTop,
    double subrectBottom,
    int32_t reqDstW,
    int32_t reqDstH,
    bool dotKeep,
    int32_t* outDstW,
    int32_t* outDstH) noexcept;

// Recommended source-space vertical halo rows (`ceil(3 * sigma)`) for webtoon strip region decoding.
int32_t computeDescreenHaloRows(float descreen) noexcept;

// Recommended target-space vertical halo rows (`ceil(3 * radius)`) for webtoon strip USM seamlessness.
int32_t computeUsmHaloRows(bool sharpenEnabled, float sharpenAmount, float sharpenRadius) noexcept;

// Returns exact peak scratch heap allocation in bytes that `runSpatialFilter` will allocate.
// Guaranteed strictly < 2 MB (<= kSpatialMaxScratchBytes) for all valid dimensions.
size_t estimateSpatialScratchBytes(
    int32_t srcW,
    int32_t srcH,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& params) noexcept;

// Runs the complete 3-pass spatial anti-moire filter pipeline on Premultiplied RGBA8 buffers.
// `src` and `dst` must not alias (unless all stages are no-ops and dimensions match).
// Checks `cancelFn(cancelCtx)` every 16 rows and returns FILTER_ERR_CANCELLED immediately on cancel.
FilterStatus runSpatialFilter(
    const uint8_t* src,
    int32_t srcW,
    int32_t srcH,
    int32_t srcStride,
    uint8_t* dst,
    int32_t dstW,
    int32_t dstH,
    int32_t dstStride,
    const SpatialFilterParams& params,
    CancelCheckFn cancelFn = nullptr,
    void* cancelCtx = nullptr) noexcept;

} // namespace manga_filter
