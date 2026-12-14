/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// Zero-STL JNI bridge for MangaAlpha's C++17 comic speech-bubble detector core.
// Built into libmangaresample.so with APP_STL := none, -fno-exceptions, -fno-rtti.

#include "bubble_detector_core.h"
#include "bubble_micro_unet_core.h"
#include "jni_bitmap_util.h"

#include <jni.h>
#include <math.h>
#include <pthread.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

namespace {

constexpr int32_t kMaxBubbleCandidates = 200;
constexpr int32_t kFloatsPerBubble = 6;
constexpr jsize kMinMabmFileBytes = 64;
constexpr jsize kMaxMabmFileBytes = 16 * 1024 * 1024;

pthread_mutex_t gMicroUNetMutex = PTHREAD_MUTEX_INITIALIZER;
int32_t gMicroUNetCancelGen = 0;
BubbleMicroUNetModelC gMicroUNetModel{};
BubbleMicroUNetArenaC gMicroUNetArena{};

jfloatArray packCandidatesToJFloatArray(
    JNIEnv* env,
    const BubbleCandidateC* candidates,
    int32_t count) noexcept {
    if (!env || count < 0) return nullptr;
    if (count > kMaxBubbleCandidates) {
        count = kMaxBubbleCandidates;
    }

    const jsize length = static_cast<jsize>(count * kFloatsPerBubble);
    jfloatArray result = env->NewFloatArray(length);
    if (!result || env->ExceptionCheck()) {
        return nullptr;
    }
    if (count == 0 || !candidates) {
        return result;
    }

    jfloat packed[kMaxBubbleCandidates * kFloatsPerBubble];
    for (int32_t i = 0; i < count; ++i) {
        const BubbleCandidateC& c = candidates[i];
        const int32_t base = i * kFloatsPerBubble;
        packed[base + 0] = c.x;
        packed[base + 1] = c.y;
        packed[base + 2] = c.w;
        packed[base + 3] = c.h;
        packed[base + 4] = c.score;
        packed[base + 5] = static_cast<jfloat>(c.kind);
    }

    env->SetFloatArrayRegion(result, 0, length, packed);
    if (env->ExceptionCheck()) {
        return nullptr;
    }
    return result;
}

uint8_t sanitizeReadingDirection(jint readingDirection) noexcept {
    switch (readingDirection) {
        case BUBBLE_DIR_LTR:
            return BUBBLE_DIR_LTR;
        case BUBBLE_DIR_VERTICAL:
            return BUBBLE_DIR_VERTICAL;
        case BUBBLE_DIR_RTL:
        default:
            return BUBBLE_DIR_RTL;
    }
}

inline bool isSupportedGridSizeJni(int32_t size) noexcept {
    return size == 256 || size == 320 || size == 384;
}

inline bool hasOnlyFiniteFloatsJni(const float* buf, size_t n) noexcept {
    if (!buf) return false;
    for (size_t i = 0u; i < n; ++i) {
        if (!isfinite(buf[i])) return false;
    }
    return true;
}

inline int32_t clampI32Jni(int32_t v, int32_t lo, int32_t hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}

inline float clampFJni(float v, float lo, float hi) noexcept {
    if (!(v >= lo)) return lo;
    if (v > hi) return hi;
    return v;
}

inline uint8_t roundClampU8Jni(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 255.0f) return 255u;
    return static_cast<uint8_t>(floorf(v + 0.5f));
}

// Bilinearly downsamples a tightly packed srcSize x srcSize premultiplied RGBA buffer
// (srcSize in {320, 384}) to 256 x 256 for classic CV fallback without stride skew.
static void downsampleSquareRgbaTo256(
    const uint8_t* src,
    int32_t srcSize,
    uint8_t* dst256) noexcept {
    const float scale = static_cast<float>(srcSize) / 256.0f;
    const float maxCoord = static_cast<float>(srcSize - 1);
    const size_t srcStride = static_cast<size_t>(srcSize) * 4u;
    const size_t dstStride = 256u * 4u;

    int32_t x0Tab[256];
    int32_t x1Tab[256];
    float wxTab[256];
    for (int32_t dx = 0; dx < 256; ++dx) {
        const float sx = clampFJni((static_cast<float>(dx) + 0.5f) * scale - 0.5f, 0.0f, maxCoord);
        const int32_t x0 = static_cast<int32_t>(floorf(sx));
        const int32_t x1 = (x0 + 1 < srcSize) ? (x0 + 1) : (srcSize - 1);
        x0Tab[dx] = x0;
        x1Tab[dx] = x1;
        wxTab[dx] = sx - static_cast<float>(x0);
    }

    for (int32_t dy = 0; dy < 256; ++dy) {
        const float sy = clampFJni((static_cast<float>(dy) + 0.5f) * scale - 0.5f, 0.0f, maxCoord);
        const int32_t y0 = static_cast<int32_t>(floorf(sy));
        const int32_t y1 = (y0 + 1 < srcSize) ? (y0 + 1) : (srcSize - 1);
        const float wy = sy - static_cast<float>(y0);
        const float invWy = 1.0f - wy;

        const uint8_t* row0 = src + static_cast<size_t>(y0) * srcStride;
        const uint8_t* row1 = src + static_cast<size_t>(y1) * srcStride;
        uint8_t* outRow = dst256 + static_cast<size_t>(dy) * dstStride;

        for (int32_t dx = 0; dx < 256; ++dx) {
            const size_t o0 = static_cast<size_t>(x0Tab[dx]) * 4u;
            const size_t o1 = static_cast<size_t>(x1Tab[dx]) * 4u;
            const float wx = wxTab[dx];
            const float invWx = 1.0f - wx;
            uint8_t* dstPx = outRow + static_cast<size_t>(dx) * 4u;

            float ch[4];
            for (int c = 0; c < 4; ++c) {
                const float top = static_cast<float>(row0[o0 + c]) * invWx +
                                  static_cast<float>(row0[o1 + c]) * wx;
                const float bot = static_cast<float>(row1[o0 + c]) * invWx +
                                  static_cast<float>(row1[o1 + c]) * wx;
                ch[c] = top * invWy + bot * wy;
            }
            const uint8_t a = roundClampU8Jni(ch[3]);
            uint8_t r = roundClampU8Jni(ch[0]);
            uint8_t g = roundClampU8Jni(ch[1]);
            uint8_t b = roundClampU8Jni(ch[2]);
            if (r > a) r = a;
            if (g > a) g = a;
            if (b > a) b = a;
            dstPx[0] = r;
            dstPx[1] = g;
            dstPx[2] = b;
            dstPx[3] = a;
        }
    }
}

}  // namespace

extern "C" JNIEXPORT jfloatArray JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_detectBitmapNative(
    JNIEnv* env,
    jobject /* thiz */,
    jobject bitmap,
    jfloat srcLogicalW,
    jfloat srcLogicalH,
    jint roiX,
    jint roiY,
    jint roiW,
    jint roiH,
    jint maxWorkingSide,
    jint readingDirection,
    jboolean invertLuma,
    jobject epochDirectBuf,
    jint jobEpoch) {
    if (!env || !bitmap) return nullptr;

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) {
        return nullptr;
    }

    manga_jni::LockedBitmap locked(env, bitmap);
    if (!locked) {
        return nullptr;
    }

    BubbleDetectConfigC cfg = bubbleDetectConfigDefault();
    cfg.maxWorkingSide = static_cast<int32_t>(maxWorkingSide);
    cfg.maxCandidates = kMaxBubbleCandidates;
    cfg.readingDirection = sanitizeReadingDirection(readingDirection);
    cfg.invertLuma = (invertLuma == JNI_TRUE) ? 1u : 0u;
    cfg.roiX = static_cast<int32_t>(roiX);
    cfg.roiY = static_cast<int32_t>(roiY);
    cfg.roiW = static_cast<int32_t>(roiW);
    cfg.roiH = static_cast<int32_t>(roiH);

    BubbleCandidateC candidates[kMaxBubbleCandidates];
    int32_t outCount = 0;

    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;
    const BubbleStatusC status = detectBubblesRgba(
        locked.constPixels(),
        locked.width(),
        locked.height(),
        locked.stride(),
        srcLogicalW,
        srcLogicalH,
        &cfg,
        candidates,
        kMaxBubbleCandidates,
        &outCount,
        cancelFn,
        cancelToken.context());

    locked.unlock();

    if (status != BUBBLE_STATUS_OK || cancelToken.cancelled()) {
        return nullptr;
    }
    return packCandidatesToJFloatArray(env, candidates, outCount);
}

extern "C" JNIEXPORT jfloatArray JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_detectLocalNative(
    JNIEnv* env,
    jobject /* thiz */,
    jobject bitmap,
    jfloat srcLogicalW,
    jfloat srcLogicalH,
    jfloat tapX,
    jfloat tapY,
    jint maxWorkingSide,
    jboolean invertLuma,
    jobject epochDirectBuf,
    jint jobEpoch) {
    if (!env || !bitmap) return nullptr;

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) {
        return nullptr;
    }

    manga_jni::LockedBitmap locked(env, bitmap);
    if (!locked) {
        return nullptr;
    }

    BubbleLocalConfigC cfg = bubbleLocalConfigDefault();
    cfg.maxWorkingSide = static_cast<int32_t>(maxWorkingSide);
    cfg.allowFallback = 0u;
    cfg.invertLuma = (invertLuma == JNI_TRUE) ? 1u : 0u;

    BubbleCandidateC candidate{};
    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;
    const BubbleStatusC status = detectLocalBubbleRgba(
        locked.constPixels(),
        locked.width(),
        locked.height(),
        locked.stride(),
        srcLogicalW,
        srcLogicalH,
        tapX,
        tapY,
        &cfg,
        &candidate,
        cancelFn,
        cancelToken.context());

    locked.unlock();

    if (cancelToken.cancelled()) {
        return nullptr;
    }
    if (status == BUBBLE_STATUS_NOT_FOUND) {
        return packCandidatesToJFloatArray(env, nullptr, 0);
    }
    if (status != BUBBLE_STATUS_OK) {
        return nullptr;
    }
    return packCandidatesToJFloatArray(env, &candidate, 1);
}

extern "C" JNIEXPORT jboolean JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_loadMicroUNetNative(
    JNIEnv* env,
    jobject /* thiz */,
    jbyteArray modelBytes) {
    if (!env || !modelBytes) return JNI_FALSE;
    const jsize length = env->GetArrayLength(modelBytes);
    if (length < kMinMabmFileBytes || length > kMaxMabmFileBytes) {
        return JNI_FALSE;
    }

    const size_t byteCount = static_cast<size_t>(length);
    uint8_t* copyBuf = static_cast<uint8_t*>(malloc(byteCount));
    if (!copyBuf) return JNI_FALSE;

    env->GetByteArrayRegion(modelBytes, 0, length, reinterpret_cast<jbyte*>(copyBuf));
    if (env->ExceptionCheck()) {
        free(copyBuf);
        return JNI_FALSE;
    }

    BubbleMicroUNetModelC parsed;
    bubbleMicroUNetModelInit(&parsed);
    const BubbleStatusC st = bubbleMicroUNetModelLoad(&parsed, copyBuf, byteCount);
    free(copyBuf);
    if (st != BUBBLE_STATUS_OK) {
        bubbleMicroUNetModelFree(&parsed);
        return JNI_FALSE;
    }

    pthread_mutex_lock(&gMicroUNetMutex);
    bubbleMicroUNetArenaFree(&gMicroUNetArena);
    bubbleMicroUNetModelFree(&gMicroUNetModel);
    gMicroUNetModel = parsed;
    pthread_mutex_unlock(&gMicroUNetMutex);
    return JNI_TRUE;
}

extern "C" JNIEXPORT jboolean JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_isMicroUNetLoadedNative(
    JNIEnv* /* env */,
    jobject /* thiz */) {
    pthread_mutex_lock(&gMicroUNetMutex);
    const jboolean loaded = (gMicroUNetModel.loaded != 0u) ? JNI_TRUE : JNI_FALSE;
    pthread_mutex_unlock(&gMicroUNetMutex);
    return loaded;
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_getMicroUNetInputSizeNative(
    JNIEnv* /* env */,
    jobject /* thiz */) {
    pthread_mutex_lock(&gMicroUNetMutex);
    const jint size = (gMicroUNetModel.loaded != 0u) ? static_cast<jint>(gMicroUNetModel.inputSize) : 0;
    pthread_mutex_unlock(&gMicroUNetMutex);
    return size;
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_getMicroUNetOutChannelsNative(
    JNIEnv* /* env */,
    jobject /* thiz */) {
    pthread_mutex_lock(&gMicroUNetMutex);
    const jint outCh = (gMicroUNetModel.loaded != 0u) ? static_cast<jint>(gMicroUNetModel.outChannels) : 0;
    pthread_mutex_unlock(&gMicroUNetMutex);
    return outCh;
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_getMicroUNetInChannelsNative(
    JNIEnv* /* env */,
    jobject /* thiz */) {
    pthread_mutex_lock(&gMicroUNetMutex);
    const jint inCh = (gMicroUNetModel.loaded != 0u) ? static_cast<jint>(gMicroUNetModel.inChannels) : 0;
    pthread_mutex_unlock(&gMicroUNetMutex);
    return inCh;
}

extern "C" JNIEXPORT void JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_releaseMicroUNetArenaNative(
    JNIEnv* /* env */,
    jobject /* thiz */) {
    // Atomically bump global cancel generation FIRST to abort any in-flight forward pass (< 1ms)
    // before acquiring gMicroUNetMutex and freeing all arena heap memory back to 0 B (Rev44-P2-4).
    __atomic_add_fetch(&gMicroUNetCancelGen, 1, __ATOMIC_ACQ_REL);
    pthread_mutex_lock(&gMicroUNetMutex);
    bubbleMicroUNetArenaFree(&gMicroUNetArena);
    pthread_mutex_unlock(&gMicroUNetMutex);
}

extern "C" JNIEXPORT jint JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_predictBubbleMaskNative(
    JNIEnv* env,
    jobject /* thiz */,
    jobject roiBitmap,
    jfloat tapX,
    jfloat tapY,
    jboolean invertLuma,
    jboolean allowModel,
    jint validX0,
    jint validY0,
    jint validX1,
    jint validY1,
    jobject epochDirectBuf,
    jint jobEpoch,
    jfloatArray outMask,
    jfloatArray outRimMaskOrNull,
    jintArray outBounds7) {
    // Returns: 1 = MicroUNet v2/v3/v4 succeeded, 2 = classic CV fallback succeeded, 0 = rejected/cancelled/failed.
    if (!env || !roiBitmap || !outMask || !outBounds7) return 0;
    const jsize boundsLen = env->GetArrayLength(outBounds7);
    if (boundsLen < 6) {
        return 0;
    }

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) return 0;

    manga_jni::LockedBitmap locked(env, roiBitmap);
    if (!locked) {
        return 0;
    }
    const int32_t gridSize = locked.width();
    if (gridSize != locked.height() || !isSupportedGridSizeJni(gridSize)) {
        return 0;
    }
    const int32_t maskPixels = gridSize * gridSize;
    if (env->GetArrayLength(outMask) < maskPixels) {
        return 0;
    }
    if (outRimMaskOrNull != nullptr && env->GetArrayLength(outRimMaskOrNull) < maskPixels) {
        return 0;
    }

    const int32_t vx0 = clampI32Jni(static_cast<int32_t>(validX0), 0, gridSize);
    const int32_t vy0 = clampI32Jni(static_cast<int32_t>(validY0), 0, gridSize);
    const int32_t vx1 = clampI32Jni(static_cast<int32_t>(validX1), vx0, gridSize);
    const int32_t vy1 = clampI32Jni(static_cast<int32_t>(validY1), vy0, gridSize);
    if (vx1 <= vx0 || vy1 <= vy0) {
        return 0;
    }

    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;
    const uint8_t inv = (invertLuma == JNI_TRUE) ? 1u : 0u;

    // Snapshot tightly packed SxS RGBA guide pixels while bitmap is locked, then unlock
    // immediately before heavy inference so UI/GC never blocks on bitmap pixel locks.
    const int32_t packedStride = gridSize * 4;
    uint8_t* guideRgba = static_cast<uint8_t*>(malloc(static_cast<size_t>(packedStride) * static_cast<size_t>(gridSize)));
    float* probOut = static_cast<float*>(malloc(static_cast<size_t>(maskPixels) * sizeof(float)));
    if (!guideRgba || !probOut) {
        locked.unlock();
        free(guideRgba);
        free(probOut);
        return 0;
    }
    for (int32_t y = 0; y < gridSize; ++y) {
        memcpy(
            guideRgba + static_cast<size_t>(y) * static_cast<size_t>(packedStride),
            locked.constPixels() + static_cast<size_t>(y) * static_cast<size_t>(locked.stride()),
            static_cast<size_t>(packedStride));
    }
    locked.unlock();

    jint modeUsed = 0;
    BubbleStatusC st = BUBBLE_STATUS_NOT_FOUND;
    float* probRim = nullptr;
    float* probNeck = nullptr;
    bool hasRim = false;
    bool hasNeck = false;

    // Sample global cancel generation BEFORE acquiring gMicroUNetMutex so a concurrent main-thread
    // releaseMicroUNetArenaNative() bump aborts this worker in < 1ms even if the worker wins the
    // mutex race (eliminates main-thread onTrimMemory / onPageChanged blocking window, 3A-P2-2).
    const int32_t expectedCancelGen = __atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE);

    bool tryModel = (allowModel == JNI_TRUE);
    int32_t modelInChannels = 4;
    int32_t modelOutChannels = 0;
    if (tryModel) {
        pthread_mutex_lock(&gMicroUNetMutex);
        if (gMicroUNetModel.loaded != 0u && gMicroUNetModel.inputSize == static_cast<uint32_t>(gridSize)) {
            modelInChannels = (gMicroUNetModel.inChannels == 0u) ? 4 : static_cast<int32_t>(gMicroUNetModel.inChannels);
            modelOutChannels = static_cast<int32_t>(gMicroUNetModel.outChannels);
        } else {
            tryModel = false;
        }
        pthread_mutex_unlock(&gMicroUNetMutex);
    }

    if (__atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) != expectedCancelGen) {
        free(guideRgba);
        free(probOut);
        return 0;
    }

    if (tryModel && (modelInChannels == 4 || modelInChannels == 5)) {
        float* inputBuf = static_cast<float*>(
            malloc(static_cast<size_t>(modelInChannels) * static_cast<size_t>(maskPixels) * sizeof(float)));
        if (modelOutChannels >= 2) {
            probRim = static_cast<float*>(malloc(static_cast<size_t>(maskPixels) * sizeof(float)));
        }
        if (modelOutChannels >= 3) {
            probNeck = static_cast<float*>(malloc(static_cast<size_t>(maskPixels) * sizeof(float)));
        }
        const bool allocOk = (inputBuf != nullptr) &&
                             (modelOutChannels < 2 || probRim != nullptr) &&
                             (modelOutChannels < 3 || probNeck != nullptr);
        if (allocOk) {
            st = bubbleBuildMicroUNetInputRgbaV4(
                guideRgba,
                packedStride,
                gridSize,
                modelInChannels,
                tapX,
                tapY,
                inv,
                inputBuf);

            if (st == BUBBLE_STATUS_OK &&
                !cancelToken.cancelled() &&
                __atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) == expectedCancelGen) {
                pthread_mutex_lock(&gMicroUNetMutex);
                const int32_t liveInCh =
                    (gMicroUNetModel.inChannels == 0u) ? 4 : static_cast<int32_t>(gMicroUNetModel.inChannels);
                if (__atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) != expectedCancelGen) {
                    st = BUBBLE_STATUS_CANCELED;
                } else if (gMicroUNetModel.loaded != 0u &&
                           gMicroUNetModel.inputSize == static_cast<uint32_t>(gridSize) &&
                           liveInCh == modelInChannels) {
                    const bool runRim = (gMicroUNetModel.outChannels >= 2u && probRim != nullptr);
                    const bool runNeck = (gMicroUNetModel.outChannels >= 3u && probNeck != nullptr);
                    st = bubbleMicroUNetForwardV4(
                        &gMicroUNetModel,
                        &gMicroUNetArena,
                        inputBuf,
                        probOut,
                        runRim ? probRim : nullptr,
                        runNeck ? probNeck : nullptr,
                        cancelFn,
                        cancelToken.context(),
                        &gMicroUNetCancelGen,
                        expectedCancelGen);
                    if (st == BUBBLE_STATUS_OK &&
                        hasOnlyFiniteFloatsJni(probOut, static_cast<size_t>(maskPixels)) &&
                        (!runRim || hasOnlyFiniteFloatsJni(probRim, static_cast<size_t>(maskPixels))) &&
                        (!runNeck || hasOnlyFiniteFloatsJni(probNeck, static_cast<size_t>(maskPixels)))) {
                        modeUsed = 1;
                        hasRim = runRim;
                        hasNeck = runNeck;
                    }
                } else {
                    st = BUBBLE_STATUS_NOT_FOUND;
                }
                pthread_mutex_unlock(&gMicroUNetMutex);
            } else if (st == BUBBLE_STATUS_OK) {
                st = BUBBLE_STATUS_CANCELED;
            }
            free(inputBuf);
        } else {
            free(inputBuf);
            free(probRim);
            free(probNeck);
            free(guideRgba);
            free(probOut);
            return 0;
        }
    }

    if (modeUsed == 1 && (vx0 > 0 || vy0 > 0 || vx1 < gridSize || vy1 < gridSize)) {
        // Hard-zero U-Net sticker, own-rim, and neck-wall probabilities outside physical page valid bounds BEFORE Stage-3.
        for (int32_t y = 0; y < gridSize; ++y) {
            float* row = probOut + static_cast<size_t>(y) * static_cast<size_t>(gridSize);
            float* rimRow = hasRim ? (probRim + static_cast<size_t>(y) * static_cast<size_t>(gridSize)) : nullptr;
            float* neckRow = hasNeck ? (probNeck + static_cast<size_t>(y) * static_cast<size_t>(gridSize)) : nullptr;
            if (y < vy0 || y >= vy1) {
                for (int32_t x = 0; x < gridSize; ++x) {
                    row[x] = 0.0f;
                    if (rimRow) rimRow[x] = 0.0f;
                    if (neckRow) neckRow[x] = 0.0f;
                }
            } else {
                for (int32_t x = 0; x < vx0; ++x) {
                    row[x] = 0.0f;
                    if (rimRow) rimRow[x] = 0.0f;
                    if (neckRow) neckRow[x] = 0.0f;
                }
                for (int32_t x = vx1; x < gridSize; ++x) {
                    row[x] = 0.0f;
                    if (rimRow) rimRow[x] = 0.0f;
                    if (neckRow) neckRow[x] = 0.0f;
                }
            }
        }
    }

    int32_t stage3Size = gridSize;
    const uint8_t* stage3Guide = guideRgba;
    int32_t stage3Stride = packedStride;
    float stage3TapX = tapX;
    float stage3TapY = tapY;
    int32_t s3vx0 = vx0;
    int32_t s3vy0 = vy0;
    int32_t s3vx1 = vx1;
    int32_t s3vy1 = vy1;
    uint8_t* guide256 = nullptr;

    if (modeUsed == 0) {
        if (cancelToken.cancelled() || st == BUBBLE_STATUS_CANCELED) {
            free(probRim);
            free(probNeck);
            free(guideRgba);
            free(probOut);
            return 0;
        }
        if (gridSize != 256) {
            guide256 = static_cast<uint8_t*>(malloc(256u * 256u * 4u));
            if (!guide256) {
                free(probRim);
                free(probNeck);
                free(guideRgba);
                free(probOut);
                return 0;
            }
            downsampleSquareRgbaTo256(guideRgba, gridSize, guide256);
            const float scale256 = 256.0f / static_cast<float>(gridSize);
            stage3TapX = clampFJni(tapX * scale256, 0.0f, 255.0f);
            stage3TapY = clampFJni(tapY * scale256, 0.0f, 255.0f);
            s3vx0 = clampI32Jni(static_cast<int32_t>(floorf(static_cast<float>(vx0) * scale256 + 0.5f)), 0, 256);
            s3vy0 = clampI32Jni(static_cast<int32_t>(floorf(static_cast<float>(vy0) * scale256 + 0.5f)), 0, 256);
            s3vx1 = clampI32Jni(static_cast<int32_t>(floorf(static_cast<float>(vx1) * scale256 + 0.5f)), s3vx0, 256);
            s3vy1 = clampI32Jni(static_cast<int32_t>(floorf(static_cast<float>(vy1) * scale256 + 0.5f)), s3vy0, 256);
            if (s3vx1 <= s3vx0) {
                if (s3vx0 < 256) s3vx1 = s3vx0 + 1;
                else s3vx0 = 255;
            }
            if (s3vy1 <= s3vy0) {
                if (s3vy0 < 256) s3vy1 = s3vy0 + 1;
                else s3vy0 = 255;
            }
            stage3Size = 256;
            stage3Guide = guide256;
            stage3Stride = 256 * 4;
        }
        st = predictClassicBubbleMask256Clipped(
            stage3Guide,
            stage3Stride,
            stage3TapX,
            stage3TapY,
            inv,
            s3vx0,
            s3vy0,
            s3vx1,
            s3vy1,
            probOut,
            cancelFn,
            cancelToken.context());
        if (st == BUBBLE_STATUS_OK && !cancelToken.cancelled()) {
            modeUsed = 2;
            hasRim = false;
            hasNeck = false;
        }
    }

    if (modeUsed == 0 || cancelToken.cancelled()) {
        free(guide256);
        free(probRim);
        free(probNeck);
        free(guideRgba);
        free(probOut);
        return 0;
    }

    const int32_t stage3Margin =
        (stage3Size == 256) ? 3 : static_cast<int32_t>(floorf(3.0f * static_cast<float>(stage3Size) / 256.0f + 0.5f));
    BubbleMaskBoundsC bounds{};
    const BubbleStatusC boundsSt = extractTightBubbleBoundsWithBarrierV4(
        probOut,
        hasRim ? probRim : nullptr,
        hasNeck ? probNeck : nullptr,
        stage3Guide,
        stage3Stride,
        stage3Size,
        inv,
        2u,
        stage3TapX,
        stage3TapY,
        0.45f,
        stage3Margin,
        1u,
        s3vx0,
        s3vy0,
        s3vx1,
        s3vy1,
        probOut,
        hasRim ? probRim : nullptr,
        &bounds);
    free(guide256);
    free(guideRgba);
    free(probNeck);
    if (boundsSt != BUBBLE_STATUS_OK) {
        free(probRim);
        free(probOut);
        return 0;
    }

    const int32_t outPixels = stage3Size * stage3Size;
    env->SetFloatArrayRegion(outMask, 0, outPixels, probOut);
    free(probOut);
    if (env->ExceptionCheck()) {
        free(probRim);
        return 0;
    }

    if (hasRim && outRimMaskOrNull != nullptr) {
        env->SetFloatArrayRegion(outRimMaskOrNull, 0, outPixels, probRim);
        if (env->ExceptionCheck()) {
            free(probRim);
            return 0;
        }
    }
    free(probRim);

    const jint packedBounds[8] = {
        bounds.minX,
        bounds.minY,
        bounds.maxX,
        bounds.maxY,
        bounds.area,
        static_cast<jint>(bounds.isDarkBubble),
        (hasRim && outRimMaskOrNull != nullptr) ? 1 : 0,
        stage3Size,
    };
    const jsize writeBoundsLen = (boundsLen >= 8) ? 8 : ((boundsLen >= 7) ? 7 : 6);
    env->SetIntArrayRegion(outBounds7, 0, writeBoundsLen, packedBounds);
    if (env->ExceptionCheck()) {
        return 0;
    }
    return modeUsed;
}

extern "C" JNIEXPORT jboolean JNICALL
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_applyGuidedStickerCutoutNative(
    JNIEnv* env,
    jobject /* thiz */,
    jobject guideUncoloredBitmap,
    jobject foregroundBitmap,
    jobject shadowBitmapOrNull,
    jfloatArray maskGrid,
    jfloatArray rimMaskOrNull,
    jint gridSize,
    jfloat maskLeft,
    jfloat maskTop,
    jfloat maskRight,
    jfloat maskBottom,
    jint guardMarginPx,
    jint shadowOffsetY,
    jint shadowBlurRadius,
    jint einkMoatRadiusPx,
    jint einkBorderRadiusPx,
    jboolean einkMode,
    jboolean isDarkBubble,
    jint validX0,
    jint validY0,
    jint validX1,
    jint validY1,
    jobject epochDirectBuf,
    jint jobEpoch) {
    if (!env || !guideUncoloredBitmap || !foregroundBitmap || !maskGrid) {
        return JNI_FALSE;
    }
    const int32_t gSize = static_cast<int32_t>(gridSize);
    if (!isSupportedGridSizeJni(gSize)) {
        return JNI_FALSE;
    }
    const int32_t maskPixels = gSize * gSize;
    if (env->GetArrayLength(maskGrid) < maskPixels) {
        return JNI_FALSE;
    }

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) return JNI_FALSE;

    float* maskCopy = static_cast<float*>(malloc(static_cast<size_t>(maskPixels) * sizeof(float)));
    if (!maskCopy) return JNI_FALSE;
    env->GetFloatArrayRegion(maskGrid, 0, maskPixels, maskCopy);
    if (env->ExceptionCheck()) {
        free(maskCopy);
        return JNI_FALSE;
    }

    float* rimCopy = nullptr;
    if (rimMaskOrNull != nullptr && env->GetArrayLength(rimMaskOrNull) >= maskPixels) {
        rimCopy = static_cast<float*>(malloc(static_cast<size_t>(maskPixels) * sizeof(float)));
        if (!rimCopy) {
            free(maskCopy);
            return JNI_FALSE;
        }
        env->GetFloatArrayRegion(rimMaskOrNull, 0, maskPixels, rimCopy);
        if (env->ExceptionCheck()) {
            free(rimCopy);
            free(maskCopy);
            return JNI_FALSE;
        }
    }

    manga_jni::LockedBitmap guideLocked(env, guideUncoloredBitmap);
    manga_jni::LockedBitmap fgLocked(env, foregroundBitmap);
    if (!guideLocked || !fgLocked ||
        guideLocked.width() != fgLocked.width() ||
        guideLocked.height() != fgLocked.height()) {
        free(rimCopy);
        free(maskCopy);
        return JNI_FALSE;
    }

    const bool hasShadowTarget = (einkMode != JNI_TRUE) && (shadowBitmapOrNull != nullptr);
    manga_jni::LockedBitmap shadowLocked(env, hasShadowTarget ? shadowBitmapOrNull : nullptr);
    if (hasShadowTarget &&
        (!shadowLocked || shadowLocked.width() != fgLocked.width() || shadowLocked.height() != fgLocked.height())) {
        free(rimCopy);
        free(maskCopy);
        return JNI_FALSE;
    }

    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;

    const BubbleStatusC st = applyGuidedStickerCutoutRgbaDualClipped(
        guideLocked.constPixels(),
        guideLocked.stride(),
        fgLocked.pixels(),
        fgLocked.stride(),
        hasShadowTarget ? shadowLocked.pixels() : nullptr,
        hasShadowTarget ? shadowLocked.stride() : 0,
        fgLocked.width(),
        fgLocked.height(),
        maskCopy,
        rimCopy,
        gSize,
        maskLeft,
        maskTop,
        maskRight,
        maskBottom,
        static_cast<int32_t>(guardMarginPx),
        static_cast<int32_t>(shadowOffsetY),
        static_cast<int32_t>(shadowBlurRadius),
        static_cast<int32_t>(einkMoatRadiusPx),
        static_cast<int32_t>(einkBorderRadiusPx),
        (einkMode == JNI_TRUE) ? 1u : 0u,
        (isDarkBubble == JNI_TRUE) ? 1u : 0u,
        static_cast<int32_t>(validX0),
        static_cast<int32_t>(validY0),
        static_cast<int32_t>(validX1),
        static_cast<int32_t>(validY1),
        cancelFn,
        cancelToken.context());

    shadowLocked.unlock();
    fgLocked.unlock();
    guideLocked.unlock();
    free(rimCopy);
    free(maskCopy);

    if (st != BUBBLE_STATUS_OK || cancelToken.cancelled()) {
        return JNI_FALSE;
    }
    return JNI_TRUE;
}
