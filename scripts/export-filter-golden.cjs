#!/usr/bin/env node
'use strict';

/**
 * Exports deterministic cross-platform golden test vectors for the manga image
 * filter pipeline (shared between Web WebGL2/CPU and Android C++17 native engine).
 *
 * Usage:
 *   node scripts/export-filter-golden.cjs --write   # regenerate tests/fixtures/manga-filter-golden.json
 *   node scripts/export-filter-golden.cjs --check   # verify zero drift against checked-in fixture
 */

const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const REPO_ROOT = path.resolve(__dirname, '..');
const GOLDEN_PATH = path.join(REPO_ROOT, 'tests/fixtures/manga-filter-golden.json');
const FILTER_TYPES_URL = pathToFileURL(
  path.join(REPO_ROOT, 'web/reader/host/ReaderFilterTypes.ts'),
).href;
const FILTER_RENDERER_URL = pathToFileURL(
  path.join(REPO_ROOT, 'web/reader/host/WebGLFilterRenderer.ts'),
).href;

const MAX_TAPS = 24;

function clamp01(value) {
  return value < 0 ? 0 : value > 1 ? 1 : value;
}

function toByte(value) {
  return Math.max(0, Math.min(255, Math.round(clamp01(value) * 255)));
}

function rgbaBytesToHex(rgba) {
  const parts = new Array(rgba.length);
  for (let i = 0; i < rgba.length; i += 1) {
    parts[i] = rgba[i].toString(16).padStart(2, '0');
  }
  return parts.join('');
}

function hexToRgbaBytes(hex) {
  if (typeof hex !== 'string' || (hex.length & 1) !== 0) {
    throw new Error('Invalid hex RGBA string');
  }
  const out = new Uint8Array(hex.length / 2);
  for (let i = 0; i < out.length; i += 1) {
    out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

function poly3(x, c0, c1, c2, c3) {
  return c0 + x * (c1 + x * (c2 + x * c3));
}

function sampleKernel(x, mode) {
  const ax = Math.abs(x);
  switch (mode) {
    case 'lanczos3': {
      if (ax >= 3.0) return 0.0;
      if (ax < 1.0e-6) return 1.0;
      const a = Math.PI * ax;
      return (Math.sin(a) / a) * (Math.sin(a / 3.0) / (a / 3.0));
    }
    case 'spline36': {
      if (ax < 1.0) return poly3(ax, 1.0, -3.0 / 209.0, -453.0 / 209.0, 13.0 / 11.0);
      if (ax < 2.0) return poly3(ax - 1.0, 0.0, -156.0 / 209.0, 270.0 / 209.0, -6.0 / 11.0);
      if (ax < 3.0) return poly3(ax - 2.0, 0.0, 26.0 / 209.0, -45.0 / 209.0, 1.0 / 11.0);
      return 0.0;
    }
    case 'mitchell': {
      if (ax < 1.0) return (7.0 * ax * ax * ax - 12.0 * ax * ax + 16.0 / 3.0) / 6.0;
      if (ax < 2.0) {
        return ((-7.0 / 3.0) * ax * ax * ax + 12.0 * ax * ax - 20.0 * ax + 32.0 / 3.0) / 6.0;
      }
      return 0.0;
    }
    case 'bicubic': {
      // Catmull-Rom (B = 0, C = 0.5).
      if (ax < 1.0) return (9.0 * ax * ax * ax - 15.0 * ax * ax + 6.0) / 6.0;
      if (ax < 2.0) return (-3.0 * ax * ax * ax + 15.0 * ax * ax - 24.0 * ax + 12.0) / 6.0;
      return 0.0;
    }
    case 'bilinear':
    default:
      return ax < 1.0 ? 1.0 - ax : 0.0;
  }
}

function kernelSupport(mode) {
  if (mode === 'bilinear') return 1.0;
  if (mode === 'mitchell' || mode === 'bicubic') return 2.0;
  return 3.0;
}

/**
 * Separable premultiplied-alpha Gaussian low-pass descreen matching
 * `DESCREEN_H_FRAGMENT` / `DESCREEN_V_FRAGMENT` in WebGLFilterRenderer.ts.
 */
function descreenRgba(srcRgba, width, height, descreenStrength) {
  const out = new Uint8Array(srcRgba);
  if (descreenStrength <= 0 || width <= 0 || height <= 0) return out;
  const sigma = Math.max(0.3, 0.3 + (descreenStrength / 100) * 2.4);
  const radius = Math.min(10, Math.max(1, Math.ceil(sigma * 2.5)));
  const kernel = new Float64Array(radius * 2 + 1);
  let kernelSum = 0;
  for (let k = -radius; k <= radius; k += 1) {
    const w = Math.exp(-(k * k) / (2 * sigma * sigma));
    kernel[k + radius] = w;
    kernelSum += w;
  }

  const horiz = new Float64Array(width * height * 4);
  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      let accR = 0;
      let accG = 0;
      let accB = 0;
      let accA = 0;
      for (let k = -radius; k <= radius; k += 1) {
        const sx = Math.max(0, Math.min(width - 1, x + k));
        const off = (y * width + sx) * 4;
        const a = srcRgba[off + 3] / 255;
        const w = kernel[k + radius];
        accR += (srcRgba[off] / 255) * a * w;
        accG += (srcRgba[off + 1] / 255) * a * w;
        accB += (srcRgba[off + 2] / 255) * a * w;
        accA += a * w;
      }
      const dstOff = (y * width + x) * 4;
      const outA = accA / kernelSum;
      if (outA > 1.0e-5) {
        horiz[dstOff] = accR / kernelSum / outA;
        horiz[dstOff + 1] = accG / kernelSum / outA;
        horiz[dstOff + 2] = accB / kernelSum / outA;
        horiz[dstOff + 3] = outA;
      }
    }
  }

  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      let accR = 0;
      let accG = 0;
      let accB = 0;
      let accA = 0;
      for (let k = -radius; k <= radius; k += 1) {
        const sy = Math.max(0, Math.min(height - 1, y + k));
        const off = (sy * width + x) * 4;
        const a = horiz[off + 3];
        const w = kernel[k + radius];
        accR += horiz[off] * a * w;
        accG += horiz[off + 1] * a * w;
        accB += horiz[off + 2] * a * w;
        accA += a * w;
      }
      const dstOff = (y * width + x) * 4;
      const outA = accA / kernelSum;
      if (outA > 1.0e-5) {
        out[dstOff] = toByte(accR / kernelSum / outA);
        out[dstOff + 1] = toByte(accG / kernelSum / outA);
        out[dstOff + 2] = toByte(accB / kernelSum / outA);
        out[dstOff + 3] = toByte(outA);
      } else {
        out[dstOff] = 0;
        out[dstOff + 1] = 0;
        out[dstOff + 2] = 0;
        out[dstOff + 3] = 0;
      }
    }
  }
  return out;
}

/**
 * Separable premultiplied-alpha resampling matching `H_RESAMPLE_FRAGMENT`
 * (unclamped floating intermediate) + `V_RESAMPLE_FRAGMENT` in WebGLFilterRenderer.ts.
 */
function resampleRgba(srcRgba, srcW, srcH, dstW, dstH, mode) {
  if (srcW === dstW && srcH === dstH) {
    return new Uint8Array(srcRgba);
  }
  const horiz = new Float64Array(dstW * srcH * 4);
  const scaleX = srcW / dstW;
  const ratioX = Math.max(1.0, scaleX);
  const radiusX = Math.min(MAX_TAPS - 1, Math.floor(kernelSupport(mode) * ratioX + 0.5));

  for (let y = 0; y < srcH; y += 1) {
    for (let ox = 0; ox < dstW; ox += 1) {
      const srcX = (ox + 0.5) * scaleX;
      const baseIdx = Math.floor(srcX);
      const base = baseIdx + 0.5;
      let accR = 0;
      let accG = 0;
      let accB = 0;
      let accA = 0;
      let weightSum = 0;
      for (let k = -radiusX; k <= radiusX; k += 1) {
        const center = base + k;
        const weight = sampleKernel((center - srcX) / ratioX, mode);
        if (Math.abs(weight) < 1.0e-7) continue;
        const sx = Math.max(0, Math.min(srcW - 1, baseIdx + k));
        const off = (y * srcW + sx) * 4;
        const a = srcRgba[off + 3] / 255;
        accR += (srcRgba[off] / 255) * a * weight;
        accG += (srcRgba[off + 1] / 255) * a * weight;
        accB += (srcRgba[off + 2] / 255) * a * weight;
        accA += a * weight;
        weightSum += weight;
      }
      const dstOff = (y * dstW + ox) * 4;
      if (Math.abs(weightSum) > 1.0e-6) {
        const outA = accA / weightSum;
        if (outA > 1.0e-5) {
          horiz[dstOff] = accR / weightSum / outA;
          horiz[dstOff + 1] = accG / weightSum / outA;
          horiz[dstOff + 2] = accB / weightSum / outA;
          horiz[dstOff + 3] = outA;
        }
      } else {
        const sx = Math.max(0, Math.min(srcW - 1, baseIdx));
        const off = (y * srcW + sx) * 4;
        const a = srcRgba[off + 3] / 255;
        if (a > 1.0e-5) {
          horiz[dstOff] = srcRgba[off] / 255;
          horiz[dstOff + 1] = srcRgba[off + 1] / 255;
          horiz[dstOff + 2] = srcRgba[off + 2] / 255;
          horiz[dstOff + 3] = a;
        }
      }
    }
  }

  const out = new Uint8Array(dstW * dstH * 4);
  const scaleY = srcH / dstH;
  const ratioY = Math.max(1.0, scaleY);
  const radiusY = Math.min(MAX_TAPS - 1, Math.floor(kernelSupport(mode) * ratioY + 0.5));

  for (let oy = 0; oy < dstH; oy += 1) {
    const srcY = (oy + 0.5) * scaleY;
    const baseIdx = Math.floor(srcY);
    const base = baseIdx + 0.5;
    for (let ox = 0; ox < dstW; ox += 1) {
      let accR = 0;
      let accG = 0;
      let accB = 0;
      let accA = 0;
      let weightSum = 0;
      for (let k = -radiusY; k <= radiusY; k += 1) {
        const center = base + k;
        const weight = sampleKernel((center - srcY) / ratioY, mode);
        if (Math.abs(weight) < 1.0e-7) continue;
        const sy = Math.max(0, Math.min(srcH - 1, baseIdx + k));
        const off = (sy * dstW + ox) * 4;
        const a = horiz[off + 3];
        accR += horiz[off] * a * weight;
        accG += horiz[off + 1] * a * weight;
        accB += horiz[off + 2] * a * weight;
        accA += a * weight;
        weightSum += weight;
      }
      const dstOff = (oy * dstW + ox) * 4;
      if (Math.abs(weightSum) > 1.0e-6) {
        const outA = accA / weightSum;
        if (outA > 1.0e-5) {
          out[dstOff] = toByte(accR / weightSum / outA);
          out[dstOff + 1] = toByte(accG / weightSum / outA);
          out[dstOff + 2] = toByte(accB / weightSum / outA);
          out[dstOff + 3] = toByte(outA);
        }
      } else {
        const sy = Math.max(0, Math.min(srcH - 1, baseIdx));
        const off = (sy * dstW + ox) * 4;
        const a = horiz[off + 3];
        if (a > 1.0e-5) {
          out[dstOff] = toByte(horiz[off]);
          out[dstOff + 1] = toByte(horiz[off + 1]);
          out[dstOff + 2] = toByte(horiz[off + 2]);
          out[dstOff + 3] = toByte(a);
        }
      }
    }
  }
  return out;
}

/**
 * 1D separable premultiplied-luma Unsharp Mask matching `SHARPEN_FRAGMENT`
 * (algebraically identical by linearity of BT.709 luma and Gaussian separability)
 * and opaque-identical to `applyCpuUnsharpMask`.
 */
function usmSharpenRgba(srcRgba, width, height, amount, radius, threshold) {
  const out = new Uint8Array(srcRgba);
  if (amount <= 0 || width <= 0 || height <= 0) return out;
  const count = width * height;
  const lumaPm = new Float64Array(count);
  for (let i = 0; i < count; i += 1) {
    const off = i * 4;
    const a = srcRgba[off + 3] / 255;
    lumaPm[i] =
      ((0.2126 * srcRgba[off] + 0.7152 * srcRgba[off + 1] + 0.0722 * srcRgba[off + 2]) / 255) * a;
  }

  const sigma = Math.max(0.5, radius);
  const kernelRadius = Math.min(6, Math.max(1, Math.ceil(sigma * 2.0)));
  const kernelLength = kernelRadius * 2 + 1;
  const kernel = new Float64Array(kernelLength);
  let kernelSum = 0;
  for (let offset = -kernelRadius; offset <= kernelRadius; offset += 1) {
    const weight = Math.exp(-(offset * offset) / (2 * sigma * sigma));
    kernel[offset + kernelRadius] = weight;
    kernelSum += weight;
  }
  for (let i = 0; i < kernelLength; i += 1) {
    kernel[i] /= kernelSum;
  }

  const horizontal = new Float64Array(count);
  for (let y = 0; y < height; y += 1) {
    const rowStart = y * width;
    for (let x = 0; x < width; x += 1) {
      let sum = 0;
      for (let dx = -kernelRadius; dx <= kernelRadius; dx += 1) {
        const sx = x + dx < 0 ? 0 : x + dx >= width ? width - 1 : x + dx;
        sum += lumaPm[rowStart + sx] * kernel[dx + kernelRadius];
      }
      horizontal[rowStart + x] = sum;
    }
  }

  const blurred = new Float64Array(count);
  for (let y = 0; y < height; y += 1) {
    const rowStart = y * width;
    for (let x = 0; x < width; x += 1) {
      let sum = 0;
      for (let dy = -kernelRadius; dy <= kernelRadius; dy += 1) {
        const sy = y + dy < 0 ? 0 : y + dy >= height ? height - 1 : y + dy;
        sum += horizontal[sy * width + x] * kernel[dy + kernelRadius];
      }
      blurred[rowStart + x] = sum;
    }
  }

  const gain = amount / 100.0;
  const cutoff = threshold / 255.0;
  for (let i = 0; i < count; i += 1) {
    const off = i * 4;
    const a = srcRgba[off + 3] / 255;
    let pmR = (srcRgba[off] / 255) * a;
    let pmG = (srcRgba[off + 1] / 255) * a;
    let pmB = (srcRgba[off + 2] / 255) * a;
    const delta = lumaPm[i] - blurred[i];
    if (Math.abs(delta) > cutoff) {
      const adj = delta * gain;
      pmR += adj;
      pmG += adj;
      pmB += adj;
    }
    if (a > 1.0e-5) {
      out[off] = toByte(pmR / a);
      out[off + 1] = toByte(pmG / a);
      out[off + 2] = toByte(pmB / a);
      out[off + 3] = srcRgba[off + 3];
    } else {
      out[off] = 0;
      out[off + 1] = 0;
      out[off + 2] = 0;
      out[off + 3] = 0;
    }
  }
  return out;
}

function runSpatialPipeline(srcRgba, srcW, srcH, dstW, dstH, antiMoire) {
  let working = srcRgba;
  if (antiMoire.enabled && antiMoire.descreen > 0) {
    working = descreenRgba(working, srcW, srcH, antiMoire.descreen);
  }
  if (srcW !== dstW || srcH !== dstH) {
    working = resampleRgba(working, srcW, srcH, dstW, dstH, antiMoire.interpolation);
  }
  if (antiMoire.enabled && antiMoire.sharpenEnabled && antiMoire.sharpenAmount > 0) {
    working = usmSharpenRgba(
      working,
      dstW,
      dstH,
      antiMoire.sharpenAmount,
      antiMoire.sharpenRadius,
      antiMoire.sharpenThreshold,
    );
  }
  return working;
}

/**
 * Deterministic 32x32 manga benchmark image:
 * - Top-left (0..15, 0..15): 1px high-frequency screentone checkerboard
 * - Top-right (16..31, 0..15): warm manga paper with 1px horizontal/vertical/diagonal black ink lines
 * - Bottom-left (0..15, 16..27): multi-channel color gradient + blue accent stripes
 * - Bottom-right (16..31, 16..27): 2x2 halftone dots + subtle low-contrast gray line at y=22
 * - Bottom strip (0..31, 28..31): premultiplied-alpha edge test (A=255, A=128, A=32, and A=0 with magenta RGB)
 */
function buildSpatialBenchmarkImage() {
  const width = 32;
  const height = 32;
  const rgba = new Uint8Array(width * height * 4);

  const setPixel = (x, y, r, g, b, a) => {
    const off = (y * width + x) * 4;
    rgba[off] = r;
    rgba[off + 1] = g;
    rgba[off + 2] = b;
    rgba[off + 3] = a;
  };

  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      if (y >= 28) {
        if (y === 28) setPixel(x, y, 40, 220, 240, 255);
        else if (y === 29) setPixel(x, y, 200, 100, 50, 128);
        else if (y === 30) setPixel(x, y, 180, 200, 60, 32);
        else setPixel(x, y, 255, 0, 255, 0);
      } else if (y < 16 && x < 16) {
        const tone = ((x + y) & 1) === 0 ? 240 : 24;
        setPixel(x, y, tone, tone, tone, 255);
      } else if (y < 16 && x >= 16) {
        const isInk = x === 20 || y === 6 || x - 16 === y;
        if (isInk) setPixel(x, y, 16, 16, 16, 255);
        else setPixel(x, y, 244, 240, 232, 255);
      } else if (x < 16) {
        const r = Math.round((x / 15) * 240);
        const g = Math.round(((y - 16) / 11) * 220);
        const b = (x & 2) === 0 ? 210 : 48;
        setPixel(x, y, r, g, b, 255);
      } else {
        if (y === 22) {
          setPixel(x, y, 92, 92, 92, 255);
        } else {
          const dot = x % 2 === 0 && y % 2 === 0 ? 20 : 230;
          setPixel(x, y, dot, dot, dot, 255);
        }
      }
    }
  }
  return { width, height, rgba };
}

const COLOR_SAMPLES = [
  { name: 'black', rgba: [0, 0, 0, 255] },
  { name: 'white', rgba: [255, 255, 255, 255] },
  { name: 'gray_dark', rgba: [64, 64, 64, 255] },
  { name: 'gray_mid', rgba: [128, 128, 128, 255] },
  { name: 'gray_light', rgba: [210, 210, 210, 255] },
  { name: 'red', rgba: [255, 0, 0, 255] },
  { name: 'green', rgba: [0, 255, 0, 255] },
  { name: 'blue', rgba: [0, 0, 255, 255] },
  { name: 'yellow', rgba: [255, 255, 0, 255] },
  { name: 'cyan', rgba: [0, 255, 255, 255] },
  { name: 'magenta', rgba: [255, 0, 255, 255] },
  { name: 'high_sat_orange', rgba: [240, 88, 16, 255] },
  { name: 'high_sat_teal', rgba: [16, 196, 176, 255] },
  { name: 'low_luma_plum', rgba: [36, 18, 48, 255] },
  { name: 'warm_skin', rgba: [224, 176, 144, 255] },
  { name: 'semitransparent_edge', rgba: [200, 100, 50, 128] },
];

async function buildGoldenDocument() {
  const types = await import(FILTER_TYPES_URL);
  const renderer = await import(FILTER_RENDERER_URL);

  const {
    DEFAULT_MANGA_FILTER,
    MANGA_FILTER_PRESETS,
    MANGA_FILTER_PRESET_LIST,
    sanitizeMangaFilter,
    computeLevelCurveLUT,
    getMangaFilterSignature,
  } = types;
  const { applyColorPipelinePixel } = renderer;

  const presets = {};
  const presetSignatures = {};
  for (const item of MANGA_FILTER_PRESET_LIST) {
    presets[item.id] = sanitizeMangaFilter(item.filter);
    presetSignatures[item.id] = getMangaFilterSignature(presets[item.id]);
  }

  const levelLutDefinitions = [
    {
      id: 'bwClean',
      level: presets.bwClean.level,
    },
    {
      id: 'nightSoft',
      level: presets.nightSoft.level,
    },
    {
      id: 'customAsymmetricBias',
      level: sanitizeMangaFilter({
        level: { enabled: true, black: 12, white: 88, center: 35, minimum: 5, maximum: 95 },
      }).level,
    },
  ];

  const levelLutCases = levelLutDefinitions.map(({ id, level }) => ({
    id,
    level,
    lut: computeLevelCurveLUT(level, 256).map((value) => toByte(value)),
  }));

  const colorOnly = (partial) =>
    sanitizeMangaFilter({
      ...DEFAULT_MANGA_FILTER,
      ...partial,
      antiMoire: { ...DEFAULT_MANGA_FILTER.antiMoire, enabled: false },
    });

  const colorCaseDefs = [
    {
      id: 'preset_bwClean',
      presetId: 'bwClean',
      mangaFilter: colorOnly({
        level: presets.bwClean.level,
        monochrome: presets.bwClean.monochrome,
      }),
    },
    {
      id: 'preset_warmPaper',
      presetId: 'warmPaper',
      mangaFilter: colorOnly({
        colorTone: presets.warmPaper.colorTone,
      }),
    },
    {
      id: 'preset_nightSoft',
      presetId: 'nightSoft',
      mangaFilter: colorOnly({
        level: presets.nightSoft.level,
      }),
    },
    {
      id: 'custom_level',
      mangaFilter: colorOnly({
        level: { enabled: true, black: 12, white: 88, center: 35, minimum: 5, maximum: 95 },
      }),
    },
    {
      id: 'custom_monochrome',
      mangaFilter: colorOnly({
        monochrome: { enabled: true, intensity: 75, tintColor: '#d8e6ff' },
      }),
    },
    {
      id: 'custom_colorTone',
      mangaFilter: colorOnly({
        colorTone: {
          enabled: true,
          darkColor: '#1b2234',
          lightColor: '#f7ecd4',
          toneAmount: 70,
          desaturation: 65,
        },
      }),
    },
    {
      id: 'custom_hsv_pos50_neg40',
      mangaFilter: colorOnly({
        hsv: { enabled: true, hue: 25, saturation: 50, value: -40 },
      }),
    },
    {
      id: 'custom_hsv_neg40_pos35',
      mangaFilter: colorOnly({
        hsv: { enabled: true, hue: -35, saturation: -40, value: 35 },
      }),
    },
    {
      id: 'custom_colorSelect_red',
      mangaFilter: colorOnly({
        colorSelect: { enabled: true, hue: 0, range: 30, curve: 10 },
      }),
    },
    {
      id: 'custom_chain_all',
      mangaFilter: colorOnly({
        level: { enabled: true, black: 6, white: 94, center: 46, minimum: 2, maximum: 98 },
        hsv: { enabled: true, hue: 18, saturation: 40, value: -15 },
        colorSelect: { enabled: true, hue: 0, range: 30, curve: 10 },
        monochrome: { enabled: true, intensity: 35, tintColor: '#f4efe6' },
        colorTone: {
          enabled: true,
          darkColor: '#1c1917',
          lightColor: '#f3ead8',
          toneAmount: 40,
          desaturation: 50,
        },
      }),
    },
  ];

  const colorCases = colorCaseDefs.map((def) => {
    const expectedRgba = COLOR_SAMPLES.map(({ rgba: [r, g, b, a] }) => {
      const [outR, outG, outB] = applyColorPipelinePixel(
        r / 255,
        g / 255,
        b / 255,
        def.mangaFilter,
        {},
      );
      return [toByte(outR), toByte(outG), toByte(outB), a];
    });
    return {
      id: def.id,
      ...(def.presetId ? { presetId: def.presetId } : {}),
      mangaFilter: def.mangaFilter,
      expectedRgba,
    };
  });

  const benchmark = buildSpatialBenchmarkImage();
  const makeAntiMoire = (overrides) =>
    sanitizeMangaFilter({
      antiMoire: {
        ...DEFAULT_MANGA_FILTER.antiMoire,
        enabled: true,
        descreen: 0,
        sharpenEnabled: false,
        ...overrides,
      },
    }).antiMoire;

  const spatialCaseDefs = [
    {
      id: 'resample_lanczos3_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({ interpolation: 'lanczos3' }),
    },
    {
      id: 'resample_spline36_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({ interpolation: 'spline36' }),
    },
    {
      id: 'resample_mitchell_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({ interpolation: 'mitchell' }),
    },
    {
      id: 'resample_bicubic_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({ interpolation: 'bicubic' }),
    },
    {
      id: 'resample_bilinear_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({ interpolation: 'bilinear' }),
    },
    {
      id: 'descreen_40_32x32',
      targetWidth: 32,
      targetHeight: 32,
      antiMoire: makeAntiMoire({ interpolation: 'bilinear', descreen: 40 }),
    },
    {
      id: 'usm_100_1p2_4_32x32',
      targetWidth: 32,
      targetHeight: 32,
      antiMoire: makeAntiMoire({
        interpolation: 'bilinear',
        sharpenEnabled: true,
        sharpenAmount: 100,
        sharpenRadius: 1.2,
        sharpenThreshold: 4,
      }),
    },
    {
      id: 'descreen40_spline36_usm_16x16',
      targetWidth: 16,
      targetHeight: 16,
      antiMoire: makeAntiMoire({
        interpolation: 'spline36',
        descreen: 40,
        sharpenEnabled: true,
        sharpenAmount: 100,
        sharpenRadius: 1.2,
        sharpenThreshold: 4,
      }),
    },
  ];

  const spatialCases = spatialCaseDefs.map((def) => {
    const pixels = runSpatialPipeline(
      benchmark.rgba,
      benchmark.width,
      benchmark.height,
      def.targetWidth,
      def.targetHeight,
      def.antiMoire,
    );
    return {
      id: def.id,
      targetWidth: def.targetWidth,
      targetHeight: def.targetHeight,
      antiMoire: def.antiMoire,
      rgbaHex: rgbaBytesToHex(pixels),
    };
  });

  return {
    schemaVersion: 1,
    generator: 'scripts/export-filter-golden.cjs',
    conventions: {
      pixelFormat: 'RGBA8_STRAIGHT',
      hexEncoding: 'lowercase_rrggbbaa_row_major',
      quantization: 'round(clamp(v, 0, 1) * 255)',
      luma: 'BT.709(0.2126, 0.7152, 0.0722)',
      descreenSigma: '0.3 + (descreen / 100) * 2.4',
      colorOrder: ['level', 'hsv', 'colorSelect', 'monochrome', 'colorTone', 'basic'],
      spatialOrder: ['descreen', 'resample', 'usm'],
    },
    presets,
    presetSignatures,
    levelLutCases,
    colorSamples: COLOR_SAMPLES,
    colorCases,
    spatialInput: {
      width: benchmark.width,
      height: benchmark.height,
      rgbaHex: rgbaBytesToHex(benchmark.rgba),
    },
    spatialCases,
  };
}

function serializeGoldenDocument(doc) {
  const pretty = JSON.stringify(doc, null, 2);
  // Keep flat numeric arrays (RGBA 4-tuples and 256-entry LUTs) compact on one line
  // for clean diffs and fast zero-dependency parsing while keeping standard JSON.
  const compact = pretty.replace(
    /\[\n\s+((?:-?\d+(?:\.\d+)?(?:,\n\s+)?)+)\n\s+\]/g,
    (_, body) => `[${body.replace(/\s+/g, ' ').replace(/, /g, ',')}]`,
  );
  return `${compact}\n`;
}

async function main() {
  const args = process.argv.slice(2);
  const writeMode = args.includes('--write');
  const checkMode = args.includes('--check');
  if (!writeMode && !checkMode) {
    console.error('Usage: node scripts/export-filter-golden.cjs [--write | --check]');
    process.exit(2);
  }
  if (writeMode && checkMode) {
    console.error('Specify only one of --write or --check');
    process.exit(2);
  }

  const doc = await buildGoldenDocument();
  const serialized = serializeGoldenDocument(doc);
  const bytes = Buffer.byteLength(serialized, 'utf8');

  if (writeMode) {
    fs.mkdirSync(path.dirname(GOLDEN_PATH), { recursive: true });
    fs.writeFileSync(GOLDEN_PATH, serialized, 'utf8');
    console.log(
      `Wrote ${path.relative(REPO_ROOT, GOLDEN_PATH)} (${bytes} bytes, ` +
        `${Object.keys(doc.presets).length} presets, ` +
        `${doc.levelLutCases.length} level LUTs, ` +
        `${doc.colorCases.length} color cases x ${doc.colorSamples.length} samples, ` +
        `${doc.spatialCases.length} spatial cases)`,
    );
    return;
  }

  if (!fs.existsSync(GOLDEN_PATH)) {
    console.error(`Missing golden fixture: ${path.relative(REPO_ROOT, GOLDEN_PATH)}`);
    console.error('Run `node scripts/export-filter-golden.cjs --write` to generate it.');
    process.exit(1);
  }
  const existing = fs.readFileSync(GOLDEN_PATH, 'utf8');
  if (existing !== serialized) {
    console.error(`Golden fixture drift detected in ${path.relative(REPO_ROOT, GOLDEN_PATH)}!`);
    console.error('Run `node scripts/export-filter-golden.cjs --write` if this change is intentional.');
    process.exit(1);
  }
  console.log(
    `OK: ${path.relative(REPO_ROOT, GOLDEN_PATH)} matches current reference (${bytes} bytes, zero drift)`,
  );
}

module.exports = {
  GOLDEN_PATH,
  COLOR_SAMPLES,
  buildGoldenDocument,
  serializeGoldenDocument,
  buildSpatialBenchmarkImage,
  descreenRgba,
  resampleRgba,
  usmSharpenRgba,
  runSpatialPipeline,
  rgbaBytesToHex,
  hexToRgbaBytes,
};

if (require.main === module) {
  main().catch((error) => {
    console.error(error);
    process.exit(1);
  });
}
