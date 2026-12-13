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
#include <pthread.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

namespace {

constexpr int32_t kMaxBubbleCandidates = 200;
constexpr int32_t kFloatsPerBubble = 6;
constexpr int32_t kMaskPixels256 = 256 * 256;

pthread_mutex_t gMicroUNetMutex = PTHREAD_MUTEX_INITIALIZER;
int32_t gMicroUNetCancelGen = 0;
BubbleMicroUNetModelC gMicroUNetModel = {nullptr, nullptr, 0u, 0u};
BubbleMicroUNetArenaC gMicroUNetArena = {nullptr, nullptr, nullptr, nullptr, nullptr, 0u};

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
    if (length != static_cast<jsize>(BUBBLE_MABM_FILE_BYTES)) {
        return JNI_FALSE;
    }

    uint8_t* copyBuf = static_cast<uint8_t*>(malloc(BUBBLE_MABM_FILE_BYTES));
    if (!copyBuf) return JNI_FALSE;

    env->GetByteArrayRegion(modelBytes, 0, length, reinterpret_cast<jbyte*>(copyBuf));
    if (env->ExceptionCheck()) {
        free(copyBuf);
        return JNI_FALSE;
    }

    BubbleMicroUNetModelC parsed;
    bubbleMicroUNetModelInit(&parsed);
    const BubbleStatusC st = bubbleMicroUNetModelLoad(&parsed, copyBuf, BUBBLE_MABM_FILE_BYTES);
    free(copyBuf);
    if (st != BUBBLE_STATUS_OK) {
        bubbleMicroUNetModelFree(&parsed);
        return JNI_FALSE;
    }

    pthread_mutex_lock(&gMicroUNetMutex);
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
Java_io_github_xjogger_fakekomga115_reader_bubble_BubbleDetectorNative_predictBubbleMask256Native(
    JNIEnv* env,
    jobject /* thiz */,
    jobject roiBitmap256,
    jfloat tapX256,
    jfloat tapY256,
    jboolean invertLuma,
    jboolean allowModel,
    jint validX0,
    jint validY0,
    jint validX1,
    jint validY1,
    jobject epochDirectBuf,
    jint jobEpoch,
    jfloatArray outMask256,
    jintArray outBounds6) {
    // Returns: 1 = MicroUNet v2 succeeded, 2 = classic CV fallback succeeded, 0 = rejected/cancelled/failed.
    if (!env || !roiBitmap256 || !outMask256 || !outBounds6) return 0;
    if (env->GetArrayLength(outMask256) < kMaskPixels256 || env->GetArrayLength(outBounds6) < 6) {
        return 0;
    }

    const int32_t vx0 = (validX0 < 0) ? 0 : (validX0 > 256 ? 256 : static_cast<int32_t>(validX0));
    const int32_t vy0 = (validY0 < 0) ? 0 : (validY0 > 256 ? 256 : static_cast<int32_t>(validY0));
    const int32_t vx1 = (validX1 < vx0) ? vx0 : (validX1 > 256 ? 256 : static_cast<int32_t>(validX1));
    const int32_t vy1 = (validY1 < vy0) ? vy0 : (validY1 > 256 ? 256 : static_cast<int32_t>(validY1));
    if (vx1 <= vx0 || vy1 <= vy0) {
        return 0;
    }

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) return 0;

    manga_jni::LockedBitmap locked(env, roiBitmap256);
    if (!locked || locked.width() != 256 || locked.height() != 256) {
        return 0;
    }

    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;
    const uint8_t inv = (invertLuma == JNI_TRUE) ? 1u : 0u;

    // Snapshot tightly packed 256x256 RGBA guide pixels while bitmap is locked, then unlock
    // immediately before heavy inference so UI/GC never blocks on bitmap pixel locks.
    constexpr int32_t kPackedStride = 256 * 4;
    uint8_t* guideRgba = static_cast<uint8_t*>(malloc(static_cast<size_t>(kPackedStride) * 256u));
    float* probOut = static_cast<float*>(malloc(static_cast<size_t>(kMaskPixels256) * sizeof(float)));
    if (!guideRgba || !probOut) {
        locked.unlock();
        free(guideRgba);
        free(probOut);
        return 0;
    }
    for (int32_t y = 0; y < 256; ++y) {
        memcpy(
            guideRgba + static_cast<size_t>(y) * static_cast<size_t>(kPackedStride),
            locked.constPixels() + static_cast<size_t>(y) * static_cast<size_t>(locked.stride()),
            static_cast<size_t>(kPackedStride));
    }
    locked.unlock();

    jint modeUsed = 0;
    BubbleStatusC st = BUBBLE_STATUS_NOT_FOUND;

    // Sample global cancel generation BEFORE acquiring gMicroUNetMutex so a concurrent main-thread
    // releaseMicroUNetArenaNative() bump aborts this worker in < 1ms even if the worker wins the
    // mutex race (eliminates main-thread onTrimMemory / onPageChanged blocking window, 3A-P2-2).
    const int32_t expectedCancelGen = __atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE);

    bool tryModel = (allowModel == JNI_TRUE);
    if (tryModel) {
        pthread_mutex_lock(&gMicroUNetMutex);
        tryModel = (gMicroUNetModel.loaded != 0u);
        pthread_mutex_unlock(&gMicroUNetMutex);
    }

    if (__atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) != expectedCancelGen) {
        free(guideRgba);
        free(probOut);
        return 0;
    }

    if (tryModel) {
        float* input4 = static_cast<float*>(malloc(4u * static_cast<size_t>(kMaskPixels256) * sizeof(float)));
        if (input4) {
            st = bubbleBuildMicroUNetInputRgba256(
                guideRgba,
                kPackedStride,
                tapX256,
                tapY256,
                inv,
                input4);

            if (st == BUBBLE_STATUS_OK &&
                !cancelToken.cancelled() &&
                __atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) == expectedCancelGen) {
                pthread_mutex_lock(&gMicroUNetMutex);
                if (__atomic_load_n(&gMicroUNetCancelGen, __ATOMIC_ACQUIRE) != expectedCancelGen) {
                    st = BUBBLE_STATUS_CANCELED;
                } else if (gMicroUNetModel.loaded != 0u) {
                    st = bubbleMicroUNetForward(
                        &gMicroUNetModel,
                        &gMicroUNetArena,
                        input4,
                        probOut,
                        cancelFn,
                        cancelToken.context(),
                        &gMicroUNetCancelGen,
                        expectedCancelGen);
                    if (st == BUBBLE_STATUS_OK) {
                        modeUsed = 1;
                    }
                } else {
                    st = BUBBLE_STATUS_NOT_FOUND;
                }
                pthread_mutex_unlock(&gMicroUNetMutex);
            } else if (st == BUBBLE_STATUS_OK) {
                st = BUBBLE_STATUS_CANCELED;
            }
            free(input4);
        } else {
            free(guideRgba);
            free(probOut);
            return 0;
        }
    }

    if (modeUsed == 1 && (vx0 > 0 || vy0 > 0 || vx1 < 256 || vy1 < 256)) {
        // Hard-zero U-Net probability outside physical page valid bounds BEFORE Stage-3.
        for (int32_t y = 0; y < 256; ++y) {
            float* row = probOut + static_cast<size_t>(y) * 256u;
            if (y < vy0 || y >= vy1) {
                for (int32_t x = 0; x < 256; ++x) row[x] = 0.0f;
            } else {
                for (int32_t x = 0; x < vx0; ++x) row[x] = 0.0f;
                for (int32_t x = vx1; x < 256; ++x) row[x] = 0.0f;
            }
        }
    }

    if (modeUsed == 0) {
        if (cancelToken.cancelled() || st == BUBBLE_STATUS_CANCELED) {
            free(guideRgba);
            free(probOut);
            return 0;
        }
        st = predictClassicBubbleMask256Clipped(
            guideRgba,
            kPackedStride,
            tapX256,
            tapY256,
            inv,
            vx0,
            vy0,
            vx1,
            vy1,
            probOut,
            cancelFn,
            cancelToken.context());
        if (st == BUBBLE_STATUS_OK && !cancelToken.cancelled()) {
            modeUsed = 2;
        }
    }

    if (modeUsed == 0 || cancelToken.cancelled()) {
        free(guideRgba);
        free(probOut);
        return 0;
    }

    BubbleMaskBoundsC bounds{};
    const BubbleStatusC boundsSt = extractTightBubbleBoundsWithBarrier256Clipped(
        probOut,
        guideRgba,
        kPackedStride,
        inv,
        2u,
        tapX256,
        tapY256,
        0.45f,
        3,
        1u,
        vx0,
        vy0,
        vx1,
        vy1,
        &bounds);
    free(guideRgba);
    if (boundsSt != BUBBLE_STATUS_OK) {
        free(probOut);
        return 0;
    }

    env->SetFloatArrayRegion(outMask256, 0, kMaskPixels256, probOut);
    free(probOut);
    if (env->ExceptionCheck()) {
        return 0;
    }

    const jint packedBounds[6] = {
        bounds.minX,
        bounds.minY,
        bounds.maxX,
        bounds.maxY,
        bounds.area,
        static_cast<jint>(bounds.isDarkBubble),
    };
    env->SetIntArrayRegion(outBounds6, 0, 6, packedBounds);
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
    jfloatArray mask256,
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
    if (!env || !guideUncoloredBitmap || !foregroundBitmap || !mask256) {
        return JNI_FALSE;
    }
    if (env->GetArrayLength(mask256) < kMaskPixels256) {
        return JNI_FALSE;
    }

    manga_jni::EpochCancelToken cancelToken(env, epochDirectBuf, static_cast<int32_t>(jobEpoch));
    if (cancelToken.cancelled()) return JNI_FALSE;

    float* maskCopy = static_cast<float*>(malloc(static_cast<size_t>(kMaskPixels256) * sizeof(float)));
    if (!maskCopy) return JNI_FALSE;
    env->GetFloatArrayRegion(mask256, 0, kMaskPixels256, maskCopy);
    if (env->ExceptionCheck()) {
        free(maskCopy);
        return JNI_FALSE;
    }

    manga_jni::LockedBitmap guideLocked(env, guideUncoloredBitmap);
    manga_jni::LockedBitmap fgLocked(env, foregroundBitmap);
    if (!guideLocked || !fgLocked ||
        guideLocked.width() != fgLocked.width() ||
        guideLocked.height() != fgLocked.height()) {
        free(maskCopy);
        return JNI_FALSE;
    }

    const bool hasShadowTarget = (einkMode != JNI_TRUE) && (shadowBitmapOrNull != nullptr);
    manga_jni::LockedBitmap shadowLocked(env, hasShadowTarget ? shadowBitmapOrNull : nullptr);
    if (hasShadowTarget &&
        (!shadowLocked || shadowLocked.width() != fgLocked.width() || shadowLocked.height() != fgLocked.height())) {
        free(maskCopy);
        return JNI_FALSE;
    }

    const BubbleCancelFn cancelFn =
        cancelToken.enabled() ? &manga_jni::EpochCancelToken::isCancelled : nullptr;

    const BubbleStatusC st = applyGuidedStickerCutoutRgbaClipped(
        guideLocked.constPixels(),
        guideLocked.stride(),
        fgLocked.pixels(),
        fgLocked.stride(),
        hasShadowTarget ? shadowLocked.pixels() : nullptr,
        hasShadowTarget ? shadowLocked.stride() : 0,
        fgLocked.width(),
        fgLocked.height(),
        maskCopy,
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
    free(maskCopy);

    if (st != BUBBLE_STATUS_OK || cancelToken.cancelled()) {
        return JNI_FALSE;
    }
    return JNI_TRUE;
}
