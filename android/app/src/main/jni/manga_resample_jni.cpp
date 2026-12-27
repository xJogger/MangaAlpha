#include <android/bitmap.h>
#include <jni.h>
#include <math.h>
#include <stdint.h>
#include <string.h>

#if defined(__aarch64__) || defined(__ARM_NEON)
#include <arm_neon.h>
#endif

#define STBIR_ASSERT(x) ((void)0)
#define STB_IMAGE_RESIZE_IMPLEMENTATION
#include "stb_image_resize2.h"

#include "color_lut_core.h"
#include "core_arena.h"
#include "jni_bitmap_util.h"
#include "spatial_filter_core.h"

namespace {

using manga_filter::ColorFilterParams;
using manga_filter::ColorLutMode;
using manga_filter::FILTER_ERR_CANCELLED;
using manga_filter::FILTER_ERR_INVALID_ARG;
using manga_filter::FILTER_ERR_OOM;
using manga_filter::FILTER_OK;
using manga_filter::FilterStatus;
using manga_filter::KERNEL_AREA;
using manga_filter::KERNEL_LANCZOS3;
using manga_filter::PrecomputedColorLut;
using manga_filter::ResizeKernel;
using manga_filter::SpatialFilterParams;
using manga_filter::clampF;
using manga_filter::clampVal;
using manga_filter::kColorLut3dFloatCount;
using manga_filter::kColorLut3dSize;
using manga_filter::kColorLut3dStrideB;
using manga_filter::kColorLut3dStrideG;
using manga_filter::kColorLut3dStrideR;
using manga_filter::minVal;
using manga_filter::roundClampU8F;
using manga_jni::EpochCancelToken;
using manga_jni::LockedBitmap;

constexpr int32_t kCancelRowMask = 15;
constexpr size_t kLut1dByteSize = 3u * 256u;
constexpr size_t kPreLevelByteSize = 256u * sizeof(float);
constexpr size_t kLut3dByteSize = kColorLut3dFloatCount * sizeof(float);

stbir_real sinc(stbir_real x) {
    constexpr stbir_real pi = 3.14159265358979323846;
    return x == 0.0 ? 1.0 : sin(pi * x) / (pi * x);
}

stbir_real lanczos3(stbir_real x, stbir_real, void*) {
    return fabs(x) < 3.0 ? sinc(x) * sinc(x / 3.0) : 0.0;
}

stbir_real lanczos3Support(stbir_real, void*) { return 3.0; }

class ScopedByteArrayRead {
public:
    ScopedByteArrayRead(JNIEnv* env, jbyteArray array) noexcept
        : env_(env), array_(array), data_(nullptr), length_(0) {
        if (!env_ || !array_) return;
        const jsize len = env_->GetArrayLength(array_);
        if (len <= 0) return;
        jbyte* ptr = env_->GetByteArrayElements(array_, nullptr);
        if (!ptr) return;
        data_ = ptr;
        length_ = static_cast<size_t>(len);
    }

    ~ScopedByteArrayRead() noexcept {
        if (env_ && array_ && data_) {
            env_->ReleaseByteArrayElements(array_, data_, JNI_ABORT);
        }
    }

    ScopedByteArrayRead(const ScopedByteArrayRead&) = delete;
    ScopedByteArrayRead& operator=(const ScopedByteArrayRead&) = delete;

    const uint8_t* bytes() const noexcept { return reinterpret_cast<const uint8_t*>(data_); }
    size_t size() const noexcept { return length_; }
    explicit operator bool() const noexcept { return data_ != nullptr && length_ > 0; }

private:
    JNIEnv* env_;
    jbyteArray array_;
    jbyte* data_;
    size_t length_;
};

inline float sampleLut1dLinear(const uint8_t* lut, float coord255) noexcept {
    const float c = clampF(coord255, 0.0f, 255.0f);
    int32_t i0 = static_cast<int32_t>(c);
    if (i0 >= 255) return static_cast<float>(lut[255]);
    const float frac = c - static_cast<float>(i0);
    const float v0 = static_cast<float>(lut[i0]);
    const float v1 = static_cast<float>(lut[i0 + 1]);
    return v0 + (v1 - v0) * frac;
}

inline float samplePreLevelLinear(const float* preLevel, float coord255) noexcept {
    const float c = clampF(coord255, 0.0f, 255.0f);
    int32_t i0 = static_cast<int32_t>(c);
    if (i0 >= 255) return preLevel[255];
    const float frac = c - static_cast<float>(i0);
    const float v0 = preLevel[i0];
    const float v1 = preLevel[i0 + 1];
    return v0 + (v1 - v0) * frac;
}

// Sakamoto tetrahedral interpolation over aligned 33^3 * 4 float LUT (zero heap copy per tile).
inline void sampleTetra3dAligned(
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
            p1 = c000 + kColorLut3dStrideR;
            p2 = p1 + kColorLut3dStrideG;
            w0 = 1.0f - rx;
            w1 = rx - gx;
            w2 = gx - bx;
            w3 = bx;
        } else if (rx >= bx) {
            p1 = c000 + kColorLut3dStrideR;
            p2 = p1 + kColorLut3dStrideB;
            w0 = 1.0f - rx;
            w1 = rx - bx;
            w2 = bx - gx;
            w3 = gx;
        } else {
            p1 = c000 + kColorLut3dStrideB;
            p2 = p1 + kColorLut3dStrideR;
            w0 = 1.0f - bx;
            w1 = bx - rx;
            w2 = rx - gx;
            w3 = gx;
        }
    } else {
        if (bx >= gx) {
            p1 = c000 + kColorLut3dStrideB;
            p2 = p1 + kColorLut3dStrideG;
            w0 = 1.0f - bx;
            w1 = bx - gx;
            w2 = gx - rx;
            w3 = rx;
        } else if (bx >= rx) {
            p1 = c000 + kColorLut3dStrideG;
            p2 = p1 + kColorLut3dStrideB;
            w0 = 1.0f - gx;
            w1 = gx - bx;
            w2 = bx - rx;
            w3 = rx;
        } else {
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

FilterStatus applySerializedColorLut(
    const uint8_t* src,
    uint8_t* dst,
    int32_t width,
    int32_t height,
    int32_t srcStride,
    int32_t dstStride,
    ColorLutMode mode,
    const uint8_t* preLevelBytes,
    size_t preLevelLen,
    const uint8_t* tableBytes,
    size_t tableLen,
    EpochCancelToken* cancelToken) noexcept {
    if (!src || !dst || width <= 0 || height <= 0 || srcStride < width * 4 || dstStride < width * 4) {
        return FILTER_ERR_INVALID_ARG;
    }

    if (mode == manga_filter::MODE_IDENTITY) {
        PrecomputedColorLut identityLut{};
        identityLut.mode = manga_filter::MODE_IDENTITY;
        return manga_filter::applyColorLut(
            src,
            dst,
            width,
            height,
            srcStride,
            dstStride,
            identityLut,
            cancelToken && cancelToken->enabled() ? EpochCancelToken::isCancelled : nullptr,
            cancelToken ? cancelToken->context() : nullptr);
    }

    if (mode == manga_filter::MODE_1D_LUT) {
        if (!tableBytes || tableLen < kLut1dByteSize) {
            return FILTER_ERR_INVALID_ARG;
        }
        const uint8_t* lutR = tableBytes;
        const uint8_t* lutG = tableBytes + 256u;
        const uint8_t* lutB = tableBytes + 512u;

        for (int32_t y = 0; y < height; ++y) {
            if ((y & kCancelRowMask) == 0 && cancelToken && cancelToken->cancelled()) {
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
                    const float invA255 = 255.0f / aF;
                    const float r255 = sampleLut1dLinear(lutR, static_cast<float>(minVal(sp[0], a)) * invA255);
                    const float g255 = sampleLut1dLinear(lutG, static_cast<float>(minVal(sp[1], a)) * invA255);
                    const float b255 = sampleLut1dLinear(lutB, static_cast<float>(minVal(sp[2], a)) * invA255);
                    const float premulScale = aF * (1.0f / 255.0f);
                    dp[0] = minVal(roundClampU8F(r255 * premulScale), a);
                    dp[1] = minVal(roundClampU8F(g255 * premulScale), a);
                    dp[2] = minVal(roundClampU8F(b255 * premulScale), a);
                    dp[3] = a;
                }
            }
        }
        return FILTER_OK;
    }

    if (mode == manga_filter::MODE_3D_TETRA) {
        if (!preLevelBytes || preLevelLen < kPreLevelByteSize || !tableBytes || tableLen < kLut3dByteSize) {
            return FILTER_ERR_INVALID_ARG;
        }
        float preLevelAligned[256];
        memcpy(preLevelAligned, preLevelBytes, kPreLevelByteSize);

        // Byte array backing may not be 4-byte aligned on all runtimes; copy only if misaligned.
        manga_filter::UniqueBuf<float> alignedFallback;
        const float* lut3d = nullptr;
        if ((reinterpret_cast<uintptr_t>(tableBytes) & (alignof(float) - 1u)) == 0u) {
            lut3d = reinterpret_cast<const float*>(tableBytes);
        } else {
            if (!alignedFallback.alloc(kColorLut3dFloatCount)) {
                return FILTER_ERR_OOM;
            }
            memcpy(alignedFallback.data(), tableBytes, kLut3dByteSize);
            lut3d = alignedFallback.data();
        }

        for (int32_t y = 0; y < height; ++y) {
            if ((y & kCancelRowMask) == 0 && cancelToken && cancelToken->cancelled()) {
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
                    sampleTetra3dAligned(
                        lut3d,
                        preLevelAligned[sp[0]],
                        preLevelAligned[sp[1]],
                        preLevelAligned[sp[2]],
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
                    const float invA255 = 255.0f / aF;
                    const float fr = samplePreLevelLinear(preLevelAligned, static_cast<float>(minVal(sp[0], a)) * invA255);
                    const float fg = samplePreLevelLinear(preLevelAligned, static_cast<float>(minVal(sp[1], a)) * invA255);
                    const float fb = samplePreLevelLinear(preLevelAligned, static_cast<float>(minVal(sp[2], a)) * invA255);
                    float r255 = 0.0f;
                    float g255 = 0.0f;
                    float b255 = 0.0f;
                    sampleTetra3dAligned(lut3d, fr, fg, fb, &r255, &g255, &b255);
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

} // namespace

extern "C" JNIEXPORT jboolean JNICALL
Java_io_github_xjogger_fakekomga115_reader_viewer_PageResampler_resizeNative(
        JNIEnv* env, jobject, jobject input, jobject output, jint filter, jdouble top, jdouble bottom) {
    if (!env || !input || !output) return JNI_FALSE;
    if (env->IsSameObject(input, output) == JNI_TRUE) return JNI_FALSE;
    if (!isfinite(top) || !isfinite(bottom)) return JNI_FALSE;
    LockedBitmap source(env, input);
    if (!source) return JNI_FALSE;
    if (top < 0.0 || bottom <= top || bottom > static_cast<double>(source.height())) return JNI_FALSE;
    LockedBitmap target(env, output);
    if (!target || filter < 0 || filter > 3) return JNI_FALSE;

    STBIR_RESIZE resize;
    // Android ARGB_8888 stores RGBA bytes in memory. Filter premultiplied channels
    // together to preserve coverage at transparent edges and keep opaque pages opaque.
    stbir_resize_init(&resize, source.rawPixels(), source.width(), source.height(), source.stride(),
                      target.rawPixels(), target.width(), target.height(), target.stride(),
                      STBIR_RGBA_PM, STBIR_TYPE_UINT8);
    const bool sameWidth = source.width() == target.width();
    const bool sameRows = top == floor(top) && bottom - top == target.height();
    constexpr stbir_filter filters[] = {
        STBIR_FILTER_MITCHELL, STBIR_FILTER_BOX, STBIR_FILTER_CATMULLROM, STBIR_FILTER_DEFAULT
    };
    stbir_set_filters(&resize, sameWidth ? STBIR_FILTER_POINT_SAMPLE : filters[filter],
                      sameRows ? STBIR_FILTER_POINT_SAMPLE : filters[filter]);
    if (filter == 3) {
        stbir_set_filter_callbacks_new(&resize,
            sameWidth ? nullptr : lanczos3, sameWidth ? nullptr : lanczos3Support, nullptr,
            sameRows ? nullptr : lanczos3, sameRows ? nullptr : lanczos3Support, nullptr);
    }
    if (!stbir_set_input_subrect(&resize, 0.0, top / source.height(), 1.0, bottom / source.height())) {
        return JNI_FALSE;
    }
    if (!stbir_resize_extended(&resize)) return JNI_FALSE;
    // Negative lobes can overshoot at alpha edges. Keep the result valid for Android's
    // premultiplied compositor, with a fast path for opaque sources.
    if (!source.isOpaque()) {
        auto* row = target.pixels();
        for (int32_t y = 0; y < target.height(); ++y, row += target.stride()) {
            for (int32_t x = 0; x < target.width(); ++x) {
                auto* pixel = row + 4 * x;
                for (int c = 0; c < 3; ++c) if (pixel[c] > pixel[3]) pixel[c] = pixel[3];
            }
        }
    }
    return JNI_TRUE;
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_viewer_PageResampler_runSpatialFilterNative(
        JNIEnv* env,
        jobject,
        jobject input,
        jobject output,
        jint interpolation,
        jfloat descreen,
        jboolean dotKeep,
        jboolean sharpenEnabled,
        jfloat sharpenAmount,
        jfloat sharpenRadius,
        jfloat sharpenThreshold,
        jboolean scaleAdaptive,
        jdouble overrideScaleRatio,
        jdouble top,
        jdouble bottom,
        jobject cancelBuf,
        jint jobEpoch) {
    if (!env || !input || !output) return static_cast<jint>(FILTER_ERR_INVALID_ARG);
    if (env->IsSameObject(input, output) == JNI_TRUE) return static_cast<jint>(FILTER_ERR_INVALID_ARG);
    if (interpolation < static_cast<jint>(KERNEL_LANCZOS3) || interpolation > static_cast<jint>(KERNEL_AREA)) {
        return static_cast<jint>(FILTER_ERR_INVALID_ARG);
    }

    LockedBitmap source(env, input);
    if (!source) return static_cast<jint>(FILTER_ERR_INVALID_ARG);
    LockedBitmap target(env, output);
    if (!target) return static_cast<jint>(FILTER_ERR_INVALID_ARG);

    EpochCancelToken cancelToken(env, cancelBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) {
        return static_cast<jint>(FILTER_ERR_CANCELLED);
    }

    SpatialFilterParams params{};
    params.descreen = descreen;
    params.kernel = static_cast<ResizeKernel>(interpolation);
    params.dotKeep = (dotKeep == JNI_TRUE);
    params.subrectTop = top;
    params.subrectBottom = bottom;
    params.sharpenEnabled = (sharpenEnabled == JNI_TRUE);
    params.sharpenAmount = sharpenAmount;
    params.sharpenRadius = sharpenRadius;
    params.sharpenThreshold = sharpenThreshold;
    params.scaleAdaptive = (scaleAdaptive == JNI_TRUE);
    params.overrideScaleRatio = overrideScaleRatio;

    const FilterStatus status = manga_filter::runSpatialFilter(
        source.constPixels(),
        source.width(),
        source.height(),
        source.stride(),
        target.pixels(),
        target.width(),
        target.height(),
        target.stride(),
        params,
        cancelToken.enabled() ? EpochCancelToken::isCancelled : nullptr,
        cancelToken.context());

    return static_cast<jint>(status);
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_viewer_PrecomputedColorLut_buildLutNative(
        JNIEnv* env,
        jclass,
        jboolean levelEnabled,
        jfloat levelBlack,
        jfloat levelWhite,
        jfloat levelCenter,
        jfloat levelMinimum,
        jfloat levelMaximum,
        jboolean hsvEnabled,
        jfloat hsvHue,
        jfloat hsvSaturation,
        jfloat hsvValue,
        jboolean colorSelectEnabled,
        jfloat colorSelectHue,
        jfloat colorSelectRange,
        jfloat colorSelectCurve,
        jboolean monochromeEnabled,
        jfloat monochromeIntensity,
        jint monochromeTintRgb,
        jboolean colorToneEnabled,
        jint colorToneDarkRgb,
        jint colorToneLightRgb,
        jfloat colorToneAmount,
        jfloat colorToneDesaturation,
        jboolean grayscale,
        jboolean invert,
        jbyteArray outPreLevelBytes,
        jbyteArray outTableBytes) {
    if (!env) return static_cast<jint>(FILTER_ERR_INVALID_ARG);

    ColorFilterParams params{};
    params.levelEnabled = (levelEnabled == JNI_TRUE);
    params.levelBlack = levelBlack;
    params.levelWhite = levelWhite;
    params.levelCenter = levelCenter;
    params.levelMinimum = levelMinimum;
    params.levelMaximum = levelMaximum;

    params.hsvEnabled = (hsvEnabled == JNI_TRUE);
    params.hsvHue = hsvHue;
    params.hsvSaturation = hsvSaturation;
    params.hsvValue = hsvValue;

    params.colorSelectEnabled = (colorSelectEnabled == JNI_TRUE);
    params.colorSelectHue = colorSelectHue;
    params.colorSelectRange = colorSelectRange;
    params.colorSelectCurve = colorSelectCurve;

    params.monochromeEnabled = (monochromeEnabled == JNI_TRUE);
    params.monochromeIntensity = monochromeIntensity;
    params.monochromeTintRgb = static_cast<uint32_t>(monochromeTintRgb) & 0xFFFFFFu;

    params.colorToneEnabled = (colorToneEnabled == JNI_TRUE);
    params.colorToneDarkRgb = static_cast<uint32_t>(colorToneDarkRgb) & 0xFFFFFFu;
    params.colorToneLightRgb = static_cast<uint32_t>(colorToneLightRgb) & 0xFFFFFFu;
    params.colorToneAmount = colorToneAmount;
    params.colorToneDesaturation = colorToneDesaturation;

    params.grayscale = (grayscale == JNI_TRUE);
    params.invert = (invert == JNI_TRUE);

    PrecomputedColorLut lut{};
    const FilterStatus status = manga_filter::buildPrecomputedColorLut(params, &lut);
    if (status != FILTER_OK) {
        return static_cast<jint>(status);
    }

    if (lut.mode == manga_filter::MODE_1D_LUT) {
        if (!outTableBytes || static_cast<size_t>(env->GetArrayLength(outTableBytes)) < kLut1dByteSize) {
            return static_cast<jint>(FILTER_ERR_INVALID_ARG);
        }
        env->SetByteArrayRegion(
            outTableBytes, 0, static_cast<jsize>(kLut1dByteSize),
            reinterpret_cast<const jbyte*>(lut.lut1d));
    } else if (lut.mode == manga_filter::MODE_3D_TETRA) {
        if (!outPreLevelBytes ||
            static_cast<size_t>(env->GetArrayLength(outPreLevelBytes)) < kPreLevelByteSize ||
            !outTableBytes ||
            static_cast<size_t>(env->GetArrayLength(outTableBytes)) < kLut3dByteSize ||
            lut.lut3d.size() != kColorLut3dFloatCount) {
            return static_cast<jint>(FILTER_ERR_INVALID_ARG);
        }
        env->SetByteArrayRegion(
            outPreLevelBytes, 0, static_cast<jsize>(kPreLevelByteSize),
            reinterpret_cast<const jbyte*>(lut.preLevel));
        env->SetByteArrayRegion(
            outTableBytes, 0, static_cast<jsize>(kLut3dByteSize),
            reinterpret_cast<const jbyte*>(lut.lut3d.data()));
    }

    return static_cast<jint>(lut.mode);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_io_github_xjogger_fakekomga115_reader_viewer_PrecomputedColorLut_applyColorLutNative(
        JNIEnv* env,
        jclass,
        jobject srcBitmap,
        jobject dstBitmap,
        jint mode,
        jbyteArray preLevelBytes,
        jbyteArray tableBytes,
        jobject cancelBuf,
        jint jobEpoch) {
    if (!env || !srcBitmap || !dstBitmap) return JNI_FALSE;
    if (mode < static_cast<jint>(manga_filter::MODE_IDENTITY) ||
        mode > static_cast<jint>(manga_filter::MODE_3D_TETRA)) {
        return JNI_FALSE;
    }

    EpochCancelToken cancelToken(env, cancelBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) return JNI_FALSE;

    const ColorLutMode lutMode = static_cast<ColorLutMode>(mode);
    ScopedByteArrayRead preLevel(env, preLevelBytes);
    ScopedByteArrayRead table(env, tableBytes);

    const bool inPlace = (env->IsSameObject(srcBitmap, dstBitmap) == JNI_TRUE);
    if (inPlace) {
        LockedBitmap locked(env, srcBitmap);
        if (!locked) return JNI_FALSE;
        const FilterStatus st = applySerializedColorLut(
            locked.constPixels(),
            locked.pixels(),
            locked.width(),
            locked.height(),
            locked.stride(),
            locked.stride(),
            lutMode,
            preLevel.bytes(),
            preLevel.size(),
            table.bytes(),
            table.size(),
            &cancelToken);
        return st == FILTER_OK ? JNI_TRUE : JNI_FALSE;
    }

    LockedBitmap srcLocked(env, srcBitmap);
    if (!srcLocked) return JNI_FALSE;
    LockedBitmap dstLocked(env, dstBitmap);
    if (!dstLocked) return JNI_FALSE;
    if (srcLocked.width() != dstLocked.width() || srcLocked.height() != dstLocked.height()) {
        return JNI_FALSE;
    }

    const FilterStatus st = applySerializedColorLut(
        srcLocked.constPixels(),
        dstLocked.pixels(),
        srcLocked.width(),
        srcLocked.height(),
        srcLocked.stride(),
        dstLocked.stride(),
        lutMode,
        preLevel.bytes(),
        preLevel.size(),
        table.bytes(),
        table.size(),
        &cancelToken);
    return st == FILTER_OK ? JNI_TRUE : JNI_FALSE;
}
