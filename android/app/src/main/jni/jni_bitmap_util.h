#pragma once

// INVARIANT(§6.10, §6.11)
// Zero-STL JNI helpers shared across MangaAlpha native C++17 modules (APP_STL := none).
// Provides RAII AndroidBitmap RGBA_8888 premultiplied locking and lock-free epoch
// cancellation over a direct ByteBuffer, compatible with both `manga_filter::CancelCheckFn`
// and `BubbleCancelFn`.
// Contract:
// - `LockedBitmap` rejects unpremultiplied or overflowing strides and guarantees RAII unlock.
// - Callers holding a `LockedBitmap` across JNI must invoke `unlock()` before blocking on
//   global native mutexes (e.g. `gMicroUNetMutex`) to avoid stalling UI/GC threads.
// - `EpochCancelToken` validates buffer bounds and 4-byte alignment before atomic relaxed reads.

#include <android/bitmap.h>
#include <jni.h>
#include <stdint.h>

namespace manga_jni {

class LockedBitmap {
public:
    LockedBitmap(JNIEnv* env, jobject bitmap) noexcept
        : env_(env), bitmap_(bitmap), info_{}, pixels_(nullptr), locked_(false) {
        if (!env_ || !bitmap_) return;
        if (AndroidBitmap_getInfo(env_, bitmap_, &info_) != ANDROID_BITMAP_RESULT_SUCCESS) {
            return;
        }
        if (info_.format != ANDROID_BITMAP_FORMAT_RGBA_8888) {
            return;
        }
        if ((info_.flags & ANDROID_BITMAP_FLAGS_ALPHA_MASK) == ANDROID_BITMAP_FLAGS_ALPHA_UNPREMUL) {
            return;
        }
        if (info_.width == 0u || info_.height == 0u ||
            info_.width > static_cast<uint32_t>(INT32_MAX / 4) ||
            info_.height > static_cast<uint32_t>(INT32_MAX) ||
            info_.stride < info_.width * 4u ||
            info_.stride > static_cast<uint32_t>(INT32_MAX)) {
            return;
        }
        void* lockedPixels = nullptr;
        if (AndroidBitmap_lockPixels(env_, bitmap_, &lockedPixels) != ANDROID_BITMAP_RESULT_SUCCESS ||
            lockedPixels == nullptr) {
            return;
        }
        pixels_ = lockedPixels;
        locked_ = true;
    }

    ~LockedBitmap() noexcept {
        unlock();
    }

    LockedBitmap(const LockedBitmap&) = delete;
    LockedBitmap& operator=(const LockedBitmap&) = delete;

    LockedBitmap(LockedBitmap&& other) noexcept
        : env_(other.env_),
          bitmap_(other.bitmap_),
          info_(other.info_),
          pixels_(other.pixels_),
          locked_(other.locked_) {
        other.env_ = nullptr;
        other.bitmap_ = nullptr;
        other.pixels_ = nullptr;
        other.locked_ = false;
    }

    LockedBitmap& operator=(LockedBitmap&&) = delete;

    void unlock() noexcept {
        if (locked_ && env_ && bitmap_) {
            AndroidBitmap_unlockPixels(env_, bitmap_);
        }
        locked_ = false;
        pixels_ = nullptr;
    }

    explicit operator bool() const noexcept { return locked_ && pixels_ != nullptr; }

    bool valid() const noexcept { return locked_ && pixels_ != nullptr; }
    const AndroidBitmapInfo& info() const noexcept { return info_; }
    int32_t width() const noexcept { return static_cast<int32_t>(info_.width); }
    int32_t height() const noexcept { return static_cast<int32_t>(info_.height); }
    int32_t stride() const noexcept { return static_cast<int32_t>(info_.stride); }
    bool isOpaque() const noexcept {
        return (info_.flags & ANDROID_BITMAP_FLAGS_ALPHA_MASK) == ANDROID_BITMAP_FLAGS_ALPHA_OPAQUE;
    }

    void* rawPixels() const noexcept { return pixels_; }
    uint8_t* pixels() const noexcept { return static_cast<uint8_t*>(pixels_); }
    const uint8_t* constPixels() const noexcept { return static_cast<const uint8_t*>(pixels_); }

private:
    JNIEnv* env_;
    jobject bitmap_;
    AndroidBitmapInfo info_;
    void* pixels_;
    bool locked_;
};

class EpochCancelToken {
public:
    EpochCancelToken() noexcept : ptr_(nullptr), expectedEpoch_(0) {}

    EpochCancelToken(
        JNIEnv* env,
        jobject directByteBuffer,
        int32_t expectedEpoch,
        int32_t byteOffset = 0) noexcept
        : ptr_(nullptr), expectedEpoch_(expectedEpoch) {
        if (!env || !directByteBuffer || byteOffset < 0) return;
        void* base = env->GetDirectBufferAddress(directByteBuffer);
        const jlong capacity = env->GetDirectBufferCapacity(directByteBuffer);
        if (!base || capacity < static_cast<jlong>(sizeof(int32_t))) return;
        const jlong offset = static_cast<jlong>(byteOffset);
        if (offset > capacity - static_cast<jlong>(sizeof(int32_t))) return;
        const uintptr_t addr = reinterpret_cast<uintptr_t>(base) + static_cast<uintptr_t>(offset);
        if ((addr & (alignof(int32_t) - 1u)) != 0u) return;
        ptr_ = reinterpret_cast<const int32_t*>(addr);
    }

    EpochCancelToken(const int32_t* epochPtr, int32_t expectedEpoch) noexcept
        : ptr_(epochPtr), expectedEpoch_(expectedEpoch) {}

    bool enabled() const noexcept { return ptr_ != nullptr; }
    int32_t expectedEpoch() const noexcept { return expectedEpoch_; }

    bool cancelled() const noexcept {
        if (!ptr_) return false;
        return __atomic_load_n(ptr_, __ATOMIC_RELAXED) != expectedEpoch_;
    }

    // Compatible with both `manga_filter::CancelCheckFn` (`core_arena.h`) and
    // `BubbleCancelFn` (`bubble_detector_core.h`).
    static bool isCancelled(void* ctx) noexcept {
        if (!ctx) return false;
        return static_cast<const EpochCancelToken*>(ctx)->cancelled();
    }

    void* context() noexcept { return ptr_ ? static_cast<void*>(this) : nullptr; }

private:
    const int32_t* ptr_;
    int32_t expectedEpoch_;
};

} // namespace manga_jni
