package io.github.xjogger.fakekomga115.reader.viewer

import android.graphics.Bitmap
import android.graphics.BitmapShader
import android.graphics.RenderEffect as AndroidRenderEffect
import android.graphics.RuntimeShader
import android.graphics.Shader
import android.os.Build
import android.view.View
import androidx.annotation.RequiresApi
import androidx.compose.ui.graphics.RenderEffect as ComposeRenderEffect
import androidx.compose.ui.graphics.asComposeRenderEffect
import io.github.xjogger.fakekomga115.reader.model.ReaderMangaFilter

/**
 * Real-time GPU AGSL (`RuntimeShader`) implementation of the full NeeView color pipeline
 * for Android 13+ (API 33+).
 *
 * Isolated in its own top-level file with `@RequiresApi(Build.VERSION_CODES.TIRAMISU)` so
 * API 26-32 class verification never resolves `RuntimeShader` or `RenderEffect`.
 *
 * Stage order strictly matches `color_lut_core.cpp` and `WebGLFilterRenderer.ts`:
 *   `Level -> HSV -> ColorSelect(curve / 100.0) -> Monochrome(BT.709) -> ColorTone -> Grayscale -> Invert`
 * INVARIANT(§6.10)
 */
@RequiresApi(Build.VERSION_CODES.TIRAMISU)
internal object MangaAgslColorEffect {
    /**
     * AGSL shader source adhering to the three color-layer invariants:
     * 1. `if (pm.a <= 1e-4) return half4(0.0);` keeps transparent OLED borders untinted.
     * 2. `256x1` `uLevelLut` is sampled at exact pixel centers `(rgb * 255.0 + 0.5, 0.5)`
     *    with ZERO `layout(color)` annotations.
     * 3. All HSV and ColorSelect math uses `float` (`highp`).
     */
    internal const val AGSL_SOURCE: String = """
uniform shader uContent;
uniform shader uLevelLut;

uniform float uLevelEnabled;
uniform float uHsvEnabled;
uniform float3 uHsv;
uniform float uSelectEnabled;
uniform float3 uSelect;
uniform float uMonoEnabled;
uniform float uMonoIntensity;
uniform float3 uMonoTint;
uniform float uToneEnabled;
uniform float3 uToneDark;
uniform float3 uToneLight;
uniform float uToneAmount;
uniform float uToneDesat;
uniform float uGrayscale;
uniform float uInvert;

float lumaBt709(float3 c) {
    return dot(c, float3(0.2126, 0.7152, 0.0722));
}

float3 rgb2hsv(float3 c) {
    float4 K = float4(0.0, -1.0 / 3.0, 2.0 / 3.0, -1.0);
    float4 p = mix(float4(c.bg, K.wz), float4(c.gb, K.xy), step(c.b, c.g));
    float4 q = mix(float4(p.xyw, c.r), float4(c.r, p.yzx), step(p.x, c.r));
    float d = q.x - min(q.w, q.y);
    float e = 1.0e-10;
    return float3(abs(q.z + (q.w - q.y) / (6.0 * d + e)), d / (q.x + e), q.x);
}

float3 hsv2rgb(float3 c) {
    float4 K = float4(1.0, 2.0 / 3.0, 1.0 / 3.0, 3.0);
    float3 p = abs(fract(c.xxx + K.xyz) * 6.0 - K.www);
    return c.z * mix(K.xxx, clamp(p - K.xxx, 0.0, 1.0), c.y);
}

float3 applyLevel(float3 c) {
    if (uLevelEnabled < 0.5) return c;
    float3 clamped = clamp(c, 0.0, 1.0);
    float r = float(uLevelLut.eval(float2(clamped.r * 255.0 + 0.5, 0.5)).r);
    float g = float(uLevelLut.eval(float2(clamped.g * 255.0 + 0.5, 0.5)).g);
    float b = float(uLevelLut.eval(float2(clamped.b * 255.0 + 0.5, 0.5)).b);
    return clamp(float3(r, g, b), 0.0, 1.0);
}

float3 applyHsv(float3 c) {
    if (uHsvEnabled < 0.5) return c;
    float3 hsv = rgb2hsv(c);
    hsv.x = fract(hsv.x + uHsv.x / 360.0 + 1.0);
    float sat = uHsv.y / 100.0;
    hsv.y = sat >= 0.0
        ? hsv.y + (1.0 - hsv.y) * sat * hsv.y
        : hsv.y * (1.0 + sat);
    float val = uHsv.z / 100.0;
    hsv.z = val >= 0.0
        ? hsv.z + (1.0 - hsv.z) * val * hsv.z
        : hsv.z * (1.0 + val);
    return hsv2rgb(clamp(hsv, 0.0, 1.0));
}

float3 applyColorSelect(float3 c) {
    if (uSelectEnabled < 0.5) return c;
    float3 hsv = rgb2hsv(c);
    float distanceToHue = abs(fract(fract(uSelect.x / 360.0 - hsv.x + 1.0) + 0.5) - 0.5);
    float curve = max(uSelect.z / 100.0, 1.0e-4);
    float radius = clamp(
        3.141592653589793 * (distanceToHue - (uSelect.y / 100.0) * 0.5) / curve,
        0.0,
        3.141592653589793
    );
    hsv.y *= cos(radius) * 0.5 + 0.5;
    return hsv2rgb(clamp(hsv, 0.0, 1.0));
}

float3 applyMonochrome(float3 c) {
    if (uMonoEnabled < 0.5) return c;
    float3 mono = float3(lumaBt709(c)) * uMonoTint;
    return mix(c, mono, clamp(uMonoIntensity / 100.0, 0.0, 1.0));
}

float3 applyColorTone(float3 c) {
    if (uToneEnabled < 0.5) return c;
    float gray = lumaBt709(c);
    float3 base = mix(c, float3(gray), clamp(uToneDesat / 100.0, 0.0, 1.0));
    float3 tone = mix(uToneDark, uToneLight, clamp(gray, 0.0, 1.0));
    return mix(base, tone, clamp(uToneAmount / 100.0, 0.0, 1.0));
}

half4 main(float2 coord) {
    half4 pm = uContent.eval(coord);
    if (pm.a <= 1e-4) return half4(0.0);
    float alpha = float(pm.a);
    float3 rgb = clamp(float3(pm.rgb) / alpha, 0.0, 1.0);
    rgb = applyLevel(rgb);
    rgb = applyHsv(rgb);
    rgb = applyColorSelect(rgb);
    rgb = applyMonochrome(rgb);
    rgb = applyColorTone(rgb);
    if (uGrayscale > 0.5) {
        rgb = float3(lumaBt709(rgb));
    }
    if (uInvert > 0.5) {
        rgb = 1.0 - rgb;
    }
    rgb = clamp(rgb, 0.0, 1.0);
    return half4(half3(rgb * alpha), pm.a);
}
"""

    private val identityLevelShader: BitmapShader by lazy {
        val pixels = IntArray(256) { i ->
            (0xFF shl 24) or (i shl 16) or (i shl 8) or i
        }
        val bitmap = Bitmap.createBitmap(pixels, 256, 1, Bitmap.Config.ARGB_8888)
        BitmapShader(bitmap, Shader.TileMode.CLAMP, Shader.TileMode.CLAMP).apply {
            filterMode = BitmapShader.FILTER_MODE_LINEAR
        }
    }

    fun hasActiveColorEffect(
        filter: ReaderMangaFilter,
        grayscale: Boolean,
        invertedColors: Boolean,
    ): Boolean = filter.hasActiveColorFilter() || grayscale || invertedColors

    /**
     * Applies (or clears) the GPU AGSL color [AndroidRenderEffect] on [viewport].
     * Returns `true` if applied or cleared cleanly; returns `false` on any shader/driver
     * error so the caller can fall back to the API 26-32 [PrecomputedColorLut] path.
     */
    fun applyToViewport(
        viewport: View,
        filter: ReaderMangaFilter,
        grayscale: Boolean,
        invertedColors: Boolean,
    ): Boolean {
        if (!hasActiveColorEffect(filter, grayscale, invertedColors)) {
            return runCatching {
                viewport.setRenderEffect(null)
                true
            }.getOrDefault(false)
        }
        return runCatching {
            val effect = createAndroidRenderEffect(filter, grayscale, invertedColors) ?: return false
            viewport.setRenderEffect(effect)
            true
        }.getOrElse {
            runCatching { viewport.setRenderEffect(null) }
            false
        }
    }

    /**
     * Creates a Compose [ComposeRenderEffect] sharing the exact same AGSL pipeline
     * (used by Wave 3 bubble magnifier popup). Returns `null` when no color effect is
     * active or if shader compilation fails.
     */
    fun createComposeRenderEffect(
        filter: ReaderMangaFilter,
        grayscale: Boolean,
        invertedColors: Boolean,
    ): ComposeRenderEffect? {
        if (!hasActiveColorEffect(filter, grayscale, invertedColors)) return null
        return runCatching {
            createAndroidRenderEffect(filter, grayscale, invertedColors)?.asComposeRenderEffect()
        }.getOrNull()
    }

    internal fun createAndroidRenderEffect(
        filter: ReaderMangaFilter,
        grayscale: Boolean,
        invertedColors: Boolean,
    ): AndroidRenderEffect? {
        if (!hasActiveColorEffect(filter, grayscale, invertedColors)) return null
        val s = filter.sanitize()
        val shader = RuntimeShader(AGSL_SOURCE)

        val levelShader = if (s.level.enabled) {
            buildLevelLutShader(s.level.computeLevelCurveLut256())
        } else {
            identityLevelShader
        }
        shader.setInputShader("uLevelLut", levelShader)
        shader.setFloatUniform("uLevelEnabled", if (s.level.enabled) 1f else 0f)

        shader.setFloatUniform("uHsvEnabled", if (s.hsv.enabled) 1f else 0f)
        shader.setFloatUniform(
            "uHsv",
            s.hsv.hue.toFloat(),
            s.hsv.saturation.toFloat(),
            s.hsv.value.toFloat(),
        )

        shader.setFloatUniform("uSelectEnabled", if (s.colorSelect.enabled) 1f else 0f)
        shader.setFloatUniform(
            "uSelect",
            s.colorSelect.hue.toFloat(),
            s.colorSelect.range.toFloat(),
            s.colorSelect.curve.toFloat(),
        )

        val monoTint = s.monochrome.tintColorRgb()
        shader.setFloatUniform("uMonoEnabled", if (s.monochrome.enabled) 1f else 0f)
        shader.setFloatUniform("uMonoIntensity", s.monochrome.intensity.toFloat())
        shader.setFloatUniform(
            "uMonoTint",
            ((monoTint ushr 16) and 0xFF) / 255f,
            ((monoTint ushr 8) and 0xFF) / 255f,
            (monoTint and 0xFF) / 255f,
        )

        val toneDark = s.colorTone.darkColorRgb()
        val toneLight = s.colorTone.lightColorRgb()
        shader.setFloatUniform("uToneEnabled", if (s.colorTone.enabled) 1f else 0f)
        shader.setFloatUniform(
            "uToneDark",
            ((toneDark ushr 16) and 0xFF) / 255f,
            ((toneDark ushr 8) and 0xFF) / 255f,
            (toneDark and 0xFF) / 255f,
        )
        shader.setFloatUniform(
            "uToneLight",
            ((toneLight ushr 16) and 0xFF) / 255f,
            ((toneLight ushr 8) and 0xFF) / 255f,
            (toneLight and 0xFF) / 255f,
        )
        shader.setFloatUniform("uToneAmount", s.colorTone.toneAmount.toFloat())
        shader.setFloatUniform("uToneDesat", s.colorTone.desaturation.toFloat())

        shader.setFloatUniform("uGrayscale", if (grayscale) 1f else 0f)
        shader.setFloatUniform("uInvert", if (invertedColors) 1f else 0f)

        return AndroidRenderEffect.createRuntimeShaderEffect(shader, "uContent")
    }

    private fun buildLevelLutShader(lut256: ByteArray): BitmapShader {
        val pixels = IntArray(256) { i ->
            val v = lut256[i].toInt() and 0xFF
            (0xFF shl 24) or (v shl 16) or (v shl 8) or v
        }
        val bitmap = Bitmap.createBitmap(pixels, 256, 1, Bitmap.Config.ARGB_8888)
        return BitmapShader(bitmap, Shader.TileMode.CLAMP, Shader.TileMode.CLAMP).apply {
            filterMode = BitmapShader.FILTER_MODE_LINEAR
        }
    }
}
