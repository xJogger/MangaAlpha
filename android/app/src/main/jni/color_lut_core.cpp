#include "color_lut_core.h"

#if defined(__aarch64__) || defined(__ARM_NEON)
#include <arm_neon.h>
#endif

namespace manga_filter {

namespace {

constexpr double kEps = 1.0e-10;
constexpr int32_t kCancelRowMask = 15; // Check cancel callback every 16 rows.

inline bool isFiniteF(float v) noexcept {
    return isfinite(v) != 0;
}

inline void rgbToHsvD(double r, double g, double b, double* outH, double* outS, double* outV) noexcept {
    const double maximum = maxVal(r, maxVal(g, b));
    const double minimum = minVal(r, minVal(g, b));
    const double delta = maximum - minimum;
    double hue = 0.0;
    if (delta > kEps) {
        if (maximum == r) {
            hue = fmod((g - b) / delta, 6.0);
        } else if (maximum == g) {
            hue = (b - r) / delta + 2.0;
        } else {
            hue = (r - g) / delta + 4.0;
        }
        hue /= 6.0;
        if (hue < 0.0) hue += 1.0;
    }
    *outH = hue;
    *outS = maximum > kEps ? (delta / maximum) : 0.0;
    *outV = maximum;
}

inline void hsvToRgbD(double h, double s, double v, double* outR, double* outG, double* outB) noexcept {
    const double safeH = isfinite(h) ? h : 0.0;
    const double wrapped = clamp01D(fracD(safeH + 1.0));
    const int sector = static_cast<int>(floor(wrapped * 6.0));
    const double fraction = wrapped * 6.0 - static_cast<double>(sector);
    const double p = v * (1.0 - s);
    const double q = v * (1.0 - fraction * s);
    const double t = v * (1.0 - (1.0 - fraction) * s);
    switch (((sector % 6) + 6) % 6) {
        case 0:
            *outR = v;
            *outG = t;
            *outB = p;
            break;
        case 1:
            *outR = q;
            *outG = v;
            *outB = p;
            break;
        case 2:
            *outR = p;
            *outG = v;
            *outB = t;
            break;
        case 3:
            *outR = p;
            *outG = q;
            *outB = v;
            break;
        case 4:
            *outR = t;
            *outG = p;
            *outB = v;
            break;
        default:
            *outR = v;
            *outG = p;
            *outB = q;
            break;
    }
}

inline void unpackRgb24(uint32_t rgb, double* outR, double* outG, double* outB) noexcept {
    *outR = static_cast<double>((rgb >> 16u) & 0xFFu) / 255.0;
    *outG = static_cast<double>((rgb >> 8u) & 0xFFu) / 255.0;
    *outB = static_cast<double>(rgb & 0xFFu) / 255.0;
}

inline void evaluateNeeViewColorD(
    double r,
    double g,
    double b,
    const ColorFilterParams& p,
    double* outR,
    double* outG,
    double* outB) noexcept {
    r = clamp01D(r);
    g = clamp01D(g);
    b = clamp01D(b);

    // 1. Level (NeeView LevelEffect.fx)
    if (p.levelEnabled) {
        r = evaluateLevelChannel(r, p);
        g = evaluateLevelChannel(g, p);
        b = evaluateLevelChannel(b, p);
    }

    // 2. HSV (NeeView HsvEffect.fx: quadratic positive soft gain)
    if (p.hsvEnabled) {
        double h = 0.0;
        double s = 0.0;
        double v = 0.0;
        rgbToHsvD(r, g, b, &h, &s, &v);
        h = fracD(h + static_cast<double>(p.hsvHue) / 360.0 + 1.0);
        const double sat = static_cast<double>(p.hsvSaturation) / 100.0;
        s = sat >= 0.0 ? (s + (1.0 - s) * sat * s) : (s * (1.0 + sat));
        const double val = static_cast<double>(p.hsvValue) / 100.0;
        v = val >= 0.0 ? (v + (1.0 - v) * val * v) : (v * (1.0 + val));
        hsvToRgbD(clamp01D(h), clamp01D(s), clamp01D(v), &r, &g, &b);
    }

    // 3. ColorSelect (NeeView ColorSelectEffect.fx: mandatory curve / 100.0)
    if (p.colorSelectEnabled) {
        double h = 0.0;
        double s = 0.0;
        double v = 0.0;
        rgbToHsvD(r, g, b, &h, &s, &v);
        const double targetH = static_cast<double>(p.colorSelectHue) / 360.0;
        const double distance = fabs(fracD(fracD(targetH - h + 1.0) + 0.5) - 0.5);
        const double curveFraction = maxVal(static_cast<double>(p.colorSelectCurve) / 100.0, 1.0e-4);
        const double radius = clampD(
            (kPi * (distance - (static_cast<double>(p.colorSelectRange) / 100.0) * 0.5)) / curveFraction,
            0.0,
            kPi);
        s *= cos(radius) * 0.5 + 0.5;
        hsvToRgbD(h, clamp01D(s), v, &r, &g, &b);
    }

    // 4. Monochrome (BT.709 luma * tintColor)
    if (p.monochromeEnabled) {
        const double luma = lumaBt709D(r, g, b);
        const double amount = clamp01D(static_cast<double>(p.monochromeIntensity) / 100.0);
        double tintR = 1.0;
        double tintG = 1.0;
        double tintB = 1.0;
        unpackRgb24(p.monochromeTintRgb, &tintR, &tintG, &tintB);
        r += (luma * tintR - r) * amount;
        g += (luma * tintG - g) * amount;
        b += (luma * tintB - b) * amount;
    }

    // 5. ColorTone (BT.709 desaturation + dark/light linear ramp)
    if (p.colorToneEnabled) {
        const double gray = lumaBt709D(r, g, b);
        const double desat = clamp01D(static_cast<double>(p.colorToneDesaturation) / 100.0);
        const double baseR = r + (gray - r) * desat;
        const double baseG = g + (gray - g) * desat;
        const double baseB = b + (gray - b) * desat;
        const double mixAmount = clamp01D(static_cast<double>(p.colorToneAmount) / 100.0);
        double darkR = 0.0;
        double darkG = 0.0;
        double darkB = 0.0;
        double lightR = 1.0;
        double lightG = 1.0;
        double lightB = 1.0;
        unpackRgb24(p.colorToneDarkRgb, &darkR, &darkG, &darkB);
        unpackRgb24(p.colorToneLightRgb, &lightR, &lightG, &lightB);
        const double grayClamped = clamp01D(gray);
        const double toneR = darkR + (lightR - darkR) * grayClamped;
        const double toneG = darkG + (lightG - darkG) * grayClamped;
        const double toneB = darkB + (lightB - darkB) * grayClamped;
        r = baseR + (toneR - baseR) * mixAmount;
        g = baseG + (toneG - baseG) * mixAmount;
        b = baseB + (toneB - baseB) * mixAmount;
    }

    // 6. Basic filters (brightness, contrast, saturation, hueRotate, sepia, grayscale, invert)
    if (fabs(static_cast<double>(p.brightness) - 100.0) > 1.0e-5) {
        const double bf = static_cast<double>(p.brightness) / 100.0;
        r *= bf;
        g *= bf;
        b *= bf;
    }
    if (fabs(static_cast<double>(p.contrast) - 100.0) > 1.0e-5) {
        const double cf = static_cast<double>(p.contrast) / 100.0;
        r = (r - 0.5) * cf + 0.5;
        g = (g - 0.5) * cf + 0.5;
        b = (b - 0.5) * cf + 0.5;
    }
    if (fabs(static_cast<double>(p.saturation) - 100.0) > 1.0e-5) {
        const double gray = lumaBt709D(r, g, b);
        const double sf = static_cast<double>(p.saturation) / 100.0;
        r = gray + (r - gray) * sf;
        g = gray + (g - gray) * sf;
        b = gray + (b - gray) * sf;
    }
    if (fabs(static_cast<double>(p.hueRotate)) > 1.0e-5) {
        const double angle = static_cast<double>(p.hueRotate) * kPi / 180.0;
        const double cosA = cos(angle);
        const double sinA = sin(angle);
        const double m0 = 0.213 + cosA * 0.787 - sinA * 0.213;
        const double m1 = 0.715 - cosA * 0.715 - sinA * 0.715;
        const double m2 = 0.072 - cosA * 0.072 + sinA * 0.928;
        const double m3 = 0.213 - cosA * 0.213 + sinA * 0.143;
        const double m4 = 0.715 + cosA * 0.285 + sinA * 0.14;
        const double m5 = 0.072 - cosA * 0.072 - sinA * 0.283;
        const double m6 = 0.213 - cosA * 0.213 - sinA * 0.787;
        const double m7 = 0.715 - cosA * 0.715 + sinA * 0.715;
        const double m8 = 0.072 + cosA * 0.928 + sinA * 0.072;
        const double nr = m0 * r + m1 * g + m2 * b;
        const double ng = m3 * r + m4 * g + m5 * b;
        const double nb = m6 * r + m7 * g + m8 * b;
        r = nr;
        g = ng;
        b = nb;
    }
    if (p.sepia) {
        const double sr = 0.393 * r + 0.769 * g + 0.189 * b;
        const double sg = 0.349 * r + 0.686 * g + 0.168 * b;
        const double sb = 0.272 * r + 0.534 * g + 0.131 * b;
        r = sr;
        g = sg;
        b = sb;
    }
    if (p.grayscale) {
        const double gray = lumaBt709D(r, g, b);
        r = gray;
        g = gray;
        b = gray;
    }
    if (p.invert) {
        r = 1.0 - r;
        g = 1.0 - g;
        b = 1.0 - b;
    }

    *outR = clamp01D(r);
    *outG = clamp01D(g);
    *outB = clamp01D(b);
}

inline bool hasCrossChannelStage(const ColorFilterParams& p) noexcept {
    return p.hsvEnabled ||
           p.colorSelectEnabled ||
           p.monochromeEnabled ||
           p.colorToneEnabled ||
           p.sepia ||
           p.grayscale ||
           fabsf(p.saturation - 100.0f) > 1.0e-4f ||
           fabsf(p.hueRotate) > 1.0e-4f;
}

inline bool hasChannelIndependentStage(const ColorFilterParams& p) noexcept {
    return p.levelEnabled ||
           p.invert ||
           fabsf(p.brightness - 100.0f) > 1.0e-4f ||
           fabsf(p.contrast - 100.0f) > 1.0e-4f;
}

// Sakamoto tetrahedral interpolation over a 33^3 * 4 float LUT storing [0..255] outputs.
// All 6 tetrahedra share the neutral gray diagonal (0,0,0) -> (1,1,1), so R==G==B inputs
// interpolate strictly between (k,k,k) and (k+1,k+1,k+1) with zero chromatic drift.
inline void sampleTetra3d255(
    const float* lut3d,
    float fr,
    float fg,
    float fb,
    float* outR255,
    float* outG255,
    float* outB255) noexcept {
    const float maxCoord = static_cast<float>(kColorLut3dSize - 1);
    fr = clampF(fr, 0.0f, maxCoord);
    fg = clampF(fg, 0.0f, maxCoord);
    fb = clampF(fb, 0.0f, maxCoord);

    int32_t r0 = static_cast<int32_t>(fr);
    int32_t g0 = static_cast<int32_t>(fg);
    int32_t b0 = static_cast<int32_t>(fb);
    if (r0 > kColorLut3dSize - 2) r0 = kColorLut3dSize - 2;
    if (g0 > kColorLut3dSize - 2) g0 = kColorLut3dSize - 2;
    if (b0 > kColorLut3dSize - 2) b0 = kColorLut3dSize - 2;

    const float rx = fr - static_cast<float>(r0);
    const float gx = fg - static_cast<float>(g0);
    const float bx = fb - static_cast<float>(b0);

    const size_t baseOffset =
        static_cast<size_t>(r0) * kColorLut3dStrideR +
        static_cast<size_t>(g0) * kColorLut3dStrideG +
        static_cast<size_t>(b0) * kColorLut3dStrideB;

    const float* c000 = lut3d + baseOffset;
    const float* c111 = c000 + kColorLut3dStrideR + kColorLut3dStrideG + kColorLut3dStrideB;

    const float* p1 = nullptr;
    const float* p2 = nullptr;
    float w0 = 0.0f;
    float w1 = 0.0f;
    float w2 = 0.0f;
    float w3 = 0.0f;

    if (rx >= gx) {
        if (gx >= bx) {
            // rx >= gx >= bx
            p1 = c000 + kColorLut3dStrideR;
            p2 = p1 + kColorLut3dStrideG;
            w0 = 1.0f - rx;
            w1 = rx - gx;
            w2 = gx - bx;
            w3 = bx;
        } else if (rx >= bx) {
            // rx >= bx > gx
            p1 = c000 + kColorLut3dStrideR;
            p2 = p1 + kColorLut3dStrideB;
            w0 = 1.0f - rx;
            w1 = rx - bx;
            w2 = bx - gx;
            w3 = gx;
        } else {
            // bx > rx >= gx
            p1 = c000 + kColorLut3dStrideB;
            p2 = p1 + kColorLut3dStrideR;
            w0 = 1.0f - bx;
            w1 = bx - rx;
            w2 = rx - gx;
            w3 = gx;
        }
    } else {
        if (bx >= gx) {
            // bx >= gx > rx
            p1 = c000 + kColorLut3dStrideB;
            p2 = p1 + kColorLut3dStrideG;
            w0 = 1.0f - bx;
            w1 = bx - gx;
            w2 = gx - rx;
            w3 = rx;
        } else if (bx >= rx) {
            // gx > bx >= rx
            p1 = c000 + kColorLut3dStrideG;
            p2 = p1 + kColorLut3dStrideB;
            w0 = 1.0f - gx;
            w1 = gx - bx;
            w2 = bx - rx;
            w3 = rx;
        } else {
            // gx > rx > bx
            p1 = c000 + kColorLut3dStrideG;
            p2 = p1 + kColorLut3dStrideR;
            w0 = 1.0f - gx;
            w1 = gx - rx;
            w2 = rx - bx;
            w3 = bx;
        }
    }

#if defined(__aarch64__) || defined(__ARM_NEON)
    float32x4_t acc = vmulq_n_f32(vld1q_f32(c000), w0);
    acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(p1), w1));
    acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(p2), w2));
    acc = vaddq_f32(acc, vmulq_n_f32(vld1q_f32(c111), w3));
    float tmp[4];
    vst1q_f32(tmp, acc);
    *outR255 = tmp[0];
    *outG255 = tmp[1];
    *outB255 = tmp[2];
#else
    *outR255 = ((c000[0] * w0 + p1[0] * w1) + p2[0] * w2) + c111[0] * w3;
    *outG255 = ((c000[1] * w0 + p1[1] * w1) + p2[1] * w2) + c111[1] * w3;
    *outB255 = ((c000[2] * w0 + p1[2] * w1) + p2[2] * w2) + c111[2] * w3;
#endif
}

} // namespace

ColorFilterParams sanitizeColorFilterParams(const ColorFilterParams& in) noexcept {
    ColorFilterParams out = in;

    float black = isFiniteF(in.levelBlack) ? clampF(in.levelBlack, 0.0f, 95.0f) : 0.0f;
    float white = isFiniteF(in.levelWhite) ? clampF(in.levelWhite, 5.0f, 100.0f) : 100.0f;
    if (white < black + 5.0f) white = minVal(100.0f, black + 5.0f);
    if (black > white - 5.0f) black = maxVal(0.0f, white - 5.0f);
    out.levelBlack = black;
    out.levelWhite = white;
    out.levelCenter = isFiniteF(in.levelCenter) ? clampF(in.levelCenter, 5.0f, 95.0f) : 50.0f;

    float minimum = isFiniteF(in.levelMinimum) ? clampF(in.levelMinimum, 0.0f, 95.0f) : 0.0f;
    float maximum = isFiniteF(in.levelMaximum) ? clampF(in.levelMaximum, 5.0f, 100.0f) : 100.0f;
    if (maximum < minimum + 1.0f) maximum = minVal(100.0f, minimum + 1.0f);
    if (minimum > maximum - 1.0f) minimum = maxVal(0.0f, maximum - 1.0f);
    out.levelMinimum = minimum;
    out.levelMaximum = maximum;

    out.hsvHue = isFiniteF(in.hsvHue) ? clampF(in.hsvHue, -180.0f, 180.0f) : 0.0f;
    out.hsvSaturation = isFiniteF(in.hsvSaturation) ? clampF(in.hsvSaturation, -100.0f, 100.0f) : 0.0f;
    out.hsvValue = isFiniteF(in.hsvValue) ? clampF(in.hsvValue, -100.0f, 100.0f) : 0.0f;

    out.colorSelectHue = isFiniteF(in.colorSelectHue) ? clampF(in.colorSelectHue, 0.0f, 360.0f) : 15.0f;
    out.colorSelectRange = isFiniteF(in.colorSelectRange) ? clampF(in.colorSelectRange, 0.0f, 100.0f) : 10.0f;
    out.colorSelectCurve = isFiniteF(in.colorSelectCurve) ? clampF(in.colorSelectCurve, 1.0f, 20.0f) : 10.0f;

    out.monochromeIntensity = isFiniteF(in.monochromeIntensity) ? clampF(in.monochromeIntensity, 0.0f, 100.0f) : 100.0f;
    out.monochromeTintRgb = in.monochromeTintRgb & 0xFFFFFFu;

    out.colorToneDarkRgb = in.colorToneDarkRgb & 0xFFFFFFu;
    out.colorToneLightRgb = in.colorToneLightRgb & 0xFFFFFFu;
    out.colorToneAmount = isFiniteF(in.colorToneAmount) ? clampF(in.colorToneAmount, 0.0f, 100.0f) : 60.0f;
    out.colorToneDesaturation = isFiniteF(in.colorToneDesaturation) ? clampF(in.colorToneDesaturation, 0.0f, 100.0f) : 80.0f;

    out.brightness = isFiniteF(in.brightness) ? clampF(in.brightness, 0.0f, 400.0f) : 100.0f;
    out.contrast = isFiniteF(in.contrast) ? clampF(in.contrast, 0.0f, 400.0f) : 100.0f;
    out.saturation = isFiniteF(in.saturation) ? clampF(in.saturation, 0.0f, 400.0f) : 100.0f;
    out.hueRotate = isFiniteF(in.hueRotate) ? clampF(in.hueRotate, -360.0f, 360.0f) : 0.0f;

    return out;
}

bool hasActiveColorFilter(const ColorFilterParams& params) noexcept {
    const ColorFilterParams p = sanitizeColorFilterParams(params);
    return hasCrossChannelStage(p) || hasChannelIndependentStage(p);
}

double computeLevelBias(double p2, double t) noexcept {
    const double p = clampD(isfinite(p2) ? p2 : 0.5, 0.05, 0.95);
    const double x = clamp01D(isfinite(t) ? t : 0.0);
    return x <= p ? (x * (1.0 - p)) / p : ((x - p) * p) / (1.0 - p) + (1.0 - p);
}

double evaluateLevelChannel(double t, const ColorFilterParams& params) noexcept {
    const double black = static_cast<double>(params.levelBlack) / 100.0;
    const double white = static_cast<double>(params.levelWhite) / 100.0;
    const double span = maxVal(0.0001, white - black);
    const double clamped = clamp01D(isfinite(t) ? t : 0.0);
    const double stretched = clamp01D((clamped - black) / span);
    const double biased = computeLevelBias(static_cast<double>(params.levelCenter) / 100.0, stretched);
    const double minimum = static_cast<double>(params.levelMinimum) / 100.0;
    const double maximum = static_cast<double>(params.levelMaximum) / 100.0;
    return clamp01D(minimum + (maximum - minimum) * biased);
}

void computeLevelCurveLut256(const ColorFilterParams& params, uint8_t outLut[256]) noexcept {
    if (!outLut) return;
    const ColorFilterParams p = sanitizeColorFilterParams(params);
    for (int32_t i = 0; i < 256; ++i) {
        if (!p.levelEnabled) {
            outLut[i] = static_cast<uint8_t>(i);
        } else {
            const double t = static_cast<double>(i) / 255.0;
            outLut[i] = unitToU8D(evaluateLevelChannel(t, p));
        }
    }
}

void evaluateNeeViewColor(
    float r,
    float g,
    float b,
    const ColorFilterParams& params,
    float* outR,
    float* outG,
    float* outB) noexcept {
    if (!outR || !outG || !outB) return;
    const ColorFilterParams p = sanitizeColorFilterParams(params);
    double dr = 0.0;
    double dg = 0.0;
    double db = 0.0;
    evaluateNeeViewColorD(
        static_cast<double>(r),
        static_cast<double>(g),
        static_cast<double>(b),
        p,
        &dr,
        &dg,
        &db);
    *outR = static_cast<float>(dr);
    *outG = static_cast<float>(dg);
    *outB = static_cast<float>(db);
}

FilterStatus buildPrecomputedColorLut(
    const ColorFilterParams& params,
    PrecomputedColorLut* outLut) noexcept {
    if (!outLut) return FILTER_ERR_INVALID_ARG;

    const ColorFilterParams p = sanitizeColorFilterParams(params);
    outLut->sanitizedParams = p;
    outLut->hasPreLevel = false;
    outLut->lut3d.reset();

    if (!hasCrossChannelStage(p)) {
        if (!hasChannelIndependentStage(p)) {
            outLut->mode = MODE_IDENTITY;
            return FILTER_OK;
        }
        outLut->mode = MODE_1D_LUT;
        for (int32_t i = 0; i < 256; ++i) {
            const double v = static_cast<double>(i) / 255.0;
            double rr = 0.0;
            double gg = 0.0;
            double bb = 0.0;
            evaluateNeeViewColorD(v, v, v, p, &rr, &gg, &bb);
            outLut->lut1d[0][i] = unitToU8D(rr);
            outLut->lut1d[1][i] = unitToU8D(gg);
            outLut->lut1d[2][i] = unitToU8D(bb);
        }
        return FILTER_OK;
    }

    // MODE_3D_TETRA: keep Level in a 1D pre-shaper so sharp black/white/center kinks
    // suffer zero 33-point lattice error, and populate the 33^3 table for the remaining stages.
    UniqueBuf<float> table;
    if (!table.alloc(kColorLut3dFloatCount)) {
        outLut->mode = MODE_IDENTITY;
        return FILTER_ERR_OOM;
    }

    outLut->hasPreLevel = p.levelEnabled;
    const double gridScaleD = static_cast<double>(kColorLut3dSize - 1);
    for (int32_t i = 0; i < 256; ++i) {
        const double t = static_cast<double>(i) / 255.0;
        const double shaped = p.levelEnabled ? evaluateLevelChannel(t, p) : t;
        outLut->preLevel[i] = static_cast<float>(shaped * gridScaleD);
    }

    ColorFilterParams tailParams = p;
    tailParams.levelEnabled = false;

    const double invGrid = 1.0 / gridScaleD;
    float* dst = table.data();
    for (int32_t ri = 0; ri < kColorLut3dSize; ++ri) {
        const double r = static_cast<double>(ri) * invGrid;
        for (int32_t gi = 0; gi < kColorLut3dSize; ++gi) {
            const double g = static_cast<double>(gi) * invGrid;
            for (int32_t bi = 0; bi < kColorLut3dSize; ++bi) {
                const double b = static_cast<double>(bi) * invGrid;
                double outR = 0.0;
                double outG = 0.0;
                double outB = 0.0;
                evaluateNeeViewColorD(r, g, b, tailParams, &outR, &outG, &outB);
                dst[0] = static_cast<float>(outR * 255.0);
                dst[1] = static_cast<float>(outG * 255.0);
                dst[2] = static_cast<float>(outB * 255.0);
                dst[3] = 0.0f;
                dst += 4;
            }
        }
    }

    outLut->lut3d = static_cast<UniqueBuf<float>&&>(table);
    outLut->mode = MODE_3D_TETRA;
    return FILTER_OK;
}

void sampleColorLutUnit(
    const PrecomputedColorLut& lut,
    float r,
    float g,
    float b,
    float* outR,
    float* outG,
    float* outB) noexcept {
    if (!outR || !outG || !outB) return;

    r = clamp01F(r);
    g = clamp01F(g);
    b = clamp01F(b);

    if (lut.mode == MODE_IDENTITY) {
        *outR = r;
        *outG = g;
        *outB = b;
        return;
    }

    if (lut.mode == MODE_1D_LUT || lut.lut3d.size() != kColorLut3dFloatCount) {
        evaluateNeeViewColor(r, g, b, lut.sanitizedParams, outR, outG, outB);
        return;
    }

    double dr = static_cast<double>(r);
    double dg = static_cast<double>(g);
    double db = static_cast<double>(b);
    if (lut.hasPreLevel) {
        dr = evaluateLevelChannel(dr, lut.sanitizedParams);
        dg = evaluateLevelChannel(dg, lut.sanitizedParams);
        db = evaluateLevelChannel(db, lut.sanitizedParams);
    }

    const float scale = static_cast<float>(kColorLut3dSize - 1);
    float r255 = 0.0f;
    float g255 = 0.0f;
    float b255 = 0.0f;
    sampleTetra3d255(
        lut.lut3d.data(),
        static_cast<float>(dr) * scale,
        static_cast<float>(dg) * scale,
        static_cast<float>(db) * scale,
        &r255,
        &g255,
        &b255);
    *outR = clamp01F(r255 * (1.0f / 255.0f));
    *outG = clamp01F(g255 * (1.0f / 255.0f));
    *outB = clamp01F(b255 * (1.0f / 255.0f));
}

FilterStatus applyColorLut(
    const uint8_t* src,
    uint8_t* dst,
    int32_t width,
    int32_t height,
    int32_t srcStride,
    int32_t dstStride,
    const PrecomputedColorLut& lut,
    CancelCheckFn cancelFn,
    void* cancelCtx) noexcept {
    if (!src || !dst || width <= 0 || height <= 0) {
        return FILTER_ERR_INVALID_ARG;
    }
    if (width > INT32_MAX / 4) {
        return FILTER_ERR_INVALID_ARG;
    }
    const int32_t minStride = width * 4;
    if (srcStride < minStride || dstStride < minStride) {
        return FILTER_ERR_INVALID_ARG;
    }

    if (lut.mode == MODE_IDENTITY) {
        if (src == dst && srcStride == dstStride) {
            return FILTER_OK;
        }
        const size_t rowBytes = static_cast<size_t>(width) * 4u;
        for (int32_t y = 0; y < height; ++y) {
            if ((y & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                return FILTER_ERR_CANCELLED;
            }
            const uint8_t* sRow = src + static_cast<size_t>(y) * static_cast<size_t>(srcStride);
            uint8_t* dRow = dst + static_cast<size_t>(y) * static_cast<size_t>(dstStride);
            memmove(dRow, sRow, rowBytes);
        }
        return FILTER_OK;
    }

    if (lut.mode == MODE_1D_LUT) {
        const uint8_t* lutR = lut.lut1d[0];
        const uint8_t* lutG = lut.lut1d[1];
        const uint8_t* lutB = lut.lut1d[2];
        for (int32_t y = 0; y < height; ++y) {
            if ((y & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                return FILTER_ERR_CANCELLED;
            }
            const uint8_t* sRow = src + static_cast<size_t>(y) * static_cast<size_t>(srcStride);
            uint8_t* dRow = dst + static_cast<size_t>(y) * static_cast<size_t>(dstStride);
            for (int32_t x = 0; x < width; ++x) {
                const uint8_t* sp = sRow + static_cast<size_t>(x) * 4u;
                uint8_t* dp = dRow + static_cast<size_t>(x) * 4u;
                const uint8_t a = sp[3];
                if (a == 255u) {
                    dp[0] = lutR[sp[0]];
                    dp[1] = lutG[sp[1]];
                    dp[2] = lutB[sp[2]];
                    dp[3] = 255u;
                } else if (a == 0u) {
                    dp[0] = 0u;
                    dp[1] = 0u;
                    dp[2] = 0u;
                    dp[3] = 0u;
                } else {
                    const float aF = static_cast<float>(a);
                    const float invA = 1.0f / aF;
                    const float rIn = clamp01F(static_cast<float>(minVal(sp[0], a)) * invA);
                    const float gIn = clamp01F(static_cast<float>(minVal(sp[1], a)) * invA);
                    const float bIn = clamp01F(static_cast<float>(minVal(sp[2], a)) * invA);
                    float rOut = 0.0f;
                    float gOut = 0.0f;
                    float bOut = 0.0f;
                    evaluateNeeViewColor(rIn, gIn, bIn, lut.sanitizedParams, &rOut, &gOut, &bOut);
                    dp[0] = minVal(roundClampU8F(clamp01F(rOut) * aF), a);
                    dp[1] = minVal(roundClampU8F(clamp01F(gOut) * aF), a);
                    dp[2] = minVal(roundClampU8F(clamp01F(bOut) * aF), a);
                    dp[3] = a;
                }
            }
        }
        return FILTER_OK;
    }

    if (lut.mode == MODE_3D_TETRA) {
        if (lut.lut3d.size() != kColorLut3dFloatCount) {
            return FILTER_ERR_INVALID_ARG;
        }
        const float* lut3d = lut.lut3d.data();
        const float* preLevel = lut.preLevel;
        const float gridScale = static_cast<float>(kColorLut3dSize - 1);

        for (int32_t y = 0; y < height; ++y) {
            if ((y & kCancelRowMask) == 0 && checkCancelled(cancelFn, cancelCtx)) {
                return FILTER_ERR_CANCELLED;
            }
            const uint8_t* sRow = src + static_cast<size_t>(y) * static_cast<size_t>(srcStride);
            uint8_t* dRow = dst + static_cast<size_t>(y) * static_cast<size_t>(dstStride);
            for (int32_t x = 0; x < width; ++x) {
                const uint8_t* sp = sRow + static_cast<size_t>(x) * 4u;
                uint8_t* dp = dRow + static_cast<size_t>(x) * 4u;
                const uint8_t a = sp[3];
                if (a == 255u) {
                    float r255 = 0.0f;
                    float g255 = 0.0f;
                    float b255 = 0.0f;
                    sampleTetra3d255(
                        lut3d,
                        preLevel[sp[0]],
                        preLevel[sp[1]],
                        preLevel[sp[2]],
                        &r255,
                        &g255,
                        &b255);
                    dp[0] = roundClampU8F(r255);
                    dp[1] = roundClampU8F(g255);
                    dp[2] = roundClampU8F(b255);
                    dp[3] = 255u;
                } else if (a == 0u) {
                    dp[0] = 0u;
                    dp[1] = 0u;
                    dp[2] = 0u;
                    dp[3] = 0u;
                } else {
                    const float aF = static_cast<float>(a);
                    const float invA = 1.0f / aF;
                    double dr = static_cast<double>(clamp01F(static_cast<float>(minVal(sp[0], a)) * invA));
                    double dg = static_cast<double>(clamp01F(static_cast<float>(minVal(sp[1], a)) * invA));
                    double db = static_cast<double>(clamp01F(static_cast<float>(minVal(sp[2], a)) * invA));
                    if (lut.hasPreLevel) {
                        dr = evaluateLevelChannel(dr, lut.sanitizedParams);
                        dg = evaluateLevelChannel(dg, lut.sanitizedParams);
                        db = evaluateLevelChannel(db, lut.sanitizedParams);
                    }
                    float r255 = 0.0f;
                    float g255 = 0.0f;
                    float b255 = 0.0f;
                    sampleTetra3d255(
                        lut3d,
                        static_cast<float>(dr) * gridScale,
                        static_cast<float>(dg) * gridScale,
                        static_cast<float>(db) * gridScale,
                        &r255,
                        &g255,
                        &b255);
                    const float premulScale = aF * (1.0f / 255.0f);
                    dp[0] = minVal(roundClampU8F(clampF(r255, 0.0f, 255.0f) * premulScale), a);
                    dp[1] = minVal(roundClampU8F(clampF(g255, 0.0f, 255.0f) * premulScale), a);
                    dp[2] = minVal(roundClampU8F(clampF(b255, 0.0f, 255.0f) * premulScale), a);
                    dp[3] = a;
                }
            }
        }
        return FILTER_OK;
    }

    return FILTER_ERR_INVALID_ARG;
}

} // namespace manga_filter
