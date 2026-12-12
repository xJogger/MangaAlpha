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
    if (strcmp(name, "bicubic") == 0) return KERNEL_BICUBIC;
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

    JsonValue::destroy(root);

    printf("\n============================================================\n");
    if (failures == 0) {
        printf("ALL GOLDEN & SELF TESTS PASSED (0 failures)\n");
        return 0;
    }
    printf("FAILED: %d check(s) failed\n", failures);
    return 1;
}
