#pragma once

// Zero-STL, zero-exception, zero-RTTI core RAII arena and numeric primitives
// shared across MangaAlpha native C++17 image filter modules (APP_STL := none).

#include <limits.h>
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

namespace manga_filter {

// Cooperative row-level cancellation callback. Returning true aborts work cleanly.
typedef bool (*CancelCheckFn)(void* ctx);

enum FilterStatus : int32_t {
    FILTER_OK = 0,
    FILTER_ERR_INVALID_ARG = -1,
    FILTER_ERR_OOM = -2,
    FILTER_ERR_CANCELLED = -3,
    FILTER_ERR_UNSUPPORTED = -4,
};

constexpr double kPi = 3.14159265358979323846;
constexpr float kPiF = 3.14159265358979323846f;

inline bool mulOverflowSize(size_t a, size_t b, size_t* out) noexcept {
    if (a == 0 || b == 0) {
        if (out) *out = 0;
        return false;
    }
    if (a > SIZE_MAX / b) {
        return true;
    }
    if (out) *out = a * b;
    return false;
}

inline bool mul3OverflowSize(size_t a, size_t b, size_t c, size_t* out) noexcept {
    size_t ab = 0;
    if (mulOverflowSize(a, b, &ab)) return true;
    return mulOverflowSize(ab, c, out);
}

// Move-only RAII overflow-safe heap buffer for POD / trivial element types.
// Uses C malloc/calloc/free directly to remain 100% compatible with APP_STL := none.
template <typename T>
class UniqueBuf {
public:
    UniqueBuf() noexcept : ptr_(nullptr), count_(0) {}

    ~UniqueBuf() noexcept { reset(); }

    UniqueBuf(const UniqueBuf&) = delete;
    UniqueBuf& operator=(const UniqueBuf&) = delete;

    UniqueBuf(UniqueBuf&& other) noexcept : ptr_(other.ptr_), count_(other.count_) {
        other.ptr_ = nullptr;
        other.count_ = 0;
    }

    UniqueBuf& operator=(UniqueBuf&& other) noexcept {
        if (this != &other) {
            reset();
            ptr_ = other.ptr_;
            count_ = other.count_;
            other.ptr_ = nullptr;
            other.count_ = 0;
        }
        return *this;
    }

    bool alloc(size_t count) noexcept {
        if (count == 0) {
            reset();
            return true;
        }
        size_t bytes = 0;
        if (mulOverflowSize(count, sizeof(T), &bytes)) {
            return false;
        }
        void* raw = malloc(bytes);
        if (!raw) {
            return false;
        }
        reset();
        ptr_ = static_cast<T*>(raw);
        count_ = count;
        return true;
    }

    bool allocZeroed(size_t count) noexcept {
        if (count == 0) {
            reset();
            return true;
        }
        size_t bytes = 0;
        if (mulOverflowSize(count, sizeof(T), &bytes)) {
            return false;
        }
        void* raw = calloc(count, sizeof(T));
        if (!raw) {
            return false;
        }
        reset();
        ptr_ = static_cast<T*>(raw);
        count_ = count;
        return true;
    }

    static UniqueBuf<T> make(size_t count) noexcept {
        UniqueBuf<T> buf;
        (void)buf.alloc(count);
        return buf;
    }

    static UniqueBuf<T> makeZeroed(size_t count) noexcept {
        UniqueBuf<T> buf;
        (void)buf.allocZeroed(count);
        return buf;
    }

    void reset() noexcept {
        if (ptr_) {
            free(ptr_);
            ptr_ = nullptr;
        }
        count_ = 0;
    }

    T* release() noexcept {
        T* out = ptr_;
        ptr_ = nullptr;
        count_ = 0;
        return out;
    }

    void clearZero() noexcept {
        if (ptr_ && count_ > 0) {
            memset(ptr_, 0, count_ * sizeof(T));
        }
    }

    T* data() noexcept { return ptr_; }
    const T* data() const noexcept { return ptr_; }
    size_t size() const noexcept { return count_; }
    size_t byteSize() const noexcept { return count_ * sizeof(T); }
    bool empty() const noexcept { return ptr_ == nullptr || count_ == 0; }
    explicit operator bool() const noexcept { return ptr_ != nullptr; }

    T& operator[](size_t index) noexcept { return ptr_[index]; }
    const T& operator[](size_t index) const noexcept { return ptr_[index]; }

private:
    T* ptr_;
    size_t count_;
};

template <typename T>
inline T minVal(T a, T b) noexcept {
    return a < b ? a : b;
}

template <typename T>
inline T maxVal(T a, T b) noexcept {
    return a > b ? a : b;
}

template <typename T>
inline T clampVal(T v, T lo, T hi) noexcept {
    return v < lo ? lo : (v > hi ? hi : v);
}

// NaN-safe float clamp (returns lo if v is NaN). INVARIANT(§6.9, §6.10)
inline float clampF(float v, float lo, float hi) noexcept {
    if (!(v >= lo)) return lo;
    if (v > hi) return hi;
    return v;
}

// NaN-safe double clamp (returns lo if v is NaN).
inline double clampD(double v, double lo, double hi) noexcept {
    if (!(v >= lo)) return lo;
    if (v > hi) return hi;
    return v;
}

inline float clamp01F(float v) noexcept {
    return clampF(v, 0.0f, 1.0f);
}

inline double clamp01D(double v) noexcept {
    return clampD(v, 0.0, 1.0);
}

inline uint8_t clampU8(int32_t v) noexcept {
    if (v <= 0) return 0u;
    if (v >= 255) return 255u;
    return static_cast<uint8_t>(v);
}

// Matches JS `Math.max(0, Math.min(255, Math.round(clamp01(v) * 255)))`.
inline uint8_t unitToU8(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 1.0f) return 255u;
    return static_cast<uint8_t>(v * 255.0f + 0.5f);
}

inline uint8_t unitToU8D(double v) noexcept {
    if (!(v > 0.0)) return 0u;
    if (v >= 1.0) return 255u;
    return static_cast<uint8_t>(v * 255.0 + 0.5);
}

// Rounds a value already in [0, 255] scale to uint8_t with NaN-safe clamp.
inline uint8_t roundClampU8F(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 255.0f) return 255u;
    return static_cast<uint8_t>(v + 0.5f);
}

inline uint8_t roundClampU8D(double v) noexcept {
    if (!(v > 0.0)) return 0u;
    if (v >= 255.0) return 255u;
    return static_cast<uint8_t>(v + 0.5);
}

inline uint16_t roundClampU16F(float v) noexcept {
    if (!(v > 0.0f)) return 0u;
    if (v >= 65535.0f) return 65535u;
    return static_cast<uint16_t>(v + 0.5f);
}

inline float lerpF(float a, float b, float t) noexcept {
    return a + (b - a) * t;
}

inline double lerpD(double a, double b, double t) noexcept {
    return a + (b - a) * t;
}

inline float fracF(float v) noexcept {
    return v - floorf(v);
}

inline double fracD(double v) noexcept {
    return v - floor(v);
}

// BT.709 luminance weights shared with WebGLFilterRenderer.ts and golden vectors.
inline float lumaBt709F(float r, float g, float b) noexcept {
    return 0.2126f * r + 0.7152f * g + 0.0722f * b;
}

inline double lumaBt709D(double r, double g, double b) noexcept {
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

inline uint8_t premultiplyU8(uint8_t straight, uint8_t alpha) noexcept {
    if (alpha == 255u) return straight;
    if (alpha == 0u) return 0u;
    const uint32_t prod = static_cast<uint32_t>(straight) * static_cast<uint32_t>(alpha);
    // Exact round(straight * alpha / 255.0): (prod + 127) / 255 == floor(prod/255 + 0.5).
    // Wait: for prod % 255 == 128, (prod + 127) / 255 rounds up (128/255 > 0.5);
    // for prod % 255 == 127, (prod + 127) / 255 rounds down (127/255 < 0.5). Exact!
    const uint8_t out = static_cast<uint8_t>((prod + 127u) / 255u);
    return out > alpha ? alpha : out;
}

inline bool checkCancelled(CancelCheckFn fn, void* ctx) noexcept {
    return fn != nullptr && fn(ctx);
}

template <typename T>
inline void swapPod(T& a, T& b) noexcept {
    T tmp = a;
    a = b;
    b = tmp;
}

// Lightweight POD sort: insertion sort for small arrays (<= 24), iterative
// heapsort for larger arrays (guaranteed O(N log N) worst-case, O(1) stack).
template <typename T, typename LessFn>
inline void sortPod(T* data, size_t count, LessFn lessFn) noexcept {
    if (!data || count < 2) return;
    if (count <= 24) {
        for (size_t i = 1; i < count; ++i) {
            T key = data[i];
            size_t j = i;
            while (j > 0 && lessFn(key, data[j - 1])) {
                data[j] = data[j - 1];
                --j;
            }
            data[j] = key;
        }
        return;
    }

    auto siftDown = [&](size_t start, size_t end) noexcept {
        size_t root = start;
        while (root * 2 + 1 < end) {
            size_t child = root * 2 + 1;
            size_t swapIdx = root;
            if (lessFn(data[swapIdx], data[child])) {
                swapIdx = child;
            }
            if (child + 1 < end && lessFn(data[swapIdx], data[child + 1])) {
                swapIdx = child + 1;
            }
            if (swapIdx == root) return;
            swapPod(data[root], data[swapIdx]);
            root = swapIdx;
        }
    };

    for (size_t start = count / 2; start > 0; --start) {
        siftDown(start - 1, count);
    }
    for (size_t end = count; end > 1; --end) {
        swapPod(data[0], data[end - 1]);
        siftDown(0, end - 1);
    }
}

template <typename T>
inline void sortPod(T* data, size_t count) noexcept {
    sortPod(data, count, [](const T& a, const T& b) noexcept { return a < b; });
}

} // namespace manga_filter
