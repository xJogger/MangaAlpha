// Zero-STL host verification suite against `tests/fixtures/manga-filter-golden.json`.
// Verifies:
//   1. All levelLutCases (0 LSB exact parity)
//   2. All colorCases x 16 samples (exact evaluator <= 1 LSB, 1D LUT <= 1 LSB,
//      33^3 tetrahedral 3D LUT <= 2 LSB, neutral gray chroma drift == 0 LSB)
//   3. All spatialCases (5 kernels + descreen + USM + combined: <= 2 LSB, PSNR >= 48 dB,
//      0 <= R,G,B <= A premultiplied invariant, zero A=0 magenta bleed)
//   4. Legacy Area/Box kernel (5) and dotKeep target clamping
//   5. Webtoon seamless strip subrect splitting (integer, fractional, and cropped halo <= 1 LSB)
//   6. Cooperative row-level CancelCheckFn cancellation on spatial & color passes
//   7. Per-task extra scratch heap budget strictly < 2 MB (including 4K/8K/16K widths)
//   8. core_arena.h UniqueBuf overflow safety and sortPod correctness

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

using namespace manga_filter;

namespace {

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

int32_t hexNibble(char c) noexcept {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    if (c >= 'A' && c <= 'F') return c - 'A' + 10;
    return -1;
}

uint32_t parseHexRgb24(const char* hex, uint32_t fallback) noexcept {
    if (!hex || hex[0] != '#' || strlen(hex) != 7) return fallback;
    uint32_t v = 0;
    for (int i = 1; i < 7; ++i) {
        int32_t n = hexNibble(hex[i]);
        if (n < 0) return fallback;
        v = (v << 4) | static_cast<uint32_t>(n);
    }
    return v;
}

bool decodeHexBytes(const char* hex, size_t hexLen, UniqueBuf<uint8_t>* out) noexcept {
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

ResizeKernel parseKernelName(const char* name) noexcept {
    if (!name) return KERNEL_LANCZOS3;
    if (strcmp(name, "lanczos3") == 0) return KERNEL_LANCZOS3;
    if (strcmp(name, "spline36") == 0) return KERNEL_SPLINE36;
    if (strcmp(name, "mitchell") == 0) return KERNEL_MITCHELL;
    if (strcmp(name, "bicubic") == 0 || strcmp(name, "catmullrom") == 0) return KERNEL_BICUBIC;
    if (strcmp(name, "bilinear") == 0) return KERNEL_BILINEAR;
    if (strcmp(name, "area") == 0) return KERNEL_AREA;
    return KERNEL_LANCZOS3;
}

ColorFilterParams parseColorFilterParams(const JsonValue* mf) noexcept {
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

SpatialFilterParams parseSpatialParams(const JsonValue* am) noexcept {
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

void straightToPremulRgba(const uint8_t* straight, uint8_t* premul, size_t pixelCount) noexcept {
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

ImageDiffStats comparePremulImages(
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

bool readEntireFile(const char* path, UniqueBuf<char>* outBuf, size_t* outLen) noexcept {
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

bool cancelAfterN(void* ctx) noexcept {
    CancelCounter* c = static_cast<CancelCounter*>(ctx);
    ++c->calls;
    return c->calls >= c->triggerAt;
}

// Synthetic manga strip image with high-frequency screentones, crisp ink lines,
// color gradients, halftone dots, and premultiplied semi-transparent band.
void buildSyntheticMangaStrip(uint8_t* premul, int32_t w, int32_t h) noexcept {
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

// ---------------------------------------------------------------------------
// Test Sections
// ---------------------------------------------------------------------------

int testCoreArena() noexcept {
    printf("[1/7] Testing core_arena.h (UniqueBuf overflow safety & sortPod)...\n");
    int failures = 0;

    // Overflow guard must reject count * sizeof(T) overflow without allocating.
    UniqueBuf<uint32_t> overflowBuf;
    const size_t hugeCount = (SIZE_MAX / sizeof(uint32_t)) + 1u;
    if (overflowBuf.alloc(hugeCount) || overflowBuf.allocZeroed(hugeCount) || overflowBuf) {
        printf("  FAIL: UniqueBuf failed to reject multiplication overflow\n");
        ++failures;
    }

    // Move semantics & zeroed allocation.
    UniqueBuf<int32_t> a = UniqueBuf<int32_t>::makeZeroed(32);
    if (!a || a.size() != 32 || a[0] != 0 || a[31] != 0) {
        printf("  FAIL: UniqueBuf::makeZeroed failed\n");
        ++failures;
    }
    a[7] = 42;
    UniqueBuf<int32_t> b(static_cast<UniqueBuf<int32_t>&&>(a));
    if (a || !b || b.size() != 32 || b[7] != 42) {
        printf("  FAIL: UniqueBuf move construction failed\n");
        ++failures;
    }

    // sortPod: small (<= 24) and large (> 24) arrays.
    int32_t smallArr[11] = {9, -3, 4, 4, 0, 12, -100, 7, 1, 8, 2};
    sortPod(smallArr, 11);
    for (size_t i = 1; i < 11; ++i) {
        if (smallArr[i - 1] > smallArr[i]) {
            printf("  FAIL: sortPod small array out of order\n");
            ++failures;
            break;
        }
    }

    int32_t largeArr[64];
    uint32_t rng = 0x12345678u;
    for (int i = 0; i < 64; ++i) {
        rng = rng * 1664525u + 1013904223u;
        largeArr[i] = static_cast<int32_t>(rng % 1000u) - 500;
    }
    sortPod(largeArr, 64);
    for (size_t i = 1; i < 64; ++i) {
        if (largeArr[i - 1] > largeArr[i]) {
            printf("  FAIL: sortPod large array out of order\n");
            ++failures;
            break;
        }
    }

    // NaN-safe clamps.
    const float nanVal = 0.0f / 0.0f;
    if (clampF(nanVal, 0.0f, 1.0f) != 0.0f || unitToU8(nanVal) != 0u) {
        printf("  FAIL: NaN-safe clamp failed\n");
        ++failures;
    }

    if (failures == 0) {
        printf("  PASS: UniqueBuf overflow/move & sortPod verified\n");
    }
    return failures;
}

int testLevelLutCases(const JsonValue* root) noexcept {
    printf("[2/7] Testing levelLutCases (expect == 0 LSB exact parity)...\n");
    const JsonValue* cases = root->get("levelLutCases");
    if (!cases || cases->type != JSON_ARRAY || cases->count == 0) {
        printf("  FAIL: missing levelLutCases\n");
        return 1;
    }

    int failures = 0;
    for (size_t i = 0; i < cases->count; ++i) {
        const JsonValue* tc = cases->at(i);
        const char* id = tc->get("id")->asString();
        const JsonValue* lv = tc->get("level");
        const JsonValue* expected = tc->get("lut");
        if (!lv || !expected || expected->count != 256) {
            printf("  FAIL: malformed levelLutCase %s\n", id);
            ++failures;
            continue;
        }

        ColorFilterParams p{};
        p.levelEnabled = lv->get("enabled")->asBool(true);
        p.levelBlack = static_cast<float>(lv->get("black")->asNumber(0.0));
        p.levelWhite = static_cast<float>(lv->get("white")->asNumber(100.0));
        p.levelCenter = static_cast<float>(lv->get("center")->asNumber(50.0));
        p.levelMinimum = static_cast<float>(lv->get("minimum")->asNumber(0.0));
        p.levelMaximum = static_cast<float>(lv->get("maximum")->asNumber(100.0));

        uint8_t actual[256];
        computeLevelCurveLut256(p, actual);

        int32_t maxDiff = 0;
        for (int j = 0; j < 256; ++j) {
            const int32_t expVal = static_cast<int32_t>(expected->at(static_cast<size_t>(j))->asNumber());
            const int32_t diff = abs(static_cast<int32_t>(actual[j]) - expVal);
            if (diff > maxDiff) maxDiff = diff;
        }
        printf("  levelLut %-22s: maxAbsDiff=%d LSB %s\n", id, maxDiff, maxDiff == 0 ? "PASS" : "FAIL");
        if (maxDiff != 0) ++failures;
    }
    return failures;
}

int testColorCases(const JsonValue* root) noexcept {
    printf("[3/7] Testing colorCases (exact <= 1 LSB, 1D <= 1 LSB, 33^3 Tetra 3D <= 2 LSB, gray drift == 0)...\n");
    const JsonValue* samples = root->get("colorSamples");
    const JsonValue* cases = root->get("colorCases");
    if (!samples || !cases || samples->count == 0 || cases->count == 0) {
        printf("  FAIL: missing colorSamples or colorCases\n");
        return 1;
    }

    int failures = 0;
    const size_t numSamples = samples->count;
    UniqueBuf<uint8_t> srcStraight = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> srcPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> dstPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> inPlacePremul = UniqueBuf<uint8_t>::make(numSamples * 4u);
    UniqueBuf<uint8_t> expPremul = UniqueBuf<uint8_t>::make(numSamples * 4u);

    for (size_t s = 0; s < numSamples; ++s) {
        const JsonValue* rgba = samples->at(s)->get("rgba");
        for (int c = 0; c < 4; ++c) {
            srcStraight[s * 4u + static_cast<size_t>(c)] =
                static_cast<uint8_t>(rgba->at(static_cast<size_t>(c))->asNumber());
        }
    }
    straightToPremulRgba(srcStraight.data(), srcPremul.data(), numSamples);

    for (size_t i = 0; i < cases->count; ++i) {
        const JsonValue* tc = cases->at(i);
        const char* id = tc->get("id")->asString();
        const JsonValue* mf = tc->get("mangaFilter");
        const JsonValue* expArr = tc->get("expectedRgba");
        if (!mf || !expArr || expArr->count != numSamples) {
            printf("  FAIL: malformed colorCase %s\n", id);
            ++failures;
            continue;
        }

        const ColorFilterParams params = parseColorFilterParams(mf);
        PrecomputedColorLut lut;
        const FilterStatus buildSt = buildPrecomputedColorLut(params, &lut);
        if (buildSt != FILTER_OK) {
            printf("  FAIL: buildPrecomputedColorLut failed for %s (%d)\n", id, buildSt);
            ++failures;
            continue;
        }

        // Verify expected LUT mode selection.
        const bool expect1D = (strcmp(id, "preset_nightSoft") == 0 || strcmp(id, "custom_level") == 0);
        if (expect1D && lut.mode != MODE_1D_LUT) {
            printf("  FAIL: %s expected MODE_1D_LUT, got %d\n", id, lut.mode);
            ++failures;
        }
        if (!expect1D && lut.mode != MODE_3D_TETRA) {
            printf("  FAIL: %s expected MODE_3D_TETRA, got %d\n", id, lut.mode);
            ++failures;
        }

        // Compare exact evaluateNeeViewColor and sampleColorLutUnit on Straight RGB.
        int32_t maxExactDiff = 0;
        int32_t maxLutStraightDiff = 0;
        int32_t maxGrayChromaDrift = 0;
        const bool preservesNeutralGray =
            !params.colorToneEnabled && (!params.monochromeEnabled || params.monochromeTintRgb == 0xFFFFFFu);

        UniqueBuf<uint8_t> expStraight = UniqueBuf<uint8_t>::make(numSamples * 4u);
        for (size_t s = 0; s < numSamples; ++s) {
            const JsonValue* expPx = expArr->at(s);
            const uint8_t eR = static_cast<uint8_t>(expPx->at(0)->asNumber());
            const uint8_t eG = static_cast<uint8_t>(expPx->at(1)->asNumber());
            const uint8_t eB = static_cast<uint8_t>(expPx->at(2)->asNumber());
            const uint8_t eA = static_cast<uint8_t>(expPx->at(3)->asNumber());
            expStraight[s * 4u + 0] = eR;
            expStraight[s * 4u + 1] = eG;
            expStraight[s * 4u + 2] = eB;
            expStraight[s * 4u + 3] = eA;

            const float rIn = static_cast<float>(srcStraight[s * 4u + 0]) / 255.0f;
            const float gIn = static_cast<float>(srcStraight[s * 4u + 1]) / 255.0f;
            const float bIn = static_cast<float>(srcStraight[s * 4u + 2]) / 255.0f;

            float exR = 0.0f, exG = 0.0f, exB = 0.0f;
            evaluateNeeViewColor(rIn, gIn, bIn, params, &exR, &exG, &exB);
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exR)) - static_cast<int32_t>(eR)));
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exG)) - static_cast<int32_t>(eG)));
            maxExactDiff = maxVal(maxExactDiff, abs(static_cast<int32_t>(unitToU8(exB)) - static_cast<int32_t>(eB)));

            float luR = 0.0f, luG = 0.0f, luB = 0.0f;
            sampleColorLutUnit(lut, rIn, gIn, bIn, &luR, &luG, &luB);
            const uint8_t lR = unitToU8(luR);
            const uint8_t lG = unitToU8(luG);
            const uint8_t lB = unitToU8(luB);
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lR) - static_cast<int32_t>(eR)));
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lG) - static_cast<int32_t>(eG)));
            maxLutStraightDiff = maxVal(maxLutStraightDiff, abs(static_cast<int32_t>(lB) - static_cast<int32_t>(eB)));

            if (preservesNeutralGray &&
                srcStraight[s * 4u + 0] == srcStraight[s * 4u + 1] &&
                srcStraight[s * 4u + 1] == srcStraight[s * 4u + 2]) {
                const int32_t dRG = abs(static_cast<int32_t>(lR) - static_cast<int32_t>(lG));
                const int32_t dGB = abs(static_cast<int32_t>(lG) - static_cast<int32_t>(lB));
                const int32_t dRB = abs(static_cast<int32_t>(lR) - static_cast<int32_t>(lB));
                maxGrayChromaDrift = maxVal(maxGrayChromaDrift, maxVal(dRG, maxVal(dGB, dRB)));
            }
        }

        // Also test applyColorLut on Premultiplied RGBA buffer (both out-of-place and in-place).
        straightToPremulRgba(expStraight.data(), expPremul.data(), numSamples);
        const int32_t stride = static_cast<int32_t>(numSamples) * 4;
        const FilterStatus stOut = applyColorLut(
            srcPremul.data(), dstPremul.data(), static_cast<int32_t>(numSamples), 1, stride, stride, lut);
        memcpy(inPlacePremul.data(), srcPremul.data(), numSamples * 4u);
        const FilterStatus stIn = applyColorLut(
            inPlacePremul.data(), inPlacePremul.data(), static_cast<int32_t>(numSamples), 1, stride, stride, lut);

        const ImageDiffStats pmStats = comparePremulImages(dstPremul.data(), expPremul.data(), numSamples);
        const bool inPlaceExact = (memcmp(dstPremul.data(), inPlacePremul.data(), numSamples * 4u) == 0);

        const int32_t lutLimit = (lut.mode == MODE_1D_LUT) ? 1 : 2;
        const bool ok = (stOut == FILTER_OK && stIn == FILTER_OK && inPlaceExact &&
                         maxExactDiff <= 1 && maxLutStraightDiff <= lutLimit &&
                         pmStats.maxAbsDiff <= lutLimit && pmStats.premulViolations == 0 &&
                         maxGrayChromaDrift == 0);

        printf(
            "  color %-24s [%s]: exact=%d lutStraight=%d premul=%d grayDrift=%d heap=%zu KB %s\n",
            id,
            lut.mode == MODE_1D_LUT ? "1D   " : "3D-33",
            maxExactDiff,
            maxLutStraightDiff,
            pmStats.maxAbsDiff,
            maxGrayChromaDrift,
            lut.heapBytes() / 1024u,
            ok ? "PASS" : "FAIL");

        if (!ok) ++failures;
    }

    // Test MODE_IDENTITY and A==0 dirty magenta zeroing + Invert/Grayscale.
    {
        ColorFilterParams idParams{};
        PrecomputedColorLut idLut;
        if (buildPrecomputedColorLut(idParams, &idLut) != FILTER_OK ||
            idLut.mode != MODE_IDENTITY || idLut.heapBytes() != 0) {
            printf("  FAIL: MODE_IDENTITY check failed\n");
            ++failures;
        }
        uint8_t px[8] = {10, 20, 30, 255, 255, 0, 255, 0};
        uint8_t out[8] = {0};
        if (applyColorLut(px, out, 2, 1, 8, 8, idLut) != FILTER_OK || memcmp(px, out, 8) != 0) {
            printf("  FAIL: MODE_IDENTITY out-of-place copy failed\n");
            ++failures;
        }
        // Invert uses MODE_1D_LUT and zeroes A==0 dirty pixel.
        ColorFilterParams invParams{};
        invParams.invert = true;
        PrecomputedColorLut invLut;
        if (buildPrecomputedColorLut(invParams, &invLut) != FILTER_OK || invLut.mode != MODE_1D_LUT) {
            printf("  FAIL: invert should use MODE_1D_LUT\n");
            ++failures;
        }
        if (applyColorLut(px, out, 2, 1, 8, 8, invLut) != FILTER_OK ||
            out[0] != 245u || out[1] != 235u || out[2] != 225u || out[3] != 255u ||
            out[4] != 0u || out[5] != 0u || out[6] != 0u || out[7] != 0u) {
            printf("  FAIL: invert + A==0 zeroing failed\n");
            ++failures;
        }
        // Grayscale uses MODE_3D_TETRA with 0 chroma drift.
        ColorFilterParams grayParams{};
        grayParams.grayscale = true;
        PrecomputedColorLut grayLut;
        if (buildPrecomputedColorLut(grayParams, &grayLut) != FILTER_OK || grayLut.mode != MODE_3D_TETRA) {
            printf("  FAIL: grayscale should use MODE_3D_TETRA\n");
            ++failures;
        }
        uint8_t rgbPx[4] = {200, 100, 50, 255};
        uint8_t grayOut[4] = {0};
        const uint8_t expGray = roundClampU8D(0.2126 * 200.0 + 0.7152 * 100.0 + 0.0722 * 50.0);
        if (applyColorLut(rgbPx, grayOut, 1, 1, 4, 4, grayLut) != FILTER_OK ||
            grayOut[0] != grayOut[1] || grayOut[1] != grayOut[2] ||
            abs(static_cast<int32_t>(grayOut[0]) - static_cast<int32_t>(expGray)) > 1) {
            printf("  FAIL: grayscale 3D LUT output mismatch (%u,%u,%u vs %u)\n",
                   grayOut[0], grayOut[1], grayOut[2], expGray);
            ++failures;
        }
    }

    return failures;
}

int testSpatialCases(const JsonValue* root) noexcept {
    printf("[4/7] Testing spatialCases (<= 2 LSB, PSNR >= 48 dB, 0 <= RGB <= A, zero A=0 bleed)...\n");
    const JsonValue* spIn = root->get("spatialInput");
    const JsonValue* cases = root->get("spatialCases");
    if (!spIn || !cases || cases->count == 0) {
        printf("  FAIL: missing spatialInput or spatialCases\n");
        return 1;
    }

    const int32_t srcW = static_cast<int32_t>(spIn->get("width")->asNumber());
    const int32_t srcH = static_cast<int32_t>(spIn->get("height")->asNumber());
    const JsonValue* inHex = spIn->get("rgbaHex");
    UniqueBuf<uint8_t> srcStraight;
    if (!decodeHexBytes(inHex->asString(), inHex->strLen, &srcStraight) ||
        srcStraight.size() != static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u) {
        printf("  FAIL: failed to decode spatialInput\n");
        return 1;
    }

    UniqueBuf<uint8_t> srcPremul = UniqueBuf<uint8_t>::make(srcStraight.size());
    straightToPremulRgba(srcStraight.data(), srcPremul.data(), static_cast<size_t>(srcW) * static_cast<size_t>(srcH));

    // Also prepare a copy where row 31 (A=0) retains dirty raw magenta (255,0,255,0)
    // to prove defensive premultiplied zeroing blocks transparent magenta bleed.
    UniqueBuf<uint8_t> srcDirtyTransparent = UniqueBuf<uint8_t>::make(srcPremul.size());
    memcpy(srcDirtyTransparent.data(), srcPremul.data(), srcPremul.size());
    for (int32_t x = 0; x < srcW; ++x) {
        uint8_t* p = srcDirtyTransparent.data() + (static_cast<size_t>(srcH - 1) * static_cast<size_t>(srcW) + static_cast<size_t>(x)) * 4u;
        p[0] = 255u;
        p[1] = 0u;
        p[2] = 255u;
        p[3] = 0u;
    }

    int failures = 0;
    for (size_t i = 0; i < cases->count; ++i) {
        const JsonValue* tc = cases->at(i);
        const char* id = tc->get("id")->asString();
        const int32_t dstW = static_cast<int32_t>(tc->get("targetWidth")->asNumber());
        const int32_t dstH = static_cast<int32_t>(tc->get("targetHeight")->asNumber());
        const SpatialFilterParams params = parseSpatialParams(tc->get("antiMoire"));
        const JsonValue* expHex = tc->get("rgbaHex");

        UniqueBuf<uint8_t> expStraight;
        if (!decodeHexBytes(expHex->asString(), expHex->strLen, &expStraight) ||
            expStraight.size() != static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u) {
            printf("  FAIL: bad rgbaHex in spatialCase %s\n", id);
            ++failures;
            continue;
        }

        const size_t dstPixels = static_cast<size_t>(dstW) * static_cast<size_t>(dstH);
        UniqueBuf<uint8_t> expPremul = UniqueBuf<uint8_t>::make(dstPixels * 4u);
        straightToPremulRgba(expStraight.data(), expPremul.data(), dstPixels);

        UniqueBuf<uint8_t> actual = UniqueBuf<uint8_t>::make(dstPixels * 4u);
        UniqueBuf<uint8_t> actualDirty = UniqueBuf<uint8_t>::make(dstPixels * 4u);
        const FilterStatus st = runSpatialFilter(
            srcPremul.data(), srcW, srcH, srcW * 4,
            actual.data(), dstW, dstH, dstW * 4,
            params);
        const FilterStatus stDirty = runSpatialFilter(
            srcDirtyTransparent.data(), srcW, srcH, srcW * 4,
            actualDirty.data(), dstW, dstH, dstW * 4,
            params);

        const bool dirtyIdentical = (memcmp(actual.data(), actualDirty.data(), dstPixels * 4u) == 0);
        const ImageDiffStats stats = comparePremulImages(actual.data(), expPremul.data(), dstPixels);
        const size_t scratchBytes = estimateSpatialScratchBytes(srcW, srcH, dstW, dstH, params);

        const bool ok = (st == FILTER_OK && stDirty == FILTER_OK && dirtyIdentical &&
                         stats.maxAbsDiff <= 2 && stats.psnrDb >= 48.0 &&
                         stats.premulViolations == 0 && stats.transparentBleedCount == 0 &&
                         scratchBytes < 2u * 1024u * 1024u);

        printf(
            "  spatial %-30s: maxDiff=%d (opaque=%d) PSNR=%6.2f dB premulErr=%d bleed=%d dirtyEq=%d scratch=%zu B %s\n",
            id,
            stats.maxAbsDiff,
            stats.maxOpaqueDiff,
            stats.psnrDb,
            stats.premulViolations,
            stats.transparentBleedCount,
            dirtyIdentical ? 1 : 0,
            scratchBytes,
            ok ? "PASS" : "FAIL");

        if (!ok) ++failures;
    }

    // Legacy KERNEL_AREA (5) exact 2x2 box average & dotKeep verification.
    {
        uint8_t src4x4[4 * 4 * 4];
        for (int y = 0; y < 4; ++y) {
            for (int x = 0; x < 4; ++x) {
                uint8_t* p = src4x4 + (y * 4 + x) * 4;
                const uint8_t v = static_cast<uint8_t>((x < 2 && y < 2) ? 100 : 200);
                p[0] = v; p[1] = v; p[2] = v; p[3] = 255u;
            }
        }
        uint8_t dst2x2[2 * 2 * 4] = {0};
        SpatialFilterParams areaParams{};
        areaParams.kernel = KERNEL_AREA;
        const FilterStatus st = runSpatialFilter(src4x4, 4, 4, 16, dst2x2, 2, 2, 8, areaParams);
        const bool areaOk = (st == FILTER_OK &&
                             dst2x2[0] == 100u && dst2x2[4] == 200u &&
                             dst2x2[8] == 200u && dst2x2[12] == 200u);
        int32_t effW = 0, effH = 0;
        computeEffectiveTargetSize(32, 32, 0.0, 32.0, 64, 64, true, &effW, &effH);
        const bool dotKeepSizeOk = (effW == 32 && effH == 32);

        uint8_t up8x8[8 * 8 * 4] = {0};
        SpatialFilterParams dotParams{};
        dotParams.kernel = KERNEL_LANCZOS3;
        dotParams.dotKeep = true;
        const FilterStatus stUp = runSpatialFilter(src4x4, 4, 4, 16, up8x8, 8, 8, 32, dotParams);
        // Point-sampled 2x upscale of top-left 2x2=100 block must stay crisp 100 (no Lanczos ringing).
        const bool dotCrisp = (stUp == FILTER_OK && up8x8[0] == 100u && up8x8[(3 * 8 + 3) * 4] == 100u &&
                               up8x8[(4 * 8 + 4) * 4] == 200u);
        printf(
            "  spatial %-30s: areaOk=%d dotKeepSize=%d dotCrisp=%d %s\n",
            "legacy_area_and_dotKeep",
            areaOk ? 1 : 0,
            dotKeepSizeOk ? 1 : 0,
            dotCrisp ? 1 : 0,
            (areaOk && dotKeepSizeOk && dotCrisp) ? "PASS" : "FAIL");
        if (!areaOk || !dotKeepSizeOk || !dotCrisp) ++failures;
    }

    return failures;
}

int testWebtoonSeamlessSplit() noexcept {
    printf("[5/7] Testing webtoon seamless strip subrect split (expect <= 1 LSB at seam)...\n");
    int failures = 0;

    // Case A: 96x128 -> 48x64 full 3-pass (descreen=55 + lanczos3 + USM) integer split [0,64] + [64,128].
    {
        const int32_t srcW = 96, srcH = 128, dstW = 48, dstH = 64;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 55.0f;
        p.kernel = KERNEL_LANCZOS3;
        p.sharpenEnabled = true;
        p.sharpenAmount = 85.0f;
        p.sharpenRadius = 1.6f;
        p.sharpenThreshold = 4.0f;

        UniqueBuf<uint8_t> fullDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));
        UniqueBuf<uint8_t> stitchedDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));

        const FilterStatus sFull = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, fullDst.data(), dstW, dstH, dstW * 4, p);

        SpatialFilterParams pTop = p;
        pTop.subrectTop = 0.0;
        pTop.subrectBottom = 64.0;
        const FilterStatus sTop = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitchedDst.data(), dstW, 32, dstW * 4, pTop);

        SpatialFilterParams pBot = p;
        pBot.subrectTop = 64.0;
        pBot.subrectBottom = 128.0;
        const FilterStatus sBot = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitchedDst.data() + static_cast<size_t>(32 * dstW * 4), dstW, 32, dstW * 4, pBot);

        const ImageDiffStats fullDiff = comparePremulImages(stitchedDst.data(), fullDst.data(), static_cast<size_t>(dstW * dstH));
        // Inspect exact seam band rows [30..33].
        const ImageDiffStats seamDiff = comparePremulImages(
            stitchedDst.data() + static_cast<size_t>(30 * dstW * 4),
            fullDst.data() + static_cast<size_t>(30 * dstW * 4),
            static_cast<size_t>(4 * dstW));

        const bool ok = (sFull == FILTER_OK && sTop == FILTER_OK && sBot == FILTER_OK &&
                         fullDiff.maxAbsDiff <= 1 && seamDiff.maxAbsDiff <= 1);
        printf("  webtoon integer split 96x128->48x64   : seamMaxDiff=%d fullMaxDiff=%d %s\n",
               seamDiff.maxAbsDiff, fullDiff.maxAbsDiff, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Case B: Fractional split 96x99 -> 48x40 split at y=49.5 (20 + 20 rows), descreen+mitchell+USM.
    {
        const int32_t srcW = 96, srcH = 99, dstW = 48, dstH = 40;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 40.0f;
        p.kernel = KERNEL_MITCHELL;
        p.sharpenEnabled = true;
        p.sharpenAmount = 100.0f;
        p.sharpenRadius = 1.5f;
        p.sharpenThreshold = 3.0f;

        UniqueBuf<uint8_t> fullDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));
        UniqueBuf<uint8_t> stitchedDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));

        const FilterStatus sFull = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, fullDst.data(), dstW, dstH, dstW * 4, p);

        SpatialFilterParams pTop = p;
        pTop.subrectTop = 0.0;
        pTop.subrectBottom = 49.5;
        const FilterStatus sTop = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitchedDst.data(), dstW, 20, dstW * 4, pTop);

        SpatialFilterParams pBot = p;
        pBot.subrectTop = 49.5;
        pBot.subrectBottom = 99.0;
        const FilterStatus sBot = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitchedDst.data() + static_cast<size_t>(20 * dstW * 4), dstW, 20, dstW * 4, pBot);

        const ImageDiffStats fullDiff = comparePremulImages(stitchedDst.data(), fullDst.data(), static_cast<size_t>(dstW * dstH));
        const ImageDiffStats seamDiff = comparePremulImages(
            stitchedDst.data() + static_cast<size_t>(18 * dstW * 4),
            fullDst.data() + static_cast<size_t>(18 * dstW * 4),
            static_cast<size_t>(4 * dstW));

        const bool ok = (sFull == FILTER_OK && sTop == FILTER_OK && sBot == FILTER_OK &&
                         fullDiff.maxAbsDiff <= 1 && seamDiff.maxAbsDiff <= 1);
        printf("  webtoon fractional split 96x99->48x40 : seamMaxDiff=%d fullMaxDiff=%d %s\n",
               seamDiff.maxAbsDiff, fullDiff.maxAbsDiff, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Case C: Cropped strip decode with halo rows (WebtoonViewer.kt pattern) vs full image.
    {
        const int32_t srcW = 96, srcH = 160, dstW = 48, dstH = 80;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 40.0f;
        p.kernel = KERNEL_SPLINE36;
        p.sharpenEnabled = true;
        p.sharpenAmount = 100.0f;
        p.sharpenRadius = 1.2f;
        p.sharpenThreshold = 4.0f;

        UniqueBuf<uint8_t> fullDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));
        const FilterStatus sFull = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, fullDst.data(), dstW, dstH, dstW * 4, p);

        const int32_t padSrc = computeDescreenHaloRows(p.descreen);
        const int32_t padDst = computeUsmHaloRows(p.sharpenEnabled, p.sharpenAmount, p.sharpenRadius);
        const int32_t scaleY = 2;
        const int32_t totalHaloSrc = padSrc + 3 * scaleY + padDst * scaleY + 2;

        // Decode middle strip covering output rows [20..60) -> source [40..120), with halo.
        const int32_t cropStart = maxVal<int32_t>(0, 40 - totalHaloSrc);
        const int32_t cropEnd = minVal<int32_t>(srcH, 120 + totalHaloSrc);
        const int32_t cropH = cropEnd - cropStart;
        const uint8_t* cropPtr = src.data() + static_cast<size_t>(cropStart * srcW * 4);

        SpatialFilterParams pMid = p;
        pMid.subrectTop = static_cast<double>(40 - cropStart);
        pMid.subrectBottom = static_cast<double>(120 - cropStart);
        UniqueBuf<uint8_t> midDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * 40 * 4));
        const FilterStatus sMid = runSpatialFilter(
            cropPtr, srcW, cropH, srcW * 4,
            midDst.data(), dstW, 40, dstW * 4, pMid);

        const ImageDiffStats midDiff = comparePremulImages(
            midDst.data(),
            fullDst.data() + static_cast<size_t>(20 * dstW * 4),
            static_cast<size_t>(dstW * 40));

        const bool ok = (sFull == FILTER_OK && sMid == FILTER_OK && midDiff.maxAbsDiff <= 1);
        printf("  webtoon cropped halo decode [20..60)  : maxDiff=%d (padSrc=%d padDst=%d) %s\n",
               midDiff.maxAbsDiff, padSrc, padDst, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

int testCancellation() noexcept {
    printf("[6/7] Testing cooperative row-level CancelCheckFn...\n");
    int failures = 0;

    // Spatial cancel mid-flight on 128x128 -> 64x64 full 3-pass pipeline.
    {
        const int32_t srcW = 128, srcH = 128, dstW = 64, dstH = 64;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::makeZeroed(static_cast<size_t>(dstW * dstH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 45.0f;
        p.kernel = KERNEL_LANCZOS3;
        p.sharpenEnabled = true;
        p.sharpenAmount = 80.0f;
        p.sharpenRadius = 1.4f;
        p.sharpenThreshold = 4.0f;

        CancelCounter immediate{0, 1};
        const FilterStatus stImm = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p, cancelAfterN, &immediate);

        CancelCounter midFlight{0, 3};
        const FilterStatus stMid = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p, cancelAfterN, &midFlight);

        const bool ok = (stImm == FILTER_ERR_CANCELLED && immediate.calls == 1 &&
                         stMid == FILTER_ERR_CANCELLED && midFlight.calls == 3);
        printf("  spatial cancel (immediate=%d calls, mid=%d calls): %s\n",
               immediate.calls, midFlight.calls, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Color LUT cancel (1D and 3D modes).
    {
        const int32_t w = 64, h = 64;
        UniqueBuf<uint8_t> buf = UniqueBuf<uint8_t>::make(static_cast<size_t>(w * h * 4));
        buildSyntheticMangaStrip(buf.data(), w, h);

        ColorFilterParams p1d{};
        p1d.levelEnabled = true;
        p1d.levelBlack = 10.0f;
        p1d.levelWhite = 90.0f;
        PrecomputedColorLut lut1d;
        (void)buildPrecomputedColorLut(p1d, &lut1d);
        CancelCounter c1{0, 2};
        const FilterStatus st1 = applyColorLut(buf.data(), buf.data(), w, h, w * 4, w * 4, lut1d, cancelAfterN, &c1);

        ColorFilterParams p3d{};
        p3d.colorToneEnabled = true;
        PrecomputedColorLut lut3d;
        (void)buildPrecomputedColorLut(p3d, &lut3d);
        CancelCounter c3{0, 2};
        const FilterStatus st3 = applyColorLut(buf.data(), buf.data(), w, h, w * 4, w * 4, lut3d, cancelAfterN, &c3);

        const bool ok = (st1 == FILTER_ERR_CANCELLED && c1.calls == 2 &&
                         st3 == FILTER_ERR_CANCELLED && c3.calls == 2);
        printf("  colorLut cancel (1D calls=%d, 3D calls=%d): %s\n",
               c1.calls, c3.calls, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

int testScratchBudgetAndColumnTiling() noexcept {
    printf("[7/7] Testing < 2 MB scratch heap ceiling & ultra-wide column tiling parity...\n");
    int failures = 0;

    SpatialFilterParams heavy{};
    heavy.descreen = 100.0f;
    heavy.kernel = KERNEL_LANCZOS3;
    heavy.sharpenEnabled = true;
    heavy.sharpenAmount = 120.0f;
    heavy.sharpenRadius = 3.0f;
    heavy.sharpenThreshold = 4.0f;

    struct BudgetScenario {
        const char* name;
        int32_t sw, sh, dw, dh;
    };
    const BudgetScenario scenarios[] = {
        {"phone_1600x2400->1080x1620", 1600, 2400, 1080, 1620},
        {"tablet_2560x3600->1600x2250", 2560, 3600, 1600, 2250},
        {"4k_4096x6000->2048x3000", 4096, 6000, 2048, 3000},
        {"8k_extreme_8192x8192->8192x1024", 8192, 8192, 8192, 1024},
        {"16k_wide_16384x2000->2048x1000", 16384, 2000, 2048, 1000},
    };

    const size_t hardLimit = 2u * 1024u * 1024u;
    for (size_t i = 0; i < sizeof(scenarios) / sizeof(scenarios[0]); ++i) {
        const BudgetScenario& sc = scenarios[i];
        const size_t bytes = estimateSpatialScratchBytes(sc.sw, sc.sh, sc.dw, sc.dh, heavy);
        const bool ok = (bytes > 0u && bytes < hardLimit);
        printf("  budget %-34s: %7zu B (%.2f MB) %s\n",
               sc.name,
               bytes,
               static_cast<double>(bytes) / (1024.0 * 1024.0),
               ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    // Exercise actual multi-tile horizontal column striping on an 8192-wide strip
    // with extreme vertical downscale (ratioY = 8, resRadiusY = 23 -> 47 ring rows),
    // ensuring zero OOM, zero premul violations, and strict symmetry across column boundaries.
    {
        const int32_t srcW = 8192;
        const int32_t srcH = 32;
        const int32_t dstW = 8192;
        const int32_t dstH = 4;
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::makeZeroed(static_cast<size_t>(dstW * dstH * 4));

        // Horizontally uniform per-row pattern: any column-tile seam bug would break uniformity!
        for (int32_t y = 0; y < srcH; ++y) {
            const uint8_t v = static_cast<uint8_t>((y & 1) ? 230 : 30);
            uint8_t* row = src.data() + static_cast<size_t>(y * srcW * 4);
            for (int32_t x = 0; x < srcW; ++x) {
                row[x * 4 + 0] = v;
                row[x * 4 + 1] = v;
                row[x * 4 + 2] = v;
                row[x * 4 + 3] = 255u;
            }
        }

        const size_t scratch = estimateSpatialScratchBytes(srcW, srcH, dstW, dstH, heavy);
        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            heavy);
        int32_t seamMismatches = 0;
        for (int32_t y = 0; y < dstH; ++y) {
            const uint8_t* row = dst.data() + static_cast<size_t>(y * dstW * 4);
            for (int32_t x = 1; x < dstW; ++x) {
                if (memcmp(row + x * 4, row, 4) != 0) {
                    ++seamMismatches;
                }
            }
        }
        const bool ok = (st == FILTER_OK && scratch < hardLimit && seamMismatches == 0);
        printf("  column-tiled 8192x32->8192x4           : scratch=%.2f MB seamMismatches=%d %s\n",
               static_cast<double>(scratch) / (1024.0 * 1024.0),
               seamMismatches,
               ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

int testNonFiniteColorInputs() {
    printf("[Test] Non-finite RGB inputs (NaN / +-Inf) in evaluateNeeViewColor\n");
    int failures = 0;
    ColorFilterParams p{};
    p.hsvEnabled = true;
    p.hsvHue = 45.0f;
    p.hsvSaturation = 25.0f;
    p.hsvValue = 15.0f;
    p.colorSelectEnabled = true;
    p.colorSelectHue = 120.0f;
    p.colorSelectRange = 30.0f;
    p.colorSelectCurve = 10.0f;
    p.monochromeEnabled = true;
    p.colorToneEnabled = true;

    const float badVals[5] = {
        NAN,
        INFINITY,
        -INFINITY,
        -1.0e30f,
        1.0e30f,
    };
    for (int i = 0; i < 5; ++i) {
        for (int j = 0; j < 5; ++j) {
            float outR = -1.0f, outG = -1.0f, outB = -1.0f;
            evaluateNeeViewColor(badVals[i], badVals[j], 0.5f, p, &outR, &outG, &outB);
            if (!(outR >= 0.0f && outR <= 1.0f && outG >= 0.0f && outG <= 1.0f && outB >= 0.0f && outB <= 1.0f)) {
                fprintf(stderr, "  FAIL non-finite RGB (%d,%d) -> (%f,%f,%f)\n", i, j, outR, outG, outB);
                ++failures;
            }
        }
    }
    // Also test ColorSelect-only (levelEnabled=false, hsvEnabled=false), the exact fuzzer crash path.
    ColorFilterParams csOnly{};
    csOnly.colorSelectEnabled = true;
    csOnly.colorSelectHue = 15.0f;
    csOnly.colorSelectRange = 10.0f;
    csOnly.colorSelectCurve = 10.0f;
    for (int i = 0; i < 5; ++i) {
        float outR = -1.0f, outG = -1.0f, outB = -1.0f;
        evaluateNeeViewColor(badVals[i], INFINITY, 0.0f, csOnly, &outR, &outG, &outB);
        if (!(outR >= 0.0f && outR <= 1.0f && outG >= 0.0f && outG <= 1.0f && outB >= 0.0f && outB <= 1.0f)) {
            fprintf(stderr, "  FAIL colorSelect non-finite RGB (%d) -> (%f,%f,%f)\n", i, outR, outG, outB);
            ++failures;
        }
    }
    printf("  non-finite RGB guard                   : %s\n", failures == 0 ? "PASS" : "FAIL");
    return failures;
}

// ---------------------------------------------------------------------------
// Module B4: Deterministic 3-Zone Synthetic Anti-Moire & Sharpness Gate
// ---------------------------------------------------------------------------

void buildThreeZoneSharpnessTarget(uint8_t* premul, int32_t w, int32_t h) noexcept {
    // White canvas (255, 255, 255, 255).
    memset(premul, 255, static_cast<size_t>(w) * static_cast<size_t>(h) * 4u);

    const int32_t z1End = h / 3;
    const int32_t z2End = (h * 2) / 3;

    auto setGray = [&](int32_t x, int32_t y, uint8_t v) noexcept {
        if (x < 0 || x >= w || y < 0 || y >= h) return;
        uint8_t* p = premul + (static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)) * 4u;
        p[0] = v;
        p[1] = v;
        p[2] = v;
        p[3] = 255u;
    };

    // Zone A [0, h/3): Crisp black CJK-like character stroke grid on white paper.
    // Scale physical stroke width gently with page resolution (2px/3px at 1200px, 3px/4px at 2400px).
    const int32_t resScale = maxVal<int32_t>(1, w / 1200);
    const int32_t cell = 48 * resScale;
    const int32_t step = 64 * resScale;
    const int32_t margin = 24 * resScale;
    for (int32_t cy = margin; cy + cell <= z1End - margin; cy += step) {
        for (int32_t cx = margin; cx + cell <= w - margin; cx += step) {
            const int32_t strokeW = (((cx / step) + (cy / step)) & 1) == 0 ? (2 + resScale) : (1 + resScale);
            // Outer box + internal cross strokes resembling fine CJK glyphs.
            for (int32_t t = 0; t < strokeW; ++t) {
                for (int32_t x = cx; x < cx + cell; ++x) {
                    setGray(x, cy + t, 0u);
                    setGray(x, cy + cell / 2 + t, 0u);
                    setGray(x, cy + cell - strokeW + t, 0u);
                }
                for (int32_t y = cy; y < cy + cell; ++y) {
                    setGray(cx + t, y, 0u);
                    setGray(cx + cell / 2 + t, y, 0u);
                    setGray(cx + cell - strokeW + t, y, 0u);
                }
            }
        }
    }

    // Zone B [h/3, 2h/3): High-frequency 2x2-dot and 3x3-period manga screentone patterns.
    for (int32_t y = z1End; y < z2End; ++y) {
        for (int32_t x = 0; x < w; ++x) {
            uint8_t v = 244u;
            if (x < w / 2) {
                // 2x2 pixel halftone checkerboard cells (fundamental f = 0.25 cycles/px).
                v = ((((x / 2) + (y / 2)) & 1) == 0) ? 16u : 244u;
            } else {
                // 3x3 periodic screentone mesh (fundamental f = 1/3 cycles/px).
                v = (((x % 3) == 0) || ((y % 3) == 0)) ? 16u : 244u;
            }
            setGray(x, y, v);
        }
    }

    // Zone C [2h/3, h): Smooth horizontal grayscale gradient (0 -> 255).
    for (int32_t y = z2End; y < h; ++y) {
        for (int32_t x = 0; x < w; ++x) {
            const uint8_t v = static_cast<uint8_t>((static_cast<int64_t>(x) * 255) / maxVal<int32_t>(1, w - 1));
            setGray(x, y, v);
        }
    }
}

struct ZoneAMetrics {
    double strokeP10Luma = 255.0;
    double edgeP95Grad = 0.0;
};

ZoneAMetrics measureZoneAMetrics(const uint8_t* img, int32_t w, int32_t h) noexcept {
    const int32_t yStart = 8;
    const int32_t yEnd = maxVal<int32_t>(yStart + 2, h / 3 - 8);
    const int32_t xStart = 8;
    const int32_t xEnd = maxVal<int32_t>(xStart + 2, w - 8);

    // Collect stroke pixels (local darkest pixels belonging to rendered ink lines, luma < 200)
    // and edge gradients (> 16) in deterministic histograms.
    uint64_t inkHist[256] = {};
    uint64_t inkCount = 0;
    uint64_t gradHist[256] = {};
    uint64_t gradCount = 0;

    auto pxLuma = [&](int32_t x, int32_t y) noexcept -> int32_t {
        const uint8_t* p = img + (static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)) * 4u;
        return static_cast<int32_t>(p[0]);
    };

    for (int32_t y = yStart; y < yEnd; ++y) {
        for (int32_t x = xStart; x < xEnd; ++x) {
            const int32_t c = pxLuma(x, y);
            if (c < 200) {
                ++inkHist[c];
                ++inkCount;
            }
            const int32_t gx = abs(pxLuma(x + 1, y) - pxLuma(x - 1, y));
            const int32_t gy = abs(pxLuma(x, y + 1) - pxLuma(x, y - 1));
            const int32_t g = clampVal(maxVal(gx, gy), 0, 255);
            if (g >= 16) {
                ++gradHist[g];
                ++gradCount;
            }
        }
    }

    ZoneAMetrics m{};
    if (inkCount > 0) {
        const uint64_t target = maxVal<uint64_t>(1u, (inkCount * 10u) / 100u);
        uint64_t acc = 0;
        for (int v = 0; v < 256; ++v) {
            acc += inkHist[v];
            if (acc >= target) {
                m.strokeP10Luma = static_cast<double>(v);
                break;
            }
        }
    }
    if (gradCount > 0) {
        const uint64_t target = maxVal<uint64_t>(1u, (gradCount * 95u) / 100u);
        uint64_t acc = 0;
        for (int v = 0; v < 256; ++v) {
            acc += gradHist[v];
            if (acc >= target) {
                m.edgeP95Grad = static_cast<double>(v);
                break;
            }
        }
    }
    return m;
}

struct ZoneBMetrics {
    double block8Std = 0.0;
    double rightBlock8Std = 0.0;
    double pixelRippleStd = 0.0;
};

ZoneBMetrics measureZoneBMetrics(const uint8_t* img, int32_t w, int32_t h) noexcept {
    // Measure both 8x8 block-mean std (macroscopic low-frequency moire beating) and
    // per-pixel std inside uniform-mean screentone regions (high-frequency aliasing shimmer).
    const int32_t yStart = h / 3 + 16;
    const int32_t yEnd = (h * 2) / 3 - 16;
    const int32_t midX = w / 2;

    auto halfBlockStd = [&](int32_t xMin, int32_t xMax) noexcept -> double {
        double sum = 0.0;
        double sumSq = 0.0;
        int64_t blocks = 0;
        for (int32_t by = yStart; by + 8 <= yEnd; by += 8) {
            for (int32_t bx = xMin; bx + 8 <= xMax; bx += 8) {
                double bSum = 0.0;
                for (int32_t dy = 0; dy < 8; ++dy) {
                    const uint8_t* row = img + static_cast<size_t>(by + dy) * static_cast<size_t>(w) * 4u;
                    for (int32_t dx = 0; dx < 8; ++dx) {
                        bSum += static_cast<double>(row[static_cast<size_t>(bx + dx) * 4u]);
                    }
                }
                const double mean = bSum / 64.0;
                sum += mean;
                sumSq += mean * mean;
                ++blocks;
            }
        }
        if (blocks <= 1) return 0.0;
        const double avg = sum / static_cast<double>(blocks);
        const double var = maxVal(0.0, (sumSq / static_cast<double>(blocks)) - avg * avg);
        return sqrt(var);
    };

    auto halfPixelStd = [&](int32_t xMin, int32_t xMax) noexcept -> double {
        double sum = 0.0;
        double sumSq = 0.0;
        int64_t count = 0;
        for (int32_t y = yStart; y < yEnd; ++y) {
            const uint8_t* row = img + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
            for (int32_t x = xMin; x < xMax; ++x) {
                const double v = static_cast<double>(row[static_cast<size_t>(x) * 4u]);
                sum += v;
                sumSq += v * v;
                ++count;
            }
        }
        if (count <= 1) return 0.0;
        const double avg = sum / static_cast<double>(count);
        const double var = maxVal(0.0, (sumSq / static_cast<double>(count)) - avg * avg);
        return sqrt(var);
    };

    ZoneBMetrics m{};
    const double leftBlock = halfBlockStd(16, midX - 16);
    const double rightBlock = halfBlockStd(midX + 16, w - 16);
    m.block8Std = 0.5 * (leftBlock + rightBlock);
    m.rightBlock8Std = rightBlock;
    m.pixelRippleStd = 0.5 * (halfPixelStd(16, midX - 16) + halfPixelStd(midX + 16, w - 16));
    return m;
}

int testScaleAdaptiveAndSharpnessGate(const JsonValue* root) noexcept {
    printf("[8/8] Testing Module B4 scale-adaptive formula, 3-zone sharpness gate & webtoon ratio lock...\n");
    int failures = 0;

    // 1. Formula matrix self-test (and optional golden JSON `scaleAdaptiveCases`).
    struct AdaptiveExpect {
        int32_t sw, sh, dw, dh;
        float descreen;
        float usm;
        bool adaptive;
        double expSigma;
        float expUsm;
    };
    const AdaptiveExpect formulaCases[] = {
        {1200, 1600, 1200, 1600, 25.0f, 40.0f, true, 0.0, 0.0f},
        {1200, 1600, 1056, 1408, 25.0f, 40.0f, true, 0.0, 0.0f},    // r = 0.88 -> bypass
        {1200, 1600, 1020, 1360, 25.0f, 40.0f, true, 0.0, 0.0f},    // r = 0.85 -> bypass
        {1000, 1000, 700, 700, 25.0f, 40.0f, true, 0.30, 20.0f},    // r = 0.70 -> alpha=0.5, effSigma=0.30
        {1000, 1000, 550, 550, 25.0f, 40.0f, true, 0.42 / 0.55, 40.0f},
        {2400, 3200, 1128, 1504, 25.0f, 40.0f, true, 0.42 / 0.47, 40.0f},
        {2400, 3200, 840, 1120, 25.0f, 40.0f, true, 0.90, 40.0f},   // r = 0.35 -> clamped to sigmaBase=0.90
        {1200, 1600, 1200, 1600, 55.0f, 35.0f, false, 0.3 + 0.55 * 2.4, 35.0f}, // fixed mode
    };
    for (size_t i = 0; i < sizeof(formulaCases) / sizeof(formulaCases[0]); ++i) {
        const AdaptiveExpect& tc = formulaCases[i];
        SpatialFilterParams p{};
        p.descreen = tc.descreen;
        p.sharpenEnabled = tc.usm > 0.0f;
        p.sharpenAmount = tc.usm;
        p.scaleAdaptive = tc.adaptive;
        const ScaleAdaptiveSpatialResult res = resolveScaleAdaptiveSpatial(tc.sw, tc.sh, tc.dw, tc.dh, p);
        const bool ok = (fabs(res.effSigma - tc.expSigma) < 1.0e-6) &&
                        (fabsf(res.effUsmAmount - tc.expUsm) < 1.0e-6f) &&
                        (res.hasDescreen == (tc.expSigma >= 0.30)) &&
                        (res.hasUsm == (tc.expUsm > 0.0f));
        if (!ok) {
            printf("  FAIL formula[%zu]: got sigma=%.6f usm=%.2f, exp sigma=%.6f usm=%.2f\n",
                   i, res.effSigma, res.effUsmAmount, tc.expSigma, tc.expUsm);
            ++failures;
        }
    }

    // Golden JSON `scaleAdaptiveCases` formula + raster rgbaHex parity (B4-5 cross-language lock).
    if (const JsonValue* jsonCases = root ? root->get("scaleAdaptiveCases") : nullptr) {
        if (jsonCases->type == JSON_ARRAY) {
            const JsonValue* spIn = root->get("spatialInput");
            int32_t spInW = 0;
            int32_t spInH = 0;
            UniqueBuf<uint8_t> spSrcPremul;
            if (spIn) {
                spInW = static_cast<int32_t>(spIn->get("width") ? spIn->get("width")->asNumber(0.0) : 0.0);
                spInH = static_cast<int32_t>(spIn->get("height") ? spIn->get("height")->asNumber(0.0) : 0.0);
                const JsonValue* spHex = spIn->get("rgbaHex");
                UniqueBuf<uint8_t> spStraight;
                if (spHex && spInW > 0 && spInH > 0 &&
                    decodeHexBytes(spHex->asString(), spHex->strLen, &spStraight) &&
                    spStraight.size() == static_cast<size_t>(spInW) * static_cast<size_t>(spInH) * 4u) {
                    spSrcPremul = UniqueBuf<uint8_t>::make(spStraight.size());
                    if (spSrcPremul) {
                        straightToPremulRgba(
                            spStraight.data(),
                            spSrcPremul.data(),
                            static_cast<size_t>(spInW) * static_cast<size_t>(spInH));
                    }
                }
            }

            size_t rasterChecked = 0;
            for (size_t i = 0; i < jsonCases->count; ++i) {
                const JsonValue* tc = jsonCases->at(i);
                if (!tc) continue;
                const char* id = tc->get("id") ? tc->get("id")->asString("case") : "case";
                const int32_t sw = tc->get("srcW") ? static_cast<int32_t>(tc->get("srcW")->asNumber(1000.0)) : 1000;
                const int32_t sh = tc->get("srcH") ? static_cast<int32_t>(tc->get("srcH")->asNumber(1000.0)) : 1000;
                const int32_t dw = tc->get("dstW") ? static_cast<int32_t>(tc->get("dstW")->asNumber(1000.0)) : 1000;
                const int32_t dh = tc->get("dstH") ? static_cast<int32_t>(tc->get("dstH")->asNumber(1000.0)) : 1000;
                SpatialFilterParams p{};
                p.kernel = parseKernelName(
                    tc->get("interpolation") ? tc->get("interpolation")->asString("mitchell") : "mitchell");
                p.descreen = tc->get("descreen") ? static_cast<float>(tc->get("descreen")->asNumber(0.0)) : 0.0f;
                p.sharpenAmount = tc->get("usmAmount") ? static_cast<float>(tc->get("usmAmount")->asNumber(0.0)) : 0.0f;
                p.sharpenEnabled = p.sharpenAmount > 0.0f;
                p.sharpenRadius = tc->get("usmRadius") ? static_cast<float>(tc->get("usmRadius")->asNumber(1.2)) : 1.2f;
                p.sharpenThreshold = tc->get("usmThreshold") ? static_cast<float>(tc->get("usmThreshold")->asNumber(4.0)) : 4.0f;
                p.scaleAdaptive = tc->get("scaleAdaptive") ? tc->get("scaleAdaptive")->asBool(true) : true;
                const double expSigma = tc->get("expectedEffSigma") ? tc->get("expectedEffSigma")->asNumber(0.0) : 0.0;
                const JsonValue* usmField = tc->get("expectedEffUSM") ? tc->get("expectedEffUSM") : tc->get("expectedEffUsmAmount");
                const double expUsm = usmField ? usmField->asNumber(0.0) : 0.0;
                const ScaleAdaptiveSpatialResult res = resolveScaleAdaptiveSpatial(sw, sh, dw, dh, p);
                bool ok = (fabs(res.effSigma - expSigma) < 1.0e-6) &&
                          (fabs(static_cast<double>(res.effUsmAmount) - expUsm) < 1.0e-6);
                if (const JsonValue* expHasDescreen = tc->get("expectedHasDescreen")) {
                    ok = ok && (res.hasDescreen == expHasDescreen->asBool(false));
                }

                const JsonValue* expHex = tc->get("rgbaHex");
                if (expHex && expHex->type == JSON_STRING) {
                    ++rasterChecked;
                    const size_t dstPixels = static_cast<size_t>(dw) * static_cast<size_t>(dh);
                    UniqueBuf<uint8_t> expStraight;
                    bool rasterOk = false;
                    ImageDiffStats stats{};
                    if (spSrcPremul && sw == spInW && sh == spInH &&
                        decodeHexBytes(expHex->asString(), expHex->strLen, &expStraight) &&
                        expStraight.size() == dstPixels * 4u) {
                        UniqueBuf<uint8_t> expPremul = UniqueBuf<uint8_t>::make(dstPixels * 4u);
                        UniqueBuf<uint8_t> actual = UniqueBuf<uint8_t>::make(dstPixels * 4u);
                        if (expPremul && actual) {
                            straightToPremulRgba(expStraight.data(), expPremul.data(), dstPixels);
                            const FilterStatus st = runSpatialFilter(
                                spSrcPremul.data(), sw, sh, sw * 4,
                                actual.data(), dw, dh, dw * 4,
                                p);
                            stats = comparePremulImages(actual.data(), expPremul.data(), dstPixels);
                            rasterOk = (st == FILTER_OK &&
                                        stats.maxAbsDiff <= 2 &&
                                        stats.psnrDb >= 48.0 &&
                                        stats.premulViolations == 0 &&
                                        stats.transparentBleedCount == 0);
                        }
                    }
                    ok = ok && rasterOk;
                    printf("  golden scaleAdaptive %-28s: sigma=%.6f usm=%.1f maxDiff=%d PSNR=%6.2f dB %s\n",
                           id, res.effSigma, res.effUsmAmount, stats.maxAbsDiff, stats.psnrDb, ok ? "PASS" : "FAIL");
                } else {
                    printf("  golden scaleAdaptive %-28s: sigma=%.6f usm=%.1f %s\n",
                           id, res.effSigma, res.effUsmAmount, ok ? "PASS" : "FAIL");
                }
                if (!ok) ++failures;
            }
            if (rasterChecked < 7) {
                printf("  FAIL: expected >= 7 scaleAdaptiveCases with rgbaHex raster parity, got %zu\n", rasterChecked);
                ++failures;
            }
        }
    }

    // 2. B4-1: Mid-res 1200x1600 near-1:1 protection (r=1.00 exact 0 LSB fast copy; r=0.88 == pure Mitchell 0 LSB).
    {
        const int32_t w = 1200, h = 1600;
        const size_t nPix = static_cast<size_t>(w) * static_cast<size_t>(h);
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(nPix * 4u);
        buildThreeZoneSharpnessTarget(src.data(), w, h);

        SpatialFilterParams adaptiveP{};
        adaptiveP.kernel = KERNEL_MITCHELL;
        adaptiveP.descreen = 25.0f;
        adaptiveP.sharpenEnabled = true;
        adaptiveP.sharpenAmount = 40.0f;
        adaptiveP.sharpenRadius = 1.2f;
        adaptiveP.sharpenThreshold = 4.0f;
        adaptiveP.scaleAdaptive = true;

        UniqueBuf<uint8_t> out100 = UniqueBuf<uint8_t>::make(nPix * 4u);
        const FilterStatus s100 = runSpatialFilter(src.data(), w, h, w * 4, out100.data(), w, h, w * 4, adaptiveP);
        const ImageDiffStats d100 = comparePremulImages(out100.data(), src.data(), nPix);
        const bool ok100 = (s100 == FILTER_OK && d100.maxAbsDiff == 0);

        const int32_t dw88 = 1056, dh88 = 1408; // r = 0.88
        const size_t nPix88 = static_cast<size_t>(dw88) * static_cast<size_t>(dh88);
        UniqueBuf<uint8_t> out88Adapt = UniqueBuf<uint8_t>::make(nPix88 * 4u);
        UniqueBuf<uint8_t> out88Pure = UniqueBuf<uint8_t>::make(nPix88 * 4u);

        SpatialFilterParams pureMitchell{};
        pureMitchell.kernel = KERNEL_MITCHELL;
        pureMitchell.descreen = 0.0f;
        pureMitchell.sharpenEnabled = false;
        pureMitchell.scaleAdaptive = false;

        const FilterStatus s88A = runSpatialFilter(src.data(), w, h, w * 4, out88Adapt.data(), dw88, dh88, dw88 * 4, adaptiveP);
        const FilterStatus s88P = runSpatialFilter(src.data(), w, h, w * 4, out88Pure.data(), dw88, dh88, dw88 * 4, pureMitchell);
        const ImageDiffStats d88 = comparePremulImages(out88Adapt.data(), out88Pure.data(), nPix88);
        const bool ok88 = (s88A == FILTER_OK && s88P == FILTER_OK && d88.maxAbsDiff == 0);

        printf("  B4-1 near-1:1 protection (1200x1600)   : r=1.00 diff=%d, r=0.88 vs pureMitchell diff=%d %s\n",
               d100.maxAbsDiff, d88.maxAbsDiff, (ok100 && ok88) ? "PASS" : "FAIL");
        if (!ok100 || !ok88) ++failures;
    }

    // 3. B4-2 & B4-3: High-res 2400x3200 -> 1128x1504 (r=0.47) sharpness & moire suppression gate.
    {
        const int32_t sw = 2400, sh = 3200;
        const int32_t dw = 1128, dh = 1504; // r = 0.47
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(sw) * static_cast<size_t>(sh) * 4u);
        buildThreeZoneSharpnessTarget(src.data(), sw, sh);

        const size_t dstBytes = static_cast<size_t>(dw) * static_cast<size_t>(dh) * 4u;
        UniqueBuf<uint8_t> outAdapt = UniqueBuf<uint8_t>::make(dstBytes);
        UniqueBuf<uint8_t> outPureMitchell = UniqueBuf<uint8_t>::make(dstBytes);
        UniqueBuf<uint8_t> outCatmull = UniqueBuf<uint8_t>::make(dstBytes);
        UniqueBuf<uint8_t> outLanczos = UniqueBuf<uint8_t>::make(dstBytes);

        SpatialFilterParams pAdapt{};
        pAdapt.kernel = KERNEL_MITCHELL;
        pAdapt.descreen = 25.0f;
        pAdapt.sharpenEnabled = true;
        pAdapt.sharpenAmount = 40.0f;
        pAdapt.sharpenRadius = 1.2f;
        pAdapt.sharpenThreshold = 4.0f;
        pAdapt.scaleAdaptive = true;

        SpatialFilterParams pPure{};
        pPure.kernel = KERNEL_MITCHELL;
        pPure.scaleAdaptive = false;

        SpatialFilterParams pCatmull{};
        pCatmull.kernel = KERNEL_BICUBIC;
        pCatmull.scaleAdaptive = false;

        SpatialFilterParams pLanczos{};
        pLanczos.kernel = KERNEL_LANCZOS3;
        pLanczos.scaleAdaptive = false;

        const FilterStatus s1 = runSpatialFilter(src.data(), sw, sh, sw * 4, outAdapt.data(), dw, dh, dw * 4, pAdapt);
        const FilterStatus s2 = runSpatialFilter(src.data(), sw, sh, sw * 4, outPureMitchell.data(), dw, dh, dw * 4, pPure);
        const FilterStatus s3 = runSpatialFilter(src.data(), sw, sh, sw * 4, outCatmull.data(), dw, dh, dw * 4, pCatmull);
        const FilterStatus s4 = runSpatialFilter(src.data(), sw, sh, sw * 4, outLanczos.data(), dw, dh, dw * 4, pLanczos);

        const ZoneAMetrics mAdapt = measureZoneAMetrics(outAdapt.data(), dw, dh);
        const ZoneAMetrics mPure = measureZoneAMetrics(outPureMitchell.data(), dw, dh);

        const ZoneBMetrics bAdapt = measureZoneBMetrics(outAdapt.data(), dw, dh);
        const ZoneBMetrics bCatmull = measureZoneBMetrics(outCatmull.data(), dw, dh);
        const ZoneBMetrics bLanczos = measureZoneBMetrics(outLanczos.data(), dw, dh);

        // Also test r = 0.35 (840x1120) where 3x3 screentone aliases right into low-frequency 8x8 bands.
        const int32_t dw35 = 840, dh35 = 1120;
        const size_t dst35Bytes = static_cast<size_t>(dw35) * static_cast<size_t>(dh35) * 4u;
        UniqueBuf<uint8_t> out35Adapt = UniqueBuf<uint8_t>::make(dst35Bytes);
        UniqueBuf<uint8_t> out35Catmull = UniqueBuf<uint8_t>::make(dst35Bytes);
        UniqueBuf<uint8_t> out35Lanczos = UniqueBuf<uint8_t>::make(dst35Bytes);
        const FilterStatus s35a = runSpatialFilter(src.data(), sw, sh, sw * 4, out35Adapt.data(), dw35, dh35, dw35 * 4, pAdapt);
        const FilterStatus s35c = runSpatialFilter(src.data(), sw, sh, sw * 4, out35Catmull.data(), dw35, dh35, dw35 * 4, pCatmull);
        const FilterStatus s35l = runSpatialFilter(src.data(), sw, sh, sw * 4, out35Lanczos.data(), dw35, dh35, dw35 * 4, pLanczos);
        const ZoneBMetrics b35Adapt = measureZoneBMetrics(out35Adapt.data(), dw35, dh35);
        const ZoneBMetrics b35Catmull = measureZoneBMetrics(out35Catmull.data(), dw35, dh35);
        const ZoneBMetrics b35Lanczos = measureZoneBMetrics(out35Lanczos.data(), dw35, dh35);

        // Zone C: Smooth gradient monotonicity check in interior.
        int32_t maxGradErr = 0;
        const int32_t gradY = (dh * 5) / 6;
        const uint8_t* gradRow = outAdapt.data() + static_cast<size_t>(gradY) * static_cast<size_t>(dw) * 4u;
        for (int32_t x = 16; x < dw - 16; ++x) {
            const double expected = (static_cast<double>(x) * 255.0) / static_cast<double>(dw - 1);
            const int32_t err = abs(static_cast<int32_t>(gradRow[static_cast<size_t>(x) * 4u]) -
                                    static_cast<int32_t>(floor(expected + 0.5)));
            if (err > maxGradErr) maxGradErr = err;
        }

        const bool b42Ok = (s1 == FILTER_OK && s2 == FILTER_OK &&
                            mAdapt.strokeP10Luma <= 18.0 &&
                            mAdapt.edgeP95Grad >= 0.92 * mPure.edgeP95Grad &&
                            maxGradErr <= 2);
        const bool b43Ok = (s3 == FILTER_OK && s4 == FILTER_OK &&
                            s35a == FILTER_OK && s35c == FILTER_OK && s35l == FILTER_OK &&
                            bAdapt.pixelRippleStd <= 0.75 * bCatmull.pixelRippleStd &&
                            bAdapt.pixelRippleStd <= 0.75 * bLanczos.pixelRippleStd &&
                            b35Adapt.rightBlock8Std <= 0.75 * b35Catmull.rightBlock8Std &&
                            b35Adapt.rightBlock8Std <= 0.75 * b35Lanczos.rightBlock8Std);

        printf("  B4-2 high-res text sharpness (r=0.47)  : strokeP10=%.1f (<=18) edgeP95=%.1f vs pure=%.1f (ratio=%.3f) gradErr=%d %s\n",
               mAdapt.strokeP10Luma,
               mAdapt.edgeP95Grad,
               mPure.edgeP95Grad,
               mPure.edgeP95Grad > 0.0 ? mAdapt.edgeP95Grad / mPure.edgeP95Grad : 0.0,
               maxGradErr,
               b42Ok ? "PASS" : "FAIL");
        printf("  B4-3 halftone moire suppression        : r0.47 ripple=%.2f vs cat=%.2f(%.2fx) lan=%.2f(%.2fx) | r0.35 beat8=%.2f vs cat=%.2f(%.2fx) lan=%.2f(%.2fx) %s\n",
               bAdapt.pixelRippleStd,
               bCatmull.pixelRippleStd,
               bCatmull.pixelRippleStd > 0.0 ? bAdapt.pixelRippleStd / bCatmull.pixelRippleStd : 0.0,
               bLanczos.pixelRippleStd,
               bLanczos.pixelRippleStd > 0.0 ? bAdapt.pixelRippleStd / bLanczos.pixelRippleStd : 0.0,
               b35Adapt.rightBlock8Std,
               b35Catmull.rightBlock8Std,
               b35Catmull.rightBlock8Std > 0.0 ? b35Adapt.rightBlock8Std / b35Catmull.rightBlock8Std : 0.0,
               b35Lanczos.rightBlock8Std,
               b35Lanczos.rightBlock8Std > 0.0 ? b35Adapt.rightBlock8Std / b35Lanczos.rightBlock8Std : 0.0,
               b43Ok ? "PASS" : "FAIL");

        if (!b42Ok || !b43Ok) ++failures;
    }

    // 4. Webtoon strip overrideScaleRatio seam lock under scaleAdaptive=true.
    {
        const int32_t srcW = 192, srcH = 240, dstW = 128, dstH = 160; // r = 0.6667 (transition zone!)
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW * srcH * 4));
        buildSyntheticMangaStrip(src.data(), srcW, srcH);

        SpatialFilterParams p{};
        p.descreen = 25.0f;
        p.kernel = KERNEL_MITCHELL;
        p.sharpenEnabled = true;
        p.sharpenAmount = 45.0f;
        p.sharpenRadius = 1.2f;
        p.sharpenThreshold = 4.0f;
        p.scaleAdaptive = true;
        p.overrideScaleRatio = static_cast<double>(dstW) / static_cast<double>(srcW);

        UniqueBuf<uint8_t> fullDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));
        UniqueBuf<uint8_t> stitched = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW * dstH * 4));

        const FilterStatus sFull = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, fullDst.data(), dstW, dstH, dstW * 4, p);

        SpatialFilterParams pTop = p;
        pTop.subrectTop = 0.0;
        pTop.subrectBottom = 180.0;
        const FilterStatus sTop = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, stitched.data(), dstW, 120, dstW * 4, pTop);

        SpatialFilterParams pBot = p;
        pBot.subrectTop = 180.0;
        pBot.subrectBottom = 240.0;
        const FilterStatus sBot = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitched.data() + static_cast<size_t>(120 * dstW * 4), dstW, 40, dstW * 4, pBot);

        const ImageDiffStats seamDiff = comparePremulImages(
            stitched.data() + static_cast<size_t>(118 * dstW * 4),
            fullDst.data() + static_cast<size_t>(118 * dstW * 4),
            static_cast<size_t>(4 * dstW));
        const bool ok = (sFull == FILTER_OK && sTop == FILTER_OK && sBot == FILTER_OK && seamDiff.maxAbsDiff <= 1);
        printf("  B4-4 webtoon overrideScaleRatio seam   : seamMaxDiff=%d %s\n",
               seamDiff.maxAbsDiff, ok ? "PASS" : "FAIL");
        if (!ok) ++failures;
    }

    return failures;
}

// ---------------------------------------------------------------------------
// M2-P1-Quality: B4 Furigana micro-doublet, knife-edge W_10_90, anti-halo,
// 800x3600 webtoon seam, 200 odd-prime geometry parity, and 50-round
// core_arena cancel+reentry zero-leak probes.
// ---------------------------------------------------------------------------

size_t queryCurrentAllocatedBytes() noexcept {
#if defined(MA_HAS_ASAN)
    return __sanitizer_get_current_allocated_bytes();
#elif defined(__GLIBC__)
    return mallinfo2().uordblks;
#else
    return 0u;
#endif
}

struct FuriganaDoubletSpecC {
    char name[32];
    uint8_t bg;
    int32_t strokeW;
    int32_t gap;
    bool horizontal;
    double stroke1Pos;
    double stroke2Pos;
    double valleyPos;
    int32_t spanStart;
    int32_t spanEnd;
};

struct KnifeEdgeSpecC {
    char name[32];
    uint8_t loVal;
    uint8_t hiVal;
    bool horizontal;
    double slant;
    double edgePos;
    int32_t spanStart;
    int32_t spanEnd;
};

struct KnifeEdgeMetricsC {
    double w1090 = 99.0;
    double overshoot = 0.0;
    double undershoot = 0.0;
    double outerOvershoot = 0.0;
    double outerUndershoot = 0.0;
};

void fillGrayRectRgba(uint8_t* rgba, int32_t w, int32_t h, int32_t x0, int32_t y0, int32_t x1, int32_t y1, uint8_t v) noexcept {
    x0 = clampVal<int32_t>(x0, 0, w);
    x1 = clampVal<int32_t>(x1, 0, w);
    y0 = clampVal<int32_t>(y0, 0, h);
    y1 = clampVal<int32_t>(y1, 0, h);
    for (int32_t y = y0; y < y1; ++y) {
        uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
        for (int32_t x = x0; x < x1; ++x) {
            row[static_cast<size_t>(x) * 4u + 0] = v;
            row[static_cast<size_t>(x) * 4u + 1] = v;
            row[static_cast<size_t>(x) * 4u + 2] = v;
            row[static_cast<size_t>(x) * 4u + 3] = 255u;
        }
    }
}

void buildExtendedB4ZoneAChartC(
    uint8_t* rgba,
    int32_t w,
    int32_t h,
    FuriganaDoubletSpecC outDoublets[16],
    KnifeEdgeSpecC outEdges[4]) noexcept {
    fillGrayRectRgba(rgba, w, h, 0, 0, w, h, 255u);
    const int32_t combos[4][2] = {{1, 2}, {1, 3}, {2, 2}, {2, 3}};
    struct RowCfg { uint8_t bg; bool horizontal; const char* tag; };
    const RowCfg rows[4] = {
        {255u, false, "w255_V"},
        {255u, true, "w255_H"},
        {232u, false, "g232_V"},
        {232u, true, "g232_H"},
    };
    const int32_t margin = 24;
    const int32_t gridH = (h * 5) / 8;
    const int32_t cellW = (w - 2 * margin) / 4;
    const int32_t cellH = (gridH - margin) / 4;

    int32_t dIdx = 0;
    for (int32_t ri = 0; ri < 4; ++ri) {
        for (int32_t ci = 0; ci < 4; ++ci) {
            const int32_t x0 = margin + ci * cellW + 8;
            const int32_t y0 = margin + ri * cellH + 8;
            const int32_t x1 = margin + (ci + 1) * cellW - 8;
            const int32_t y1 = margin + (ri + 1) * cellH - 8;
            fillGrayRectRgba(rgba, w, h, x0, y0, x1, y1, rows[ri].bg);
            const int32_t sw = combos[ci][0];
            const int32_t gap = combos[ci][1];
            const int32_t totalSpan = sw * 2 + gap;

            FuriganaDoubletSpecC sp{};
            snprintf(sp.name, sizeof(sp.name), "%s_%dpx_g%d", rows[ri].tag, sw, gap);
            sp.bg = rows[ri].bg;
            sp.strokeW = sw;
            sp.gap = gap;
            sp.horizontal = rows[ri].horizontal;
            if (!rows[ri].horizontal) {
                const int32_t sx1 = x0 + ((x1 - x0) - totalSpan) / 2;
                const int32_t sx2 = sx1 + sw + gap;
                const int32_t syStart = y0 + 16;
                const int32_t syEnd = y1 - 16;
                fillGrayRectRgba(rgba, w, h, sx1, syStart, sx1 + sw, syEnd, 0u);
                fillGrayRectRgba(rgba, w, h, sx2, syStart, sx2 + sw, syEnd, 0u);
                sp.stroke1Pos = static_cast<double>(sx1) + static_cast<double>(sw) * 0.5;
                sp.stroke2Pos = static_cast<double>(sx2) + static_cast<double>(sw) * 0.5;
                sp.valleyPos = static_cast<double>(sx1 + sw) + static_cast<double>(gap) * 0.5;
                sp.spanStart = syStart + 8;
                sp.spanEnd = syEnd - 8;
            } else {
                const int32_t sy1 = y0 + ((y1 - y0) - totalSpan) / 2;
                const int32_t sy2 = sy1 + sw + gap;
                const int32_t sxStart = x0 + 16;
                const int32_t sxEnd = x1 - 16;
                fillGrayRectRgba(rgba, w, h, sxStart, sy1, sxEnd, sy1 + sw, 0u);
                fillGrayRectRgba(rgba, w, h, sxStart, sy2, sxEnd, sy2 + sw, 0u);
                sp.stroke1Pos = static_cast<double>(sy1) + static_cast<double>(sw) * 0.5;
                sp.stroke2Pos = static_cast<double>(sy2) + static_cast<double>(sw) * 0.5;
                sp.valleyPos = static_cast<double>(sy1 + sw) + static_cast<double>(gap) * 0.5;
                sp.spanStart = sxStart + 8;
                sp.spanEnd = sxEnd - 8;
            }
            outDoublets[dIdx++] = sp;
        }
    }

    const int32_t edgeTop = gridH + 16;
    const int32_t edgeBot = h - margin;
    const int32_t edgeCellW = (w - 2 * margin) / 4;
    struct EdgeCfg { const char* name; uint8_t lo; uint8_t hi; bool horizontal; double slant; };
    const EdgeCfg eDefs[4] = {
        {"edge_0_255_V", 0u, 255u, false, 0.0},
        {"edge_32_224_V", 32u, 224u, false, 1.0 / 16.0},
        {"edge_0_255_H", 0u, 255u, true, 0.0},
        {"edge_32_224_H", 32u, 224u, true, 1.0 / 16.0},
    };
    for (int32_t i = 0; i < 4; ++i) {
        const int32_t x0 = margin + i * edgeCellW + 8;
        const int32_t x1 = margin + (i + 1) * edgeCellW - 8;
        KnifeEdgeSpecC es{};
        snprintf(es.name, sizeof(es.name), "%s", eDefs[i].name);
        es.loVal = eDefs[i].lo;
        es.hiVal = eDefs[i].hi;
        es.horizontal = eDefs[i].horizontal;
        es.slant = eDefs[i].slant;
        if (!eDefs[i].horizontal) {
            const double midX = static_cast<double>(x0 + x1) * 0.5;
            const int32_t span0 = edgeTop + 16;
            const int32_t span1 = edgeBot - 16;
            for (int32_t y = edgeTop; y < edgeBot; ++y) {
                uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
                const double ex = midX + eDefs[i].slant * static_cast<double>(y - span0);
                for (int32_t x = x0; x < x1; ++x) {
                    const uint8_t v = (static_cast<double>(x) + 0.5 < ex) ? eDefs[i].lo : eDefs[i].hi;
                    row[static_cast<size_t>(x) * 4u + 0] = v;
                    row[static_cast<size_t>(x) * 4u + 1] = v;
                    row[static_cast<size_t>(x) * 4u + 2] = v;
                    row[static_cast<size_t>(x) * 4u + 3] = 255u;
                }
            }
            es.edgePos = midX;
            es.spanStart = span0;
            es.spanEnd = span1;
        } else {
            const double midY = static_cast<double>(edgeTop + edgeBot) * 0.5;
            const int32_t span0 = x0 + 16;
            const int32_t span1 = x1 - 16;
            for (int32_t y = edgeTop; y < edgeBot; ++y) {
                uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
                for (int32_t x = x0; x < x1; ++x) {
                    const double ey = midY + eDefs[i].slant * static_cast<double>(x - span0);
                    const uint8_t v = (static_cast<double>(y) + 0.5 < ey) ? eDefs[i].lo : eDefs[i].hi;
                    row[static_cast<size_t>(x) * 4u + 0] = v;
                    row[static_cast<size_t>(x) * 4u + 1] = v;
                    row[static_cast<size_t>(x) * 4u + 2] = v;
                    row[static_cast<size_t>(x) * 4u + 3] = 255u;
                }
            }
            es.edgePos = midY;
            es.spanStart = span0;
            es.spanEnd = span1;
        }
        outEdges[i] = es;
    }
}

inline double sampleLumaRgba(const uint8_t* rgba, int32_t w, int32_t x, int32_t y) noexcept {
    const uint8_t* p = rgba + (static_cast<size_t>(y) * static_cast<size_t>(w) + static_cast<size_t>(x)) * 4u;
    return 0.2126 * static_cast<double>(p[0]) +
           0.7152 * static_cast<double>(p[1]) +
           0.0722 * static_cast<double>(p[2]);
}

double measureFuriganaValleyModulationC(
    const uint8_t* rgba,
    int32_t w,
    int32_t h,
    const FuriganaDoubletSpecC& sp,
    double scaleX,
    double scaleY) noexcept {
    const double scaleCross = sp.horizontal ? scaleY : scaleX;
    const double scaleAlong = sp.horizontal ? scaleX : scaleY;
    const int32_t maxCross = (sp.horizontal ? h : w) - 1;
    const int32_t maxAlong = (sp.horizontal ? w : h) - 1;

    const int32_t a0 = clampVal<int32_t>(static_cast<int32_t>(ceil(static_cast<double>(sp.spanStart) * scaleAlong)) + 2, 0, maxAlong);
    const int32_t a1 = clampVal<int32_t>(static_cast<int32_t>(floor(static_cast<double>(sp.spanEnd) * scaleAlong)) - 2, a0 + 1, maxAlong + 1);
    if (a1 <= a0) return 0.0;

    const double c1 = sp.stroke1Pos * scaleCross;
    const double c2 = sp.stroke2Pos * scaleCross;
    const double pitchDst = fabs(c2 - c1);
    const int32_t winHalf = static_cast<int32_t>(ceil(pitchDst)) + 4;
    const int32_t midDst = static_cast<int32_t>(floor(sp.valleyPos * scaleCross + 0.5));
    const int32_t p0 = clampVal<int32_t>(midDst - winHalf, 0, maxCross);
    const int32_t p1 = clampVal<int32_t>(midDst + winHalf, p0 + 2, maxCross);
    const int32_t plen = p1 - p0 + 1;

    UniqueBuf<double> profile = UniqueBuf<double>::make(static_cast<size_t>(plen));
    for (int32_t idx = 0; idx < plen; ++idx) {
        const int32_t pos = p0 + idx;
        double sum = 0.0;
        for (int32_t a = a0; a < a1; ++a) {
            sum += sp.horizontal ? sampleLumaRgba(rgba, w, a, pos) : sampleLumaRgba(rgba, w, pos, a);
        }
        profile[static_cast<size_t>(idx)] = sum / static_cast<double>(a1 - a0);
    }

    const int32_t searchRad = maxVal<int32_t>(1, static_cast<int32_t>(ceil(pitchDst * 0.42)));
    int32_t idx1Center = clampVal<int32_t>(static_cast<int32_t>(floor(c1 - 0.5 + 0.5)) - p0, 0, plen - 1);
    int32_t idx2Center = clampVal<int32_t>(static_cast<int32_t>(floor(c2 - 0.5 + 0.5)) - p0, 0, plen - 1);
    if (idx2Center <= idx1Center + 1) {
        idx1Center = clampVal<int32_t>(static_cast<int32_t>(floor(c1 - 0.5)) - p0, 0, plen - 2);
        idx2Center = clampVal<int32_t>(static_cast<int32_t>(ceil(c2 - 0.5)) - p0, idx1Center + 2, plen - 1);
    }

    int32_t minIdx1 = idx1Center;
    double minVal1 = 256.0;
    for (int32_t i = maxVal<int32_t>(0, idx1Center - searchRad); i <= minVal<int32_t>(idx2Center - 1, idx1Center + searchRad); ++i) {
        if (profile[static_cast<size_t>(i)] < minVal1) {
            minVal1 = profile[static_cast<size_t>(i)];
            minIdx1 = i;
        }
    }
    int32_t minIdx2 = idx2Center;
    double minVal2 = 256.0;
    for (int32_t i = maxVal<int32_t>(minIdx1 + 1, idx2Center - searchRad); i <= minVal<int32_t>(plen - 1, idx2Center + searchRad); ++i) {
        if (profile[static_cast<size_t>(i)] < minVal2) {
            minVal2 = profile[static_cast<size_t>(i)];
            minIdx2 = i;
        }
    }
    if (minIdx2 <= minIdx1 + 1) return 0.0;
    double valleyVal = -1.0;
    for (int32_t i = minIdx1 + 1; i < minIdx2; ++i) {
        if (profile[static_cast<size_t>(i)] > valleyVal) {
            valleyVal = profile[static_cast<size_t>(i)];
        }
    }
    const double iCore = 0.5 * (minVal1 + minVal2);
    const double denom = maxVal<double>(1.0, static_cast<double>(sp.bg) - iCore);
    return (valleyVal - iCore) / denom;
}

KnifeEdgeMetricsC measureKnifeEdgeC(
    const uint8_t* rgba,
    int32_t w,
    int32_t h,
    const KnifeEdgeSpecC& ed,
    double scaleX,
    double scaleY) noexcept {
    const double scaleCross = ed.horizontal ? scaleY : scaleX;
    const double scaleAlong = ed.horizontal ? scaleX : scaleY;
    const int32_t maxCross = (ed.horizontal ? h : w) - 1;
    const int32_t maxAlong = (ed.horizontal ? w : h) - 1;

    const int32_t a0 = clampVal<int32_t>(static_cast<int32_t>(ceil(static_cast<double>(ed.spanStart) * scaleAlong)) + 4, 0, maxAlong);
    const int32_t a1 = clampVal<int32_t>(static_cast<int32_t>(floor(static_cast<double>(ed.spanEnd) * scaleAlong)) - 4, a0 + 1, maxAlong + 1);
    const double loF = static_cast<double>(ed.loVal);
    const double hiF = static_cast<double>(ed.hiVal);
    const double lvl10 = loF + 0.10 * (hiF - loF);
    const double lvl90 = loF + 0.90 * (hiF - loF);

    KnifeEdgeMetricsC m{};
    if (fabs(ed.slant) > 1.0e-6) {
        constexpr int32_t oversample = 8;
        constexpr int32_t halfRange = 12;
        constexpr int32_t numBins = halfRange * 2 * oversample;
        double binSum[numBins] = {0.0};
        int32_t binCnt[numBins] = {0};
        const double cosTheta = 1.0 / hypot(1.0, ed.slant * (scaleCross / scaleAlong));

        for (int32_t a = a0; a < a1; ++a) {
            const double srcAlong = (static_cast<double>(a) + 0.5) / scaleAlong;
            const double edgeCrossSrc = ed.edgePos + ed.slant * (srcAlong - static_cast<double>(ed.spanStart));
            const double edgeCrossDst = edgeCrossSrc * scaleCross;
            const int32_t cMin = clampVal<int32_t>(static_cast<int32_t>(floor(edgeCrossDst)) - halfRange, 0, maxCross);
            const int32_t cMax = clampVal<int32_t>(static_cast<int32_t>(ceil(edgeCrossDst)) + halfRange, cMin, maxCross);
            for (int32_t c = cMin; c <= cMax; ++c) {
                const double v = ed.horizontal ? sampleLumaRgba(rgba, w, a, c) : sampleLumaRgba(rgba, w, c, a);
                const double dist = ((static_cast<double>(c) + 0.5) - edgeCrossDst) * cosTheta;
                const int32_t binIdx = static_cast<int32_t>(floor((dist + static_cast<double>(halfRange)) * static_cast<double>(oversample)));
                if (binIdx >= 0 && binIdx < numBins) {
                    binSum[binIdx] += v;
                    ++binCnt[binIdx];
                }
            }
        }

        double ptD[numBins];
        double ptV[numBins];
        int32_t ptCount = 0;
        for (int32_t i = 0; i < numBins; ++i) {
            if (binCnt[i] > 0) {
                const double d = (static_cast<double>(i) + 0.5) / static_cast<double>(oversample) - static_cast<double>(halfRange);
                const double v = binSum[i] / static_cast<double>(binCnt[i]);
                ptD[ptCount] = d;
                ptV[ptCount] = v;
                ++ptCount;
                if (v - hiF > m.overshoot) m.overshoot = v - hiF;
                if (loF - v > m.undershoot) m.undershoot = loF - v;
                if (fabs(d) >= 2.0) {
                    if (v - hiF > m.outerOvershoot) m.outerOvershoot = v - hiF;
                    if (loF - v > m.outerUndershoot) m.outerUndershoot = loF - v;
                }
            }
        }
        bool has10 = false, has90 = false;
        double x10 = 0.0, x90 = 0.0;
        for (int32_t i = 0; i + 1 < ptCount; ++i) {
            if (!has10 && ptV[i] <= lvl10 && ptV[i + 1] >= lvl10 && ptV[i + 1] > ptV[i]) {
                x10 = ptD[i] + ((lvl10 - ptV[i]) / (ptV[i + 1] - ptV[i])) * (ptD[i + 1] - ptD[i]);
                has10 = true;
            }
            if (!has90 && ptV[i] <= lvl90 && ptV[i + 1] >= lvl90 && ptV[i + 1] > ptV[i]) {
                x90 = ptD[i] + ((lvl90 - ptV[i]) / (ptV[i + 1] - ptV[i])) * (ptD[i + 1] - ptD[i]);
                has90 = true;
            }
        }
        if (has10 && has90) m.w1090 = fabs(x90 - x10);
        return m;
    }

    const double edgeDst = ed.edgePos * scaleCross;
    const int32_t cMin = clampVal<int32_t>(static_cast<int32_t>(floor(edgeDst)) - 16, 0, maxCross);
    const int32_t cMax = clampVal<int32_t>(static_cast<int32_t>(ceil(edgeDst)) + 16, cMin + 4, maxCross);
    const int32_t plen = cMax - cMin + 1;
    UniqueBuf<double> profile = UniqueBuf<double>::make(static_cast<size_t>(plen));
    for (int32_t i = 0; i < plen; ++i) {
        const int32_t pos = cMin + i;
        double sum = 0.0;
        for (int32_t a = a0; a < a1; ++a) {
            sum += ed.horizontal ? sampleLumaRgba(rgba, w, a, pos) : sampleLumaRgba(rgba, w, pos, a);
        }
        profile[static_cast<size_t>(i)] = sum / static_cast<double>(a1 - a0);
    }
    bool has10 = false, has90 = false;
    double x10 = 0.0, x90 = 0.0;
    for (int32_t i = 0; i + 1 < plen; ++i) {
        const double v0 = profile[static_cast<size_t>(i)];
        const double v1 = profile[static_cast<size_t>(i + 1)];
        if (!has10 && v0 <= lvl10 && v1 >= lvl10 && v1 > v0) {
            x10 = static_cast<double>(i) + (lvl10 - v0) / (v1 - v0);
            has10 = true;
        }
        if (!has90 && v0 <= lvl90 && v1 >= lvl90 && v1 > v0) {
            x90 = static_cast<double>(i) + (lvl90 - v0) / (v1 - v0);
            has90 = true;
        }
    }
    if (has10 && has90) m.w1090 = fabs(x90 - x10);
    for (int32_t i = 0; i < plen; ++i) {
        const double v = profile[static_cast<size_t>(i)];
        if (v - hiF > m.overshoot) m.overshoot = v - hiF;
        if (loF - v > m.undershoot) m.undershoot = loF - v;
    }
    return m;
}

int testFuriganaKnifeEdgeAndHalo() noexcept {
    printf("[10/13] Testing B4 Furigana micro-doublet, knife-edge W_10_90, and anti-halo...\n");
    int failures = 0;
    const int32_t srcW = 1200, srcH = 1200;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u);
    FuriganaDoubletSpecC doublets[16];
    KnifeEdgeSpecC edges[4];
    buildExtendedB4ZoneAChartC(src.data(), srcW, srcH, doublets, edges);

    struct PresetDef { const char* name; float descreen; float usm; float radius; float threshold; bool isBalanced; };
    const PresetDef presets[2] = {
        {"crisp_bw", 25.0f, 40.0f, 1.15f, 4.0f, false},
        {"balanced", 20.0f, 30.0f, 1.10f, 4.0f, true},
    };
    const double ratios[4] = {1.00, 0.88, 0.72, 0.52};

    for (int32_t pi = 0; pi < 2; ++pi) {
        SpatialFilterParams p{};
        p.kernel = KERNEL_MITCHELL;
        p.descreen = presets[pi].descreen;
        p.sharpenEnabled = true;
        p.sharpenAmount = presets[pi].usm;
        p.sharpenRadius = presets[pi].radius;
        p.sharpenThreshold = presets[pi].threshold;
        p.scaleAdaptive = true;

        for (int32_t ri = 0; ri < 4; ++ri) {
            const double r = ratios[ri];
            const int32_t dstW = static_cast<int32_t>(floor(static_cast<double>(srcW) * r + 0.5));
            const int32_t dstH = static_cast<int32_t>(floor(static_cast<double>(srcH) * r + 0.5));
            UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u);
            const FilterStatus st = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, dst.data(), dstW, dstH, dstW * 4, p);
            const double scaleX = static_cast<double>(dstW) / static_cast<double>(srcW);
            const double scaleY = static_cast<double>(dstH) / static_cast<double>(srcH);

            double minMod = 2.0;
            int32_t checked = 0;
            bool ok = (st == FILTER_OK);
            for (int32_t di = 0; di < 16; ++di) {
                const double pitchDst = static_cast<double>(doublets[di].strokeW + doublets[di].gap) * r;
                if (pitchDst < 2.50) continue;
                const double mod = measureFuriganaValleyModulationC(dst.data(), dstW, dstH, doublets[di], scaleX, scaleY);
                ++checked;
                if (mod < minMod) minMod = mod;
                const double req = (r >= 0.85) ? 0.85 : 0.45;
                if (mod < req) {
                    printf("  FAIL ValleyMod [%s r=%.2f %s]: %.4f < %.2f\n", presets[pi].name, r, doublets[di].name, mod, req);
                    ok = false;
                }
            }
            if (checked == 0) ok = false;

            double maxW1090 = 0.0, bwHalo = 0.0, outerOver = 0.0, outerUnder = 0.0, peakOver = 0.0, peakUnder = 0.0;
            for (int32_t ei = 0; ei < 4; ++ei) {
                const KnifeEdgeMetricsC em = measureKnifeEdgeC(dst.data(), dstW, dstH, edges[ei], scaleX, scaleY);
                if (edges[ei].loVal == 0u && edges[ei].hiVal == 255u) {
                    bwHalo = maxVal(bwHalo, maxVal(em.overshoot, em.undershoot));
                    if (em.overshoot != 0.0 || em.undershoot != 0.0) ok = false;
                } else {
                    maxW1090 = maxVal(maxW1090, em.w1090);
                    outerOver = maxVal(outerOver, em.outerOvershoot);
                    outerUnder = maxVal(outerUnder, em.outerUndershoot);
                    peakOver = maxVal(peakOver, em.overshoot);
                    peakUnder = maxVal(peakUnder, em.undershoot);
                    const double maxWReq = (r >= 0.85) ? 1.35 : 1.65;
                    const double peakLim = (r >= 0.85) ? 6.0 : (presets[pi].isBalanced ? 9.5 : 12.0);
                    if (em.w1090 > maxWReq || em.outerOvershoot > 6.0 || em.outerUndershoot > 6.0 ||
                        em.overshoot > peakLim || em.undershoot > peakLim) {
                        printf("  FAIL KnifeEdge [%s r=%.2f %s]: W=%.3f outer=(+%.2f/-%.2f) peak=(+%.2f/-%.2f)\n",
                               presets[pi].name, r, edges[ei].name, em.w1090,
                               em.outerOvershoot, em.outerUndershoot, em.overshoot, em.undershoot);
                        ok = false;
                    }
                }
            }
            printf("  B4-Furigana [%-8s r=%.2f]: minMod=%.4f maxW=%.3fpx bwHalo=%.1f outer=(+%.2f/-%.2f) peak1px=(+%.2f/-%.2f) %s\n",
                   presets[pi].name, r, minMod, maxW1090, bwHalo, outerOver, outerUnder, peakOver, peakUnder, ok ? "PASS" : "FAIL");
            if (!ok) ++failures;
        }
    }
    return failures;
}

void buildWebtoon800x3600Rgba(uint8_t* rgba) noexcept {
    constexpr int32_t w = 800, h = 3600;
    for (int32_t y = 0; y < h; ++y) {
        int32_t phase = (y + 100) % 400;
        if (phase > 200) phase = 400 - phase;
        const double gy = 32.0 + 180.0 * static_cast<double>(phase) / 200.0;
        uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
        for (int32_t x = 0; x < w; ++x) {
            const double gx = 35.0 * static_cast<double>(x) / static_cast<double>(w - 1);
            const uint8_t v = roundClampU8D(gy + gx);
            row[static_cast<size_t>(x) * 4u + 0] = v;
            row[static_cast<size_t>(x) * 4u + 1] = v;
            row[static_cast<size_t>(x) * 4u + 2] = v;
            row[static_cast<size_t>(x) * 4u + 3] = 255u;
        }
    }
    auto drawLine = [&](double xStart, double slope, int32_t thickness) noexcept {
        constexpr double span = 430.0;
        for (int32_t y = 0; y < h; ++y) {
            const double fx = xStart + static_cast<double>(y) * slope;
            double m = fmod(fx - 340.0, span);
            if (m < 0.0) m += span;
            const int32_t ix = static_cast<int32_t>(floor(340.0 + m + 0.5));
            uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
            for (int32_t dt = 0; dt < thickness; ++dt) {
                const int32_t px = ix + dt;
                if (px >= 340 && px < 780) {
                    row[static_cast<size_t>(px) * 4u + 0] = 10u;
                    row[static_cast<size_t>(px) * 4u + 1] = 10u;
                    row[static_cast<size_t>(px) * 4u + 2] = 10u;
                    row[static_cast<size_t>(px) * 4u + 3] = 255u;
                }
            }
        }
    };
    constexpr double degToRad = 3.14159265358979323846 / 180.0;
    drawLine(360.0, tan(30.0 * degToRad), 1);
    drawLine(450.0, tan(45.0 * degToRad), 2);
    drawLine(560.0, tan(60.0 * degToRad), 3);
    drawLine(680.0, -tan(45.0 * degToRad), 2);
}

int testWebtoon800x3600Seam() noexcept {
    printf("[11/13] Testing 800x3600 webtoon 3x1200px seam (<= 1 LSB, grad ratio in [0.95, 1.05])...\n");
    constexpr int32_t srcW = 800, srcH = 3600, dstW = 400, dstH = 1800;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u);
    buildWebtoon800x3600Rgba(src.data());

    SpatialFilterParams p{};
    p.kernel = KERNEL_MITCHELL;
    p.descreen = 25.0f;
    p.sharpenEnabled = true;
    p.sharpenAmount = 40.0f;
    p.sharpenRadius = 1.15f;
    p.sharpenThreshold = 4.0f;
    p.scaleAdaptive = true;
    p.overrideScaleRatio = static_cast<double>(dstW) / static_cast<double>(srcW);

    UniqueBuf<uint8_t> fullDst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u);
    UniqueBuf<uint8_t> stitched = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u);
    const FilterStatus sFull = runSpatialFilter(src.data(), srcW, srcH, srcW * 4, fullDst.data(), dstW, dstH, dstW * 4, p);

    bool ok = (sFull == FILTER_OK);
    for (int32_t slice = 0; slice < 3; ++slice) {
        SpatialFilterParams ps = p;
        ps.subrectTop = static_cast<double>(slice * 1200);
        ps.subrectBottom = static_cast<double>((slice + 1) * 1200);
        const FilterStatus ss = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            stitched.data() + static_cast<size_t>(slice * 600) * static_cast<size_t>(dstW) * 4u,
            dstW, 600, dstW * 4, ps);
        if (ss != FILTER_OK) ok = false;
    }

    int32_t maxSeamDiff = 0;
    double worstGradRatio = 1.0;
    const int32_t seams[2] = {600, 1200};
    for (int32_t si = 0; si < 2; ++si) {
        const int32_t sy = seams[si];
        const ImageDiffStats sDiff = comparePremulImages(
            stitched.data() + static_cast<size_t>(sy - 2) * static_cast<size_t>(dstW) * 4u,
            fullDst.data() + static_cast<size_t>(sy - 2) * static_cast<size_t>(dstW) * 4u,
            static_cast<size_t>(4 * dstW));
        maxSeamDiff = maxVal(maxSeamDiff, sDiff.maxAbsDiff);

        auto rowMean = [&](int32_t y) noexcept -> double {
            double sum = 0.0;
            for (int32_t x = 20; x < 140; ++x) sum += sampleLumaRgba(stitched.data(), dstW, x, y);
            return sum / 120.0;
        };
        const double seamGrad = fabs(rowMean(sy) - rowMean(sy - 1));
        double adj[15];
        int32_t adjN = 0;
        for (int32_t dy = -8; dy <= 7; ++dy) {
            if (dy == -1) continue;
            adj[adjN++] = fabs(rowMean(sy + dy + 1) - rowMean(sy + dy));
        }
        sortPod(adj, static_cast<size_t>(adjN), [](double a, double b) noexcept { return a < b; });
        const double medGrad = adj[adjN / 2];
        const double ratio = medGrad > 1.0e-6 ? (seamGrad / medGrad) : 1.0;
        if (fabs(ratio - 1.0) > fabs(worstGradRatio - 1.0)) worstGradRatio = ratio;
        if (ratio < 0.95 || ratio > 1.05) ok = false;
    }
    if (maxSeamDiff > 1) ok = false;
    printf("  webtoon 800x3600->400x1800 (3x1200px) : maxSeamAbsDiff=%d (<=1), worstGradRatio=%.4f ([0.95,1.05]) %s\n",
           maxSeamDiff, worstGradRatio, ok ? "PASS" : "FAIL");
    return ok ? 0 : 1;
}

struct OddPrimeCaseC {
    int32_t srcW, srcH, dstW, dstH;
    ResizeKernel kernel;
    float descreen;
    float usm;
    int32_t seed;
};

void buildOddPrimeRgbaC(uint8_t* rgba, int32_t w, int32_t h, int32_t seed) noexcept {
    const double denX = static_cast<double>(maxVal<int32_t>(1, w - 1));
    const double denY = static_cast<double>(maxVal<int32_t>(1, h - 1));
    for (int32_t y = 0; y < h; ++y) {
        const double fy = static_cast<double>(y) / denY;
        uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(w) * 4u;
        for (int32_t x = 0; x < w; ++x) {
            const double fx = static_cast<double>(x) / denX;
            const uint32_t phase = static_cast<uint32_t>((x * 37 + y * 91 + seed * 131) & 0xFF);
            uint8_t r = roundClampU8D(30.0 + 180.0 * fx + 30.0 * sin(static_cast<double>(x + y + seed) * 0.35));
            uint8_t g = roundClampU8D(25.0 + 190.0 * fy + 25.0 * cos(static_cast<double>(x * 2 - y + seed) * 0.27));
            uint8_t b = roundClampU8D(40.0 + 140.0 * 0.5 * (fx + fy) + static_cast<double>(phase % 32u));
            if ((x + y + seed) % 17 == 0) {
                r = 18u; g = 22u; b = 26u;
            }
            row[static_cast<size_t>(x) * 4u + 0] = r;
            row[static_cast<size_t>(x) * 4u + 1] = g;
            row[static_cast<size_t>(x) * 4u + 2] = b;
            row[static_cast<size_t>(x) * 4u + 3] = 255u;
        }
    }
}

void referenceSpatialDoubleC(
    const uint8_t* src,
    int32_t srcW,
    int32_t srcH,
    uint8_t* out,
    int32_t dstW,
    int32_t dstH,
    const SpatialFilterParams& p) noexcept {
    const ScaleAdaptiveSpatialResult sa = resolveScaleAdaptiveSpatial(srcW, static_cast<double>(srcH), dstW, dstH, p);
    int32_t curW = srcW, curH = srcH;
    UniqueBuf<double> cur = UniqueBuf<double>::make(static_cast<size_t>(curW) * static_cast<size_t>(curH) * 3u);
    for (int32_t y = 0; y < curH; ++y) {
        for (int32_t x = 0; x < curW; ++x) {
            const size_t sOff = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x)) * 4u;
            const size_t dOff = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x)) * 3u;
            cur[dOff + 0] = static_cast<double>(src[sOff + 0]);
            cur[dOff + 1] = static_cast<double>(src[sOff + 1]);
            cur[dOff + 2] = static_cast<double>(src[sOff + 2]);
        }
    }

    if (sa.hasDescreen && sa.effSigma > 0.0) {
        const double sigma = maxVal(0.3, sa.effSigma);
        const int32_t rad = clampVal<int32_t>(static_cast<int32_t>(ceil(sigma * 2.5)), 1, 10);
        double k[21];
        double kSum = 0.0;
        for (int32_t i = -rad; i <= rad; ++i) {
            k[i + rad] = exp(-static_cast<double>(i * i) / (2.0 * sigma * sigma));
            kSum += k[i + rad];
        }
        for (int32_t i = 0; i < rad * 2 + 1; ++i) k[i] /= kSum;

        UniqueBuf<double> tmp = UniqueBuf<double>::make(cur.size());
        for (int32_t y = 0; y < curH; ++y) {
            for (int32_t x = 0; x < curW; ++x) {
                double r = 0.0, g = 0.0, b = 0.0;
                for (int32_t d = -rad; d <= rad; ++d) {
                    const int32_t sx = clampVal<int32_t>(x + d, 0, curW - 1);
                    const size_t o = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(sx)) * 3u;
                    const double wt = k[d + rad];
                    r += cur[o + 0] * wt; g += cur[o + 1] * wt; b += cur[o + 2] * wt;
                }
                const size_t o = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x)) * 3u;
                tmp[o + 0] = r; tmp[o + 1] = g; tmp[o + 2] = b;
            }
        }
        for (int32_t y = 0; y < curH; ++y) {
            for (int32_t x = 0; x < curW; ++x) {
                double r = 0.0, g = 0.0, b = 0.0;
                for (int32_t d = -rad; d <= rad; ++d) {
                    const int32_t sy = clampVal<int32_t>(y + d, 0, curH - 1);
                    const size_t o = (static_cast<size_t>(sy) * static_cast<size_t>(curW) + static_cast<size_t>(x)) * 3u;
                    const double wt = k[d + rad];
                    r += tmp[o + 0] * wt; g += tmp[o + 1] * wt; b += tmp[o + 2] * wt;
                }
                const size_t o = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x)) * 3u;
                cur[o + 0] = static_cast<double>(roundClampU8D(r));
                cur[o + 1] = static_cast<double>(roundClampU8D(g));
                cur[o + 2] = static_cast<double>(roundClampU8D(b));
            }
        }
    }

    auto evalW = [](double center, double coord, double scale, double ratio, ResizeKernel kn) noexcept -> double {
        if (kn == KERNEL_AREA) {
            const double rad = (scale + 1.0) * 0.5;
            const double w = minVal(minVal(scale, 1.0), rad - fabs(center - coord));
            return w > 0.0 ? w : 0.0;
        }
        return evaluateResizeKernel((center - coord) / ratio, kn);
    };
    auto compRad = [](double scale, ResizeKernel kn) noexcept -> int32_t {
        if (kn == KERNEL_AREA) {
            return clampVal<int32_t>(static_cast<int32_t>(ceil((scale + 1.0) * 0.5)), 1, 23);
        }
        return clampVal<int32_t>(static_cast<int32_t>(floor(resizeKernelSupport(kn) * maxVal(1.0, scale) + 0.5)), 1, 23);
    };

    if (curW != dstW || curH != dstH) {
        const double scaleX = static_cast<double>(curW) / static_cast<double>(dstW);
        const double ratioX = maxVal(1.0, scaleX);
        const int32_t radX = compRad(scaleX, p.kernel);
        UniqueBuf<double> horiz = UniqueBuf<double>::make(static_cast<size_t>(dstW) * static_cast<size_t>(curH) * 3u);
        for (int32_t y = 0; y < curH; ++y) {
            for (int32_t ox = 0; ox < dstW; ++ox) {
                const double srcX = (static_cast<double>(ox) + 0.5) * scaleX;
                const int32_t baseIdx = static_cast<int32_t>(floor(srcX));
                const double base = static_cast<double>(baseIdx) + 0.5;
                double r = 0.0, g = 0.0, b = 0.0, wSum = 0.0;
                for (int32_t k = -radX; k <= radX; ++k) {
                    const double w = evalW(base + static_cast<double>(k), srcX, scaleX, ratioX, p.kernel);
                    if (fabs(w) < 1.0e-7) continue;
                    const int32_t sx = clampVal<int32_t>(baseIdx + k, 0, curW - 1);
                    const size_t o = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(sx)) * 3u;
                    r += cur[o + 0] * w; g += cur[o + 1] * w; b += cur[o + 2] * w; wSum += w;
                }
                const size_t o = (static_cast<size_t>(y) * static_cast<size_t>(dstW) + static_cast<size_t>(ox)) * 3u;
                if (fabs(wSum) > 1.0e-6) {
                    horiz[o + 0] = r / wSum; horiz[o + 1] = g / wSum; horiz[o + 2] = b / wSum;
                } else {
                    const int32_t sx = clampVal<int32_t>(baseIdx, 0, curW - 1);
                    const size_t so = (static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(sx)) * 3u;
                    horiz[o + 0] = cur[so + 0]; horiz[o + 1] = cur[so + 1]; horiz[o + 2] = cur[so + 2];
                }
            }
        }
        const double scaleY = static_cast<double>(curH) / static_cast<double>(dstH);
        const double ratioY = maxVal(1.0, scaleY);
        const int32_t radY = compRad(scaleY, p.kernel);
        UniqueBuf<double> next = UniqueBuf<double>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 3u);
        for (int32_t oy = 0; oy < dstH; ++oy) {
            const double srcY = (static_cast<double>(oy) + 0.5) * scaleY;
            const int32_t baseIdx = static_cast<int32_t>(floor(srcY));
            const double base = static_cast<double>(baseIdx) + 0.5;
            for (int32_t ox = 0; ox < dstW; ++ox) {
                double r = 0.0, g = 0.0, b = 0.0, wSum = 0.0;
                for (int32_t k = -radY; k <= radY; ++k) {
                    const double w = evalW(base + static_cast<double>(k), srcY, scaleY, ratioY, p.kernel);
                    if (fabs(w) < 1.0e-7) continue;
                    const int32_t sy = clampVal<int32_t>(baseIdx + k, 0, curH - 1);
                    const size_t o = (static_cast<size_t>(sy) * static_cast<size_t>(dstW) + static_cast<size_t>(ox)) * 3u;
                    r += horiz[o + 0] * w; g += horiz[o + 1] * w; b += horiz[o + 2] * w; wSum += w;
                }
                const size_t o = (static_cast<size_t>(oy) * static_cast<size_t>(dstW) + static_cast<size_t>(ox)) * 3u;
                if (fabs(wSum) > 1.0e-6) {
                    next[o + 0] = static_cast<double>(roundClampU8D(r / wSum));
                    next[o + 1] = static_cast<double>(roundClampU8D(g / wSum));
                    next[o + 2] = static_cast<double>(roundClampU8D(b / wSum));
                } else {
                    const int32_t sy = clampVal<int32_t>(baseIdx, 0, curH - 1);
                    const size_t so = (static_cast<size_t>(sy) * static_cast<size_t>(dstW) + static_cast<size_t>(ox)) * 3u;
                    next[o + 0] = static_cast<double>(roundClampU8D(horiz[so + 0]));
                    next[o + 1] = static_cast<double>(roundClampU8D(horiz[so + 1]));
                    next[o + 2] = static_cast<double>(roundClampU8D(horiz[so + 2]));
                }
            }
        }
        cur = static_cast<UniqueBuf<double>&&>(next);
        curW = dstW; curH = dstH;
    }

    if (sa.hasUsm && sa.effUsmAmount > 0.0f) {
        const double sigma = maxVal(0.5, static_cast<double>(p.sharpenRadius));
        const int32_t rad = clampVal<int32_t>(static_cast<int32_t>(ceil(sigma * 2.0)), 1, 6);
        double k[13];
        double kSum = 0.0;
        for (int32_t i = -rad; i <= rad; ++i) {
            k[i + rad] = exp(-static_cast<double>(i * i) / (2.0 * sigma * sigma));
            kSum += k[i + rad];
        }
        for (int32_t i = 0; i < rad * 2 + 1; ++i) k[i] /= kSum;

        const size_t nPix = static_cast<size_t>(curW) * static_cast<size_t>(curH);
        UniqueBuf<double> luma = UniqueBuf<double>::make(nPix);
        UniqueBuf<double> hLuma = UniqueBuf<double>::make(nPix);
        for (size_t i = 0; i < nPix; ++i) {
            luma[i] = 0.2126 * cur[i * 3u + 0] + 0.7152 * cur[i * 3u + 1] + 0.0722 * cur[i * 3u + 2];
        }
        for (int32_t y = 0; y < curH; ++y) {
            for (int32_t x = 0; x < curW; ++x) {
                double s = 0.0;
                for (int32_t d = -rad; d <= rad; ++d) {
                    const int32_t sx = clampVal<int32_t>(x + d, 0, curW - 1);
                    s += luma[static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(sx)] * k[d + rad];
                }
                hLuma[static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x)] = s;
            }
        }
        const double gain = static_cast<double>(sa.effUsmAmount) / 100.0;
        const double thresh = static_cast<double>(p.sharpenThreshold);
        for (int32_t y = 0; y < curH; ++y) {
            for (int32_t x = 0; x < curW; ++x) {
                double blur = 0.0;
                for (int32_t d = -rad; d <= rad; ++d) {
                    const int32_t sy = clampVal<int32_t>(y + d, 0, curH - 1);
                    blur += hLuma[static_cast<size_t>(sy) * static_cast<size_t>(curW) + static_cast<size_t>(x)] * k[d + rad];
                }
                const size_t idx = static_cast<size_t>(y) * static_cast<size_t>(curW) + static_cast<size_t>(x);
                const double delta = luma[idx] - blur;
                const double adj = (fabs(delta) > thresh) ? (delta * gain) : 0.0;
                out[idx * 4u + 0] = roundClampU8D(cur[idx * 3u + 0] + adj);
                out[idx * 4u + 1] = roundClampU8D(cur[idx * 3u + 1] + adj);
                out[idx * 4u + 2] = roundClampU8D(cur[idx * 3u + 2] + adj);
                out[idx * 4u + 3] = 255u;
            }
        }
        return;
    }

    const size_t nPix = static_cast<size_t>(curW) * static_cast<size_t>(curH);
    for (size_t i = 0; i < nPix; ++i) {
        out[i * 4u + 0] = roundClampU8D(cur[i * 3u + 0]);
        out[i * 4u + 1] = roundClampU8D(cur[i * 3u + 1]);
        out[i * 4u + 2] = roundClampU8D(cur[i * 3u + 2]);
        out[i * 4u + 3] = 255u;
    }
}

int test200OddPrimeGeometryParity() noexcept {
    printf("[12/13] Testing 200 deterministic odd-prime / extreme-aspect geometries (<= 2 LSB, 0 OOB)...\n");
    const ResizeKernel kernels[6] = {
        KERNEL_LANCZOS3, KERNEL_SPLINE36, KERNEL_MITCHELL,
        KERNEL_BICUBIC, KERNEL_BILINEAR, KERNEL_AREA,
    };
    const int32_t primes[50] = {
        7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53, 59, 61, 67, 71, 73, 79, 83,
        89, 97, 101, 103, 107, 109, 113, 127, 131, 137, 139, 149, 151, 157, 163, 167,
        173, 179, 181, 191, 193, 197, 199, 211, 223, 227, 229, 233, 239, 241,
    };
    const float descreenChoices[4] = {0.0f, 20.0f, 25.0f, 40.0f};
    const float usmChoices[3] = {0.0f, 30.0f, 40.0f};

    OddPrimeCaseC cases[200];
    cases[0] = {19, 1023, 13, 697, KERNEL_MITCHELL, 25.0f, 40.0f, 1};
    cases[1] = {777, 31, 419, 17, KERNEL_LANCZOS3, 20.0f, 30.0f, 2};
    cases[2] = {1403, 1871, 659, 879, KERNEL_MITCHELL, 25.0f, 40.0f, 3};
    cases[3] = {61, 2053, 37, 1249, KERNEL_SPLINE36, 25.0f, 35.0f, 4};

    uint32_t state = 0x4D415031u;
    auto nextU32 = [&]() noexcept -> uint32_t {
        state = state * 1664525u + 1013904223u;
        return state;
    };

    for (int32_t i = 4; i < 200; ++i) {
        int32_t sw = primes[nextU32() % 50u];
        int32_t sh = primes[nextU32() % 50u];
        if (i % 9 == 0) {
            sw = primes[nextU32() % 8u];
            sh = 251 + static_cast<int32_t>(nextU32() % 250u);
            if ((sh & 1) == 0) ++sh;
        } else if (i % 9 == 4) {
            sw = 251 + static_cast<int32_t>(nextU32() % 250u);
            if ((sw & 1) == 0) ++sw;
            sh = primes[nextU32() % 8u];
        }
        double r = 1.0;
        const int32_t bucket = i % 10;
        if (bucket == 0) r = 0.11 + static_cast<double>(nextU32() % 50u) / 1000.0;
        else if (bucket <= 3) r = 0.25 + static_cast<double>(nextU32() % 350u) / 1000.0;
        else if (bucket <= 6) r = 0.60 + static_cast<double>(nextU32() % 350u) / 1000.0;
        else r = 0.95 + static_cast<double>(nextU32() % 1551u) / 1000.0;
        int32_t dw = maxVal<int32_t>(2, static_cast<int32_t>(floor(static_cast<double>(sw) * r + 0.5)));
        int32_t dh = maxVal<int32_t>(2, static_cast<int32_t>(floor(static_cast<double>(sh) * r + 0.5)));
        if (dw * dh > 350000) {
            dw = maxVal<int32_t>(2, static_cast<int32_t>(floor(static_cast<double>(sw) * 0.73 + 0.5)));
            dh = maxVal<int32_t>(2, static_cast<int32_t>(floor(static_cast<double>(sh) * 0.73 + 0.5)));
        }
        const ResizeKernel kn = kernels[nextU32() % 6u];
        const float ds = descreenChoices[nextU32() % 4u];
        const float usm = usmChoices[nextU32() % 3u];
        cases[i] = {sw, sh, dw, dh, kn, ds, usm, i + 1};
    }

    int32_t worstDiff = 0;
    size_t maxScratch = 0;
    int failures = 0;
    for (int32_t i = 0; i < 200; ++i) {
        const OddPrimeCaseC& tc = cases[i];
        const size_t srcPix = static_cast<size_t>(tc.srcW) * static_cast<size_t>(tc.srcH);
        const size_t dstPix = static_cast<size_t>(tc.dstW) * static_cast<size_t>(tc.dstH);
        UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(srcPix * 4u);
        UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::make(dstPix * 4u);
        UniqueBuf<uint8_t> ref = UniqueBuf<uint8_t>::make(dstPix * 4u);
        buildOddPrimeRgbaC(src.data(), tc.srcW, tc.srcH, tc.seed);

        SpatialFilterParams p{};
        p.kernel = tc.kernel;
        p.descreen = tc.descreen;
        p.sharpenEnabled = tc.usm > 0.0f;
        p.sharpenAmount = tc.usm;
        p.sharpenRadius = 1.15f;
        p.sharpenThreshold = 0.0f;
        p.scaleAdaptive = true;

        const size_t scratch = estimateSpatialScratchBytes(tc.srcW, tc.srcH, tc.dstW, tc.dstH, p);
        if (scratch > maxScratch) maxScratch = scratch;
        const FilterStatus st = runSpatialFilter(
            src.data(), tc.srcW, tc.srcH, tc.srcW * 4,
            dst.data(), tc.dstW, tc.dstH, tc.dstW * 4, p);
        referenceSpatialDoubleC(src.data(), tc.srcW, tc.srcH, ref.data(), tc.dstW, tc.dstH, p);
        const ImageDiffStats stats = comparePremulImages(dst.data(), ref.data(), dstPix);
        if (stats.maxAbsDiff > worstDiff) worstDiff = stats.maxAbsDiff;

        if (st != FILTER_OK || scratch >= 2u * 1024u * 1024u ||
            stats.premulViolations != 0 || stats.maxAbsDiff > 2) {
            printf("  FAIL oddPrime[%d] %dx%d->%dx%d k=%d: st=%d diff=%d premul=%d scratch=%zu\n",
                   i, tc.srcW, tc.srcH, tc.dstW, tc.dstH, static_cast<int>(tc.kernel),
                   static_cast<int>(st), stats.maxAbsDiff, stats.premulViolations, scratch);
            ++failures;
            if (failures >= 5) break;
        }
    }
    printf("  200 odd-prime parity                  : cases=200 worstDiff=%d LSB (<=2) maxScratch=%zu KB (<2048) %s\n",
           worstDiff, maxScratch / 1024u, failures == 0 ? "PASS" : "FAIL");
    return failures;
}

int testCoreArena50RoundCancelReentryZeroLeak() noexcept {
    printf("[13/13] Testing 50-round large-image mid-flight cancel + immediate re-entry zero-leak...\n");
    constexpr int32_t srcW = 1200, srcH = 1600, dstW = 600, dstH = 800;
    const size_t srcBytes = static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u;
    const size_t dstBytes = static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(srcBytes);
    UniqueBuf<uint8_t> baselineSpatial = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> baselineColor = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> workSpatial = UniqueBuf<uint8_t>::make(dstBytes);
    UniqueBuf<uint8_t> workColor = UniqueBuf<uint8_t>::make(dstBytes);
    buildSyntheticMangaStrip(src.data(), srcW, srcH);

    SpatialFilterParams sp{};
    sp.descreen = 40.0f;
    sp.kernel = KERNEL_LANCZOS3;
    sp.sharpenEnabled = true;
    sp.sharpenAmount = 60.0f;
    sp.sharpenRadius = 1.4f;
    sp.sharpenThreshold = 4.0f;
    sp.scaleAdaptive = true;

    ColorFilterParams cp{};
    cp.levelEnabled = true;
    cp.levelBlack = 5.0f;
    cp.levelWhite = 95.0f;
    cp.hsvEnabled = true;
    cp.hsvSaturation = 15.0f;
    cp.colorToneEnabled = true;
    cp.colorToneAmount = 35.0f;
    PrecomputedColorLut lut;
    if (buildPrecomputedColorLut(cp, &lut) != FILTER_OK || lut.mode != MODE_3D_TETRA) {
        printf("  FAIL: buildPrecomputedColorLut failed\n");
        return 1;
    }

    // Warmup pass so libc/allocator pools settle before recording baseline live bytes.
    if (runSpatialFilter(src.data(), srcW, srcH, srcW * 4, baselineSpatial.data(), dstW, dstH, dstW * 4, sp) != FILTER_OK ||
        applyColorLut(baselineSpatial.data(), baselineColor.data(), dstW, dstH, dstW * 4, dstW * 4, lut) != FILTER_OK) {
        printf("  FAIL: warmup pass failed\n");
        return 1;
    }
    fflush(stdout);
    const size_t warmupBytes = queryCurrentAllocatedBytes();
    size_t peakAfterRound5 = warmupBytes;
    int failures = 0;

    for (int32_t round = 0; round < 50; ++round) {
        CancelCounter sc{0, 1 + (round % 11)};
        const FilterStatus stCancelSp = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            workSpatial.data(), dstW, dstH, dstW * 4,
            sp, &cancelAfterN, &sc);
        if (stCancelSp != FILTER_ERR_CANCELLED) {
            printf("  FAIL round %d spatial cancel returned %d\n", round, static_cast<int>(stCancelSp));
            ++failures;
            break;
        }

        CancelCounter cc{0, 1 + (round % 7)};
        const FilterStatus stCancelCl = applyColorLut(
            baselineSpatial.data(), workColor.data(),
            dstW, dstH, dstW * 4, dstW * 4,
            lut, &cancelAfterN, &cc);
        if (stCancelCl != FILTER_ERR_CANCELLED) {
            printf("  FAIL round %d color cancel returned %d\n", round, static_cast<int>(stCancelCl));
            ++failures;
            break;
        }

        // Immediate uncancelled re-entry must succeed and be bit-identical to baseline.
        const FilterStatus stOkSp = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            workSpatial.data(), dstW, dstH, dstW * 4, sp);
        const FilterStatus stOkCl = applyColorLut(
            workSpatial.data(), workColor.data(),
            dstW, dstH, dstW * 4, dstW * 4, lut);
        if (stOkSp != FILTER_OK || stOkCl != FILTER_OK ||
            memcmp(workSpatial.data(), baselineSpatial.data(), dstBytes) != 0 ||
            memcmp(workColor.data(), baselineColor.data(), dstBytes) != 0) {
            printf("  FAIL round %d re-entry mismatch (stSp=%d stCl=%d)\n",
                   round, static_cast<int>(stOkSp), static_cast<int>(stOkCl));
            ++failures;
            break;
        }

        const size_t liveNow = queryCurrentAllocatedBytes();
        if (round >= 5 && liveNow > peakAfterRound5) {
            peakAfterRound5 = liveNow;
        }
    }

    const size_t endBytes = queryCurrentAllocatedBytes();
    const bool leakOk = (endBytes == warmupBytes && peakAfterRound5 == warmupBytes);
    if (!leakOk) ++failures;
    printf("  50-round cancel+reentry zero-leak     : warmup=%zu B end=%zu B peak5..50=%zu B delta=%lld B %s\n",
           warmupBytes, endBytes, peakAfterRound5,
           static_cast<long long>(endBytes) - static_cast<long long>(warmupBytes),
           (failures == 0) ? "PASS" : "FAIL");
    return failures;
}

int testUltraThinSubrectUsmHaloAndRadiusClamping() noexcept {
    printf("[14/14] Testing ultra-thin subrect USM halo & computeAxisRadius float-cast-overflow defense (S13-F01)...\n");
    constexpr int32_t srcW = 32;
    constexpr int32_t srcH = 2000;
    constexpr int32_t dstW = 32;
    constexpr int32_t dstH = 2;
    UniqueBuf<uint8_t> src = UniqueBuf<uint8_t>::make(static_cast<size_t>(srcW) * static_cast<size_t>(srcH) * 4u);
    UniqueBuf<uint8_t> dst = UniqueBuf<uint8_t>::make(static_cast<size_t>(dstW) * static_cast<size_t>(dstH) * 4u);
    if (!src || !dst) {
        printf("  FAIL: buffer allocation failed\n");
        return 1;
    }
    buildSyntheticMangaStrip(src.data(), srcW, srcH);

    int failures = 0;
    const ResizeKernel kernels[3] = {KERNEL_LANCZOS3, KERNEL_AREA, KERNEL_BILINEAR};
    for (int k = 0; k < 3; ++k) {
        memset(dst.data(), 0xAA, dst.byteSize());
        SpatialFilterParams p{};
        p.kernel = kernels[k];
        p.descreen = 0.0f;
        p.sharpenEnabled = true;
        p.sharpenAmount = 80.0f;
        p.sharpenRadius = 1.5f;
        p.sharpenThreshold = 2.0f;
        p.scaleAdaptive = false;
        p.subrectTop = 1000.0;
        p.subrectBottom = 1000.0 + 1.0e-10;

        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst.data(), dstW, dstH, dstW * 4,
            p);
        if (st != FILTER_OK) {
            printf("  FAIL: ultra-thin subrect kernel=%d returned status=%d\n", static_cast<int>(kernels[k]), static_cast<int>(st));
            ++failures;
            continue;
        }
        int32_t premulBad = 0;
        for (size_t i = 0; i < static_cast<size_t>(dstW) * static_cast<size_t>(dstH); ++i) {
            const uint8_t* px = dst.data() + i * 4u;
            if (px[0] > px[3] || px[1] > px[3] || px[2] > px[3] || px[3] == 0u) {
                ++premulBad;
            }
        }
        if (premulBad != 0) {
            printf("  FAIL: ultra-thin subrect kernel=%d produced %d invalid premul pixels\n",
                   static_cast<int>(kernels[k]), premulBad);
            ++failures;
        }
    }

    // Extreme downscale ratio (scale > kMaxTaps) must saturate axis radius cleanly without UB.
    UniqueBuf<uint8_t> dst1x1 = UniqueBuf<uint8_t>::make(4u);
    for (int k = 0; k < 2; ++k) {
        SpatialFilterParams p{};
        p.kernel = (k == 0) ? KERNEL_AREA : KERNEL_LANCZOS3;
        p.sharpenEnabled = true;
        p.sharpenAmount = 50.0f;
        p.scaleAdaptive = false;
        const FilterStatus st = runSpatialFilter(
            src.data(), srcW, srcH, srcW * 4,
            dst1x1.data(), 1, 1, 4,
            p);
        if (st != FILTER_OK || dst1x1[0] > dst1x1[3] || dst1x1[1] > dst1x1[3] || dst1x1[2] > dst1x1[3]) {
            printf("  FAIL: extreme downscale kernel=%d st=%d\n", static_cast<int>(p.kernel), static_cast<int>(st));
            ++failures;
        }
    }

    printf("  ultra-thin subrect + radius clamp     : %s\n", failures == 0 ? "PASS" : "FAIL");
    return failures;
}

} // namespace

int main(int argc, char** argv) {
    const char* goldenPath = (argc >= 2) ? argv[1] : "tests/fixtures/manga-filter-golden.json";
    printf("MangaAlpha C++17 Filter Golden Verification\n");
    printf("Fixture: %s\n\n", goldenPath);

    UniqueBuf<char> rawJson;
    size_t rawLen = 0;
    if (!readEntireFile(goldenPath, &rawJson, &rawLen)) {
        fprintf(stderr, "ERROR: unable to read fixture file: %s\n", goldenPath);
        return 2;
    }

    JsonParser parser{rawJson.data(), rawLen, 0, 0};
    JsonValue* root = parser.parseValue();
    if (!root || root->type != JSON_OBJECT) {
        fprintf(stderr, "ERROR: failed to parse JSON fixture at offset %zu\n", parser.pos);
        JsonValue::destroy(root);
        return 2;
    }

    int failures = 0;
    failures += testCoreArena();
    failures += testLevelLutCases(root);
    failures += testColorCases(root);
    failures += testSpatialCases(root);
    failures += testWebtoonSeamlessSplit();
    failures += testCancellation();
    failures += testScratchBudgetAndColumnTiling();
    failures += testNonFiniteColorInputs();
    failures += testScaleAdaptiveAndSharpnessGate(root);
    failures += testFuriganaKnifeEdgeAndHalo();
    failures += testWebtoon800x3600Seam();
    failures += test200OddPrimeGeometryParity();
    failures += testCoreArena50RoundCancelReentryZeroLeak();
    failures += testUltraThinSubrectUsmHaloAndRadiusClamping();

    JsonValue::destroy(root);

    printf("\n============================================================\n");
    if (failures == 0) {
        printf("ALL GOLDEN & SELF TESTS PASSED (0 failures)\n");
        return 0;
    }
    printf("FAILED: %d check(s) failed\n", failures);
    return 1;
}
