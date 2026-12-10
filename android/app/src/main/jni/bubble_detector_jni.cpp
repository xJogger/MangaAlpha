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
#include "jni_bitmap_util.h"

#include <jni.h>
#include <stdint.h>

namespace {

constexpr int32_t kMaxBubbleCandidates = 200;
constexpr int32_t kFloatsPerBubble = 6;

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
