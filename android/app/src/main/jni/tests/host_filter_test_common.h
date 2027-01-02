// Shared zero-STL test harness for C++17 filter golden & self-test suites.
// Provides the zero-STL JSON DOM parser, fixture loaders, premultiplied RGBA
// comparison metrics, cancellation helpers, and suite entry declarations.

#ifndef MA_HOST_FILTER_TEST_COMMON_H
#define MA_HOST_FILTER_TEST_COMMON_H

#include <limits.h>
#include <math.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#if defined(__SANITIZE_ADDRESS__)
#define MA_HAS_ASAN 1
#elif defined(__has_feature)
#if __has_feature(address_sanitizer)
#define MA_HAS_ASAN 1
#endif
#endif

#if defined(MA_HAS_ASAN)
#include <sanitizer/allocator_interface.h>
#elif defined(__GLIBC__)
#include <malloc.h>
#endif

#include "color_lut_core.h"
#include "core_arena.h"
#include "spatial_filter_core.h"

namespace manga_filter_host_test {

using namespace manga_filter;

// ---------------------------------------------------------------------------
// Minimal zero-STL recursive-descent JSON DOM parser
// ---------------------------------------------------------------------------

enum JsonType : int32_t {
    JSON_NULL = 0,
    JSON_BOOL = 1,
    JSON_NUMBER = 2,
    JSON_STRING = 3,
    JSON_ARRAY = 4,
    JSON_OBJECT = 5,
};

struct JsonValue;

struct JsonMember {
    char* key = nullptr;
    JsonValue* value = nullptr;
};

struct JsonValue {
    JsonType type = JSON_NULL;
    bool boolVal = false;
    double numVal = 0.0;
    char* strVal = nullptr;
    size_t strLen = 0;
    JsonValue** items = nullptr;
    JsonMember* members = nullptr;
    size_t count = 0;

    static void destroy(JsonValue* v) noexcept {
        if (!v) return;
        if (v->strVal) free(v->strVal);
        if (v->items) {
            for (size_t i = 0; i < v->count; ++i) {
                destroy(v->items[i]);
            }
            free(v->items);
        }
        if (v->members) {
            for (size_t i = 0; i < v->count; ++i) {
                free(v->members[i].key);
                destroy(v->members[i].value);
            }
            free(v->members);
        }
        free(v);
    }

    const JsonValue* get(const char* key) const noexcept {
        if (type != JSON_OBJECT || !key) return nullptr;
        for (size_t i = 0; i < count; ++i) {
            if (members[i].key && strcmp(members[i].key, key) == 0) {
                return members[i].value;
            }
        }
        return nullptr;
    }

    const JsonValue* at(size_t idx) const noexcept {
        if (type != JSON_ARRAY || idx >= count) return nullptr;
        return items[idx];
    }

    bool asBool(bool fallback = false) const noexcept {
        return type == JSON_BOOL ? boolVal : fallback;
    }

    double asNumber(double fallback = 0.0) const noexcept {
        return type == JSON_NUMBER ? numVal : fallback;
    }

    const char* asString(const char* fallback = "") const noexcept {
        return (type == JSON_STRING && strVal) ? strVal : fallback;
    }
};

struct JsonParser {
    const char* src = nullptr;
    size_t len = 0;
    size_t pos = 0;
    int32_t depth = 0;

    void skipWs() noexcept {
        while (pos < len) {
            const char c = src[pos];
            if (c == ' ' || c == '\t' || c == '\r' || c == '\n') {
                ++pos;
            } else {
                break;
            }
        }
    }

    static JsonValue* allocVal(JsonType t) noexcept {
        JsonValue* v = static_cast<JsonValue*>(calloc(1, sizeof(JsonValue)));
        if (v) v->type = t;
        return v;
    }

    char* parseRawString(size_t* outLen) noexcept {
        if (pos >= len || src[pos] != '"') return nullptr;
        ++pos;
        size_t cap = 64;
        size_t n = 0;
        char* buf = static_cast<char*>(malloc(cap));
        if (!buf) return nullptr;

        auto pushCh = [&](char c) noexcept -> bool {
            if (n + 1 >= cap) {
                if (cap > SIZE_MAX / 2) return false;
                size_t nextCap = cap * 2;
                char* next = static_cast<char*>(realloc(buf, nextCap));
                if (!next) return false;
                buf = next;
                cap = nextCap;
            }
            buf[n++] = c;
            return true;
        };

        while (pos < len) {
            char c = src[pos++];
            if (c == '"') {
                buf[n] = '\0';
                if (outLen) *outLen = n;
                return buf;
            }
            if (c == '\\') {
                if (pos >= len) {
                    free(buf);
                    return nullptr;
                }
                char esc = src[pos++];
                switch (esc) {
                    case '"': c = '"'; break;
                    case '\\': c = '\\'; break;
                    case '/': c = '/'; break;
                    case 'b': c = '\b'; break;
                    case 'f': c = '\f'; break;
                    case 'n': c = '\n'; break;
                    case 'r': c = '\r'; break;
                    case 't': c = '\t'; break;
                    case 'u': {
                        if (pos + 4 > len) {
                            free(buf);
                            return nullptr;
                        }
                        uint32_t cp = 0;
                        for (int i = 0; i < 4; ++i) {
                            char h = src[pos++];
                            cp <<= 4;
                            if (h >= '0' && h <= '9') cp |= static_cast<uint32_t>(h - '0');
                            else if (h >= 'a' && h <= 'f') cp |= static_cast<uint32_t>(h - 'a' + 10);
                            else if (h >= 'A' && h <= 'F') cp |= static_cast<uint32_t>(h - 'A' + 10);
                            else {
                                free(buf);
                                return nullptr;
                            }
                        }
                        if (cp < 0x80u) {
                            c = static_cast<char>(cp);
                        } else {
                            c = '?';
                        }
                        break;
                    }
                    default:
                        free(buf);
                        return nullptr;
                }
            }
            if (!pushCh(c)) {
                free(buf);
                return nullptr;
            }
        }
        free(buf);
        return nullptr;
    }

    JsonValue* parseValue() noexcept {
        if (depth > 64) return nullptr;
        skipWs();
        if (pos >= len) return nullptr;
        const char c = src[pos];
        if (c == '{') return parseObject();
        if (c == '[') return parseArray();
        if (c == '"') {
            size_t slen = 0;
            char* s = parseRawString(&slen);
            if (!s) return nullptr;
            JsonValue* v = allocVal(JSON_STRING);
            if (!v) {
                free(s);
                return nullptr;
            }
            v->strVal = s;
            v->strLen = slen;
            return v;
        }
        if (c == 't' && pos + 4 <= len && memcmp(src + pos, "true", 4) == 0) {
            pos += 4;
            JsonValue* v = allocVal(JSON_BOOL);
            if (v) v->boolVal = true;
            return v;
        }
        if (c == 'f' && pos + 5 <= len && memcmp(src + pos, "false", 5) == 0) {
            pos += 5;
            JsonValue* v = allocVal(JSON_BOOL);
            if (v) v->boolVal = false;
            return v;
        }
        if (c == 'n' && pos + 4 <= len && memcmp(src + pos, "null", 4) == 0) {
            pos += 4;
            return allocVal(JSON_NULL);
        }
        if (c == '-' || (c >= '0' && c <= '9')) {
            char* endPtr = nullptr;
            const double num = strtod(src + pos, &endPtr);
            if (!endPtr || endPtr == src + pos) return nullptr;
            pos = static_cast<size_t>(endPtr - src);
            JsonValue* v = allocVal(JSON_NUMBER);
            if (v) v->numVal = num;
            return v;
        }
        return nullptr;
    }

    JsonValue* parseArray() noexcept {
        ++pos; // '['
        ++depth;
        JsonValue* arr = allocVal(JSON_ARRAY);
        if (!arr) {
            --depth;
            return nullptr;
        }
        skipWs();
        if (pos < len && src[pos] == ']') {
            ++pos;
            --depth;
            return arr;
        }
        size_t cap = 0;
        while (pos < len) {
            JsonValue* item = parseValue();
            if (!item) {
                JsonValue::destroy(arr);
                --depth;
                return nullptr;
            }
            if (arr->count >= cap) {
                size_t nextCap = cap == 0 ? 16 : cap * 2;
                JsonValue** next = static_cast<JsonValue**>(realloc(arr->items, nextCap * sizeof(JsonValue*)));
                if (!next) {
                    JsonValue::destroy(item);
                    JsonValue::destroy(arr);
                    --depth;
                    return nullptr;
                }
                arr->items = next;
                cap = nextCap;
            }
            arr->items[arr->count++] = item;
            skipWs();
            if (pos < len && src[pos] == ',') {
                ++pos;
                continue;
            }
            if (pos < len && src[pos] == ']') {
                ++pos;
                --depth;
                return arr;
            }
            break;
        }
        JsonValue::destroy(arr);
        --depth;
        return nullptr;
    }

    JsonValue* parseObject() noexcept {
        ++pos; // '{'
        ++depth;
        JsonValue* obj = allocVal(JSON_OBJECT);
        if (!obj) {
            --depth;
            return nullptr;
        }
        skipWs();
        if (pos < len && src[pos] == '}') {
            ++pos;
            --depth;
            return obj;
        }
        size_t cap = 0;
        while (pos < len) {
            skipWs();
            char* key = parseRawString(nullptr);
            if (!key) {
                JsonValue::destroy(obj);
                --depth;
                return nullptr;
            }
            skipWs();
            if (pos >= len || src[pos] != ':') {
                free(key);
                JsonValue::destroy(obj);
                --depth;
                return nullptr;
            }
            ++pos;
            JsonValue* val = parseValue();
            if (!val) {
                free(key);
                JsonValue::destroy(obj);
                --depth;
                return nullptr;
            }
            if (obj->count >= cap) {
                size_t nextCap = cap == 0 ? 16 : cap * 2;
                JsonMember* next = static_cast<JsonMember*>(realloc(obj->members, nextCap * sizeof(JsonMember)));
                if (!next) {
                    free(key);
                    JsonValue::destroy(val);
                    JsonValue::destroy(obj);
                    --depth;
                    return nullptr;
                }
                obj->members = next;
                cap = nextCap;
            }
            obj->members[obj->count].key = key;
            obj->members[obj->count].value = val;
            ++obj->count;

            skipWs();
            if (pos < len && src[pos] == ',') {
                ++pos;
                continue;
            }
            if (pos < len && src[pos] == '}') {
                ++pos;
                --depth;
                return obj;
            }
            break;
        }
        JsonValue::destroy(obj);
        --depth;
        return nullptr;
    }
};

// ---------------------------------------------------------------------------
// Helpers for hex/color parsing, premultiply conversion, and metrics
// ---------------------------------------------------------------------------

inline int32_t hexNibble(char c) noexcept {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

inline uint32_t parseHexRgb24(const char* hex, uint32_t fallback) noexcept {
    if (!hex || hex[0] != '#' || strlen(hex) != 7) return fallback;
    uint32_t v = 0;
    for (int i = 1; i < 7; ++i) {
        int32_t n = hexNibble(hex[i]);
        if (n < 0) return fallback;
        v = (v << 4) | static_cast<uint32_t>(n);
    }
    return v;
}

inline bool decodeHexBytes(const char* hex, size_t hexLen, UniqueBuf<uint8_t>* out) noexcept {
    if (!hex || (hexLen & 1u) != 0 || !out) return false;
    const size_t n = hexLen / 2;
    if (!out->alloc(n)) return false;
    uint8_t* dst = out->data();
    for (size_t i = 0; i < n; ++i) {
        const int32_t hi = hexNibble(hex[i * 2]);
        const int32_t lo = hexNibble(hex[i * 2 + 1]);
        if (hi < 0 || lo < 0) return false;
        dst[i] = static_cast<uint8_t>((hi << 4) | lo);
    }
    return true;
}

inline ResizeKernel parseKernelName(const char* name) noexcept {
    if (!name) return KERNEL_LANCZOS3;
    if (strcmp(name, "lanczos3") == 0) return KERNEL_LANCZOS3;
    if (strcmp(name, "spline36") == 0) return KERNEL_SPLINE36;
    if (strcmp(name, "mitchell") == 0) return KERNEL_MITCHELL;
    if (strcmp(name, "bicubic") == 0 || strcmp(name, "catmullrom") == 0) return KERNEL_BICUBIC;
    if (strcmp(name, "bilinear") == 0) return KERNEL_BILINEAR;
    if (strcmp(name, "area") == 0) return KERNEL_AREA;
    return KERNEL_LANCZOS3;
}

inline ColorFilterParams parseColorFilterParams(const JsonValue* mf) noexcept {
    ColorFilterParams p{};
    if (!mf) return p;

    if (const JsonValue* lv = mf->get("level")) {
        p.levelEnabled = lv->get("enabled") ? lv->get("enabled")->asBool() : false;
        p.levelBlack = static_cast<float>(lv->get("black") ? lv->get("black")->asNumber(0.0) : 0.0);
        p.levelWhite = static_cast<float>(lv->get("white") ? lv->get("white")->asNumber(100.0) : 100.0);
        p.levelCenter = static_cast<float>(lv->get("center") ? lv->get("center")->asNumber(50.0) : 50.0);
        p.levelMinimum = static_cast<float>(lv->get("minimum") ? lv->get("minimum")->asNumber(0.0) : 0.0);
        p.levelMaximum = static_cast<float>(lv->get("maximum") ? lv->get("maximum")->asNumber(100.0) : 100.0);
    }
    if (const JsonValue* hsv = mf->get("hsv")) {
        p.hsvEnabled = hsv->get("enabled") ? hsv->get("enabled")->asBool() : false;
        p.hsvHue = static_cast<float>(hsv->get("hue") ? hsv->get("hue")->asNumber(0.0) : 0.0);
        p.hsvSaturation = static_cast<float>(hsv->get("saturation") ? hsv->get("saturation")->asNumber(0.0) : 0.0);
        p.hsvValue = static_cast<float>(hsv->get("value") ? hsv->get("value")->asNumber(0.0) : 0.0);
    }
    if (const JsonValue* sel = mf->get("colorSelect")) {
        p.colorSelectEnabled = sel->get("enabled") ? sel->get("enabled")->asBool() : false;
        p.colorSelectHue = static_cast<float>(sel->get("hue") ? sel->get("hue")->asNumber(15.0) : 15.0);
        p.colorSelectRange = static_cast<float>(sel->get("range") ? sel->get("range")->asNumber(10.0) : 10.0);
        p.colorSelectCurve = static_cast<float>(sel->get("curve") ? sel->get("curve")->asNumber(10.0) : 10.0);
    }
    if (const JsonValue* mono = mf->get("monochrome")) {
        p.monochromeEnabled = mono->get("enabled") ? mono->get("enabled")->asBool() : false;
        p.monochromeIntensity = static_cast<float>(mono->get("intensity") ? mono->get("intensity")->asNumber(100.0) : 100.0);
        p.monochromeTintRgb = parseHexRgb24(
            mono->get("tintColor") ? mono->get("tintColor")->asString("#ffffff") : "#ffffff",
            0xFFFFFFu);
    }
    if (const JsonValue* tone = mf->get("colorTone")) {
        p.colorToneEnabled = tone->get("enabled") ? tone->get("enabled")->asBool() : false;
        p.colorToneDarkRgb = parseHexRgb24(
            tone->get("darkColor") ? tone->get("darkColor")->asString("#1c1917") : "#1c1917",
            0x1C1917u);
        p.colorToneLightRgb = parseHexRgb24(
            tone->get("lightColor") ? tone->get("lightColor")->asString("#f3ead8") : "#f3ead8",
            0xF3EAD8u);
        p.colorToneAmount = static_cast<float>(tone->get("toneAmount") ? tone->get("toneAmount")->asNumber(60.0) : 60.0);
        p.colorToneDesaturation = static_cast<float>(
            tone->get("desaturation") ? tone->get("desaturation")->asNumber(80.0) : 80.0);
    }
    return p;
}

inline SpatialFilterParams parseSpatialParams(const JsonValue* am) noexcept {
    SpatialFilterParams p{};
    if (!am) return p;
    const bool enabled = am->get("enabled") ? am->get("enabled")->asBool() : true;
    p.kernel = parseKernelName(am->get("interpolation") ? am->get("interpolation")->asString("lanczos3") : "lanczos3");
    p.descreen = enabled ? static_cast<float>(am->get("descreen") ? am->get("descreen")->asNumber(0.0) : 0.0) : 0.0f;
    p.dotKeep = am->get("dotKeep") ? am->get("dotKeep")->asBool() : false;
    p.sharpenEnabled = enabled && (am->get("sharpenEnabled") ? am->get("sharpenEnabled")->asBool() : false);
    p.sharpenAmount = static_cast<float>(am->get("sharpenAmount") ? am->get("sharpenAmount")->asNumber(0.0) : 0.0);
    p.sharpenRadius = static_cast<float>(am->get("sharpenRadius") ? am->get("sharpenRadius")->asNumber(1.2) : 1.2);
    p.sharpenThreshold = static_cast<float>(am->get("sharpenThreshold") ? am->get("sharpenThreshold")->asNumber(4.0) : 4.0);
    p.scaleAdaptive = am->get("scaleAdaptive") ? am->get("scaleAdaptive")->asBool(false) : false;
    return p;
}

inline void straightToPremulRgba(const uint8_t* straight, uint8_t* premul, size_t pixelCount) noexcept {
    for (size_t i = 0; i < pixelCount; ++i) {
        const uint8_t* s = straight + i * 4u;
        uint8_t* d = premul + i * 4u;
        const uint8_t a = s[3];
        d[0] = premultiplyU8(s[0], a);
        d[1] = premultiplyU8(s[1], a);
        d[2] = premultiplyU8(s[2], a);
        d[3] = a;
    }
}

struct ImageDiffStats {
    int32_t maxAbsDiff = 0;
    int32_t maxOpaqueDiff = 0;
    double psnrDb = 999.0;
    int32_t premulViolations = 0;
    int32_t transparentBleedCount = 0;
};

inline ImageDiffStats comparePremulImages(
    const uint8_t* actual,
    const uint8_t* expected,
    size_t pixelCount) noexcept {
    ImageDiffStats s{};
    double sumSq = 0.0;
    const size_t totalChannels = pixelCount * 4u;

    for (size_t i = 0; i < pixelCount; ++i) {
        const uint8_t* a = actual + i * 4u;
        const uint8_t* e = expected + i * 4u;

        if (a[0] > a[3] || a[1] > a[3] || a[2] > a[3]) {
            ++s.premulViolations;
        }
        if (a[3] == 0u && (a[0] != 0u || a[1] != 0u || a[2] != 0u)) {
            ++s.transparentBleedCount;
        }

        for (int c = 0; c < 4; ++c) {
            const int32_t diff = abs(static_cast<int32_t>(a[c]) - static_cast<int32_t>(e[c]));
            if (diff > s.maxAbsDiff) s.maxAbsDiff = diff;
            if (e[3] == 255u && diff > s.maxOpaqueDiff) s.maxOpaqueDiff = diff;
            sumSq += static_cast<double>(diff * diff);
        }
    }

    if (sumSq == 0.0) {
        s.psnrDb = 999.0;
    } else {
        const double mse = sumSq / static_cast<double>(totalChannels);
        s.psnrDb = 10.0 * log10((255.0 * 255.0) / mse);
    }
    return s;
}

inline bool readEntireFile(const char* path, UniqueBuf<char>* outBuf, size_t* outLen) noexcept {
    FILE* f = fopen(path, "rb");
    if (!f) return false;
    if (fseek(f, 0, SEEK_END) != 0) {
        fclose(f);
        return false;
    }
    const long sz = ftell(f);
    if (sz < 0) {
        fclose(f);
        return false;
    }
    if (fseek(f, 0, SEEK_SET) != 0) {
        fclose(f);
        return false;
    }
    const size_t uSize = static_cast<size_t>(sz);
    if (!outBuf->alloc(uSize + 1)) {
        fclose(f);
        return false;
    }
    const size_t nRead = fread(outBuf->data(), 1, uSize, f);
    fclose(f);
    if (nRead != uSize) return false;
    (*outBuf)[uSize] = '\0';
    if (outLen) *outLen = uSize;
    return true;
}

struct CancelCounter {
    int32_t calls = 0;
    int32_t triggerAt = 1;
};

inline bool cancelAfterN(void* ctx) noexcept {
    CancelCounter* c = static_cast<CancelCounter*>(ctx);
    ++c->calls;
    return c->calls >= c->triggerAt;
}

// Synthetic manga strip image with high-frequency screentones, crisp ink lines,
// color gradients, halftone dots, and premultiplied semi-transparent band.
inline void buildSyntheticMangaStrip(uint8_t* premul, int32_t w, int32_t h) noexcept {
    for (int32_t y = 0; y < h; ++y) {
        for (int32_t x = 0; x < w; ++x) {
            uint8_t r = 240u;
            uint8_t g = 236u;
            uint8_t b = 228u;
            uint8_t a = 255u;

            if (y >= h - 6 && y < h - 2) {
                a = static_cast<uint8_t>((h - 2 - y) * 60);
                r = 210u;
                g = 110u;
                b = 60u;
            } else if (y >= h - 2) {
                a = 0u;
                r = 0u;
                g = 0u;
                b = 0u;
            } else if (x < w / 2 && ((y / 16) % 2 == 0)) {
                const uint8_t tone = ((x + y) & 1) == 0 ? 242u : 22u;
                r = g = b = tone;
            } else if (x >= w / 2 && ((y / 16) % 2 == 0)) {
                const bool ink = (x % 11 == 0) || (y % 13 == 0) || ((x + y) % 17 == 0);
                if (ink) {
                    r = g = b = 18u;
                }
            } else if (x < w / 2) {
                r = static_cast<uint8_t>((x * 240) / maxVal<int32_t>(1, w / 2 - 1));
                g = static_cast<uint8_t>((y * 220) / maxVal<int32_t>(1, h - 1));
                b = ((x & 3) < 2) ? 205u : 45u;
            } else {
                const uint8_t dot = ((x % 3 == 0) && (y % 3 == 0)) ? 24u : 232u;
                r = g = b = dot;
            }

            uint8_t* p = premul + (static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)) * 4u;
            p[0] = premultiplyU8(r, a);
            p[1] = premultiplyU8(g, a);
            p[2] = premultiplyU8(b, a);
            p[3] = a;
        }
    }
}

inline size_t queryCurrentAllocatedBytes() noexcept {
#if defined(MA_HAS_ASAN)
    return __sanitizer_get_current_allocated_bytes();
#elif defined(__GLIBC__)
    return mallinfo2().uordblks;
#else
    return 0u;
#endif
}

inline double sampleLumaRgba(const uint8_t* rgba, int32_t w, int32_t x, int32_t y) noexcept {
    const uint8_t* p = rgba + (static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)) * 4u;
    return 0.2126 * static_cast<double>(p[0]) +
           0.7152 * static_cast<double>(p[1]) +
           0.0722 * static_cast<double>(p[2]);
}

// Semantic test suite entry points (each returns failure count and increments *executedTests).
int runFilterColorLutGoldenSuite(const JsonValue* root, int* executedTests) noexcept;
int runFilterSpatialKernelsSuite(const JsonValue* root, int* executedTests) noexcept;

} // namespace manga_filter_host_test

#endif // MA_HOST_FILTER_TEST_COMMON_H
