'use strict';

/**
 * Module B4 Web Sharpness & Anti-Moiré Quantitative Gate.
 *
 * Pure-code deterministic 3-zone synthetic target charts (zero binary assets in Git):
 * - Zone A (top-left): crisp 1px / 2px / 3px pure black (0) strokes on pure white (255)
 * - Zone B (top-right): 45-degree periodic halftone dots (3px & 4px periods)
 * - Zone C (bottom half): 0..255 linear grayscale ramp + 64px pure white/black pads
 *
 * Enforces fail-closed quantitative thresholds B4-1, B4-2, B4-3, and B4-5 on the
 * Web scale-adaptive anti-moiré pipeline, Area kernel, and Canvas2D target-space fix.
 */

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const {
  GOLDEN_PATH,
  evalAxisWeight,
  computeAxisRadius,
  resampleRgba,
  runSpatialPipeline,
  hexToRgbaBytes,
} = require('./export-filter-golden.cjs');

const FILTER_TYPES_URL = pathToFileURL(
  path.join(__dirname, '..', 'web/reader/host/ReaderFilterTypes.ts'),
).href;
const FILTER_RENDERER_URL = pathToFileURL(
  path.join(__dirname, '..', 'web/reader/host/WebGLFilterRenderer.ts'),
).href;

function toByte(v) {
  if (!(v > 0)) return 0;
  if (v >= 1) return 255;
  return Math.round(v * 255);
}

/**
 * Builds the deterministic 3-zone synthetic target image (single-channel opaque luma 0..255).
 * Returns the pixel buffer plus exact Zone A stroke center metadata for B4-1/B4-2 assertions.
 */
function buildSyntheticTargetChart(width, height) {
  const halfW = width >> 1;
  const halfH = height >> 1;
  const buf = new Uint8Array(width * height);
  buf.fill(255);

  const strokes = { 1: [], 2: [], 3: [] };

  // Zone A (top-left): high-density 1px, 2px, 3px pure black horizontal/vertical/diagonal
  // stroke grids (spacing >= 16px >= 6px so adjacent strokes never merge physically).
  const pad = 24;
  const bandH = Math.floor((halfH - pad * 2) / 3);
  const widths = [1, 2, 3];
  for (let b = 0; b < widths.length; b += 1) {
    const sw = widths[b];
    const yStart = pad + b * bandH;
    const yEnd = yStart + bandH - 12;
    const xGridEnd = pad + Math.floor((halfW - pad * 2) * 0.68);
    const xDiagStart = xGridEnd + 20;
    const xDiagEnd = halfW - pad;

    // Intersecting horizontal + vertical stroke grid (models kanji / speech-bubble glyph strokes)
    const step = 28;
    const xs = [];
    for (let cx = pad + 10; cx + sw < xGridEnd - 10; cx += step) {
      xs.push(cx);
      for (let y = yStart + 8; y < yEnd - 8; y += 1) {
        for (let dx = 0; dx < sw; dx += 1) {
          buf[y * width + (cx + dx)] = 0;
        }
      }
    }
    for (let cy = yStart + 12; cy + sw < yEnd - 12; cy += step) {
      for (let x = pad + 8; x < xGridEnd - 8; x += 1) {
        for (let dy = 0; dy < sw; dy += 1) {
          buf[(cy + dy) * width + x] = 0;
        }
      }
      for (const cx of xs) {
        // Stroke-core grid sample point
        strokes[sw].push([cx + (sw - 1) * 0.5, cy + (sw - 1) * 0.5]);
      }
    }

    // 45-degree diagonal strokes
    const diagSpan = Math.min(xDiagEnd - xDiagStart, yEnd - yStart) - 16;
    for (let offset = 0; offset < diagSpan - 16; offset += 28) {
      for (let t = 0; t + offset < diagSpan; t += 1) {
        const x = xDiagStart + t + offset;
        const y = yStart + 8 + t;
        for (let d = 0; d < sw; d += 1) {
          if (x + d < xDiagEnd) buf[y * width + (x + d)] = 0;
        }
      }
    }
  }

  // Zone B (top-right): 45-degree periodic halftone dots (left half period=3, right half period=4)
  const bMidX = halfW + ((width - halfW) >> 1);
  for (let y = 0; y < halfH; y += 1) {
    const row = y * width;
    for (let x = halfW; x < width; x += 1) {
      const period = x < bMidX ? 3 : 4;
      const isDot = (x + y) % period === 0;
      buf[row + x] = isDot ? 0 : 255;
    }
  }

  // Zone C (bottom half): 64px pure white & black pads + horizontal 0..255 linear gray ramp
  const padSize = Math.min(64, Math.floor((height - halfH) / 4));
  for (let y = halfH; y < height; y += 1) {
    const row = y * width;
    const relY = y - halfH;
    if (relY < padSize) {
      // Pure white reference pad (left half) and pure black reference pad (right half)
      for (let x = 0; x < halfW; x += 1) buf[row + x] = 255;
      for (let x = halfW; x < width; x += 1) buf[row + x] = 0;
    } else if (relY >= height - halfH - padSize) {
      for (let x = 0; x < halfW; x += 1) buf[row + x] = 0;
      for (let x = halfW; x < width; x += 1) buf[row + x] = 255;
    } else {
      for (let x = 0; x < width; x += 1) {
        buf[row + x] = Math.round((x * 255) / (width - 1));
      }
    }
  }

  return { width, height, luma: buf, strokes };
}

/**
 * Fast single-channel opaque reference equivalent of `descreenRgbaBySigma` + `resampleRgba` + `usmSharpenRgba`.
 * Algebraically identical for opaque grayscale images (`R=G=B, A=255`), enabling full `2400x3200 -> 1128x1504`
 * B4 gate execution in ~1 second under Node.
 */
function descreenLumaBySigma(src, width, height, sigma) {
  if (!(sigma >= 0.30)) return new Uint8Array(src);
  const radius = Math.min(10, Math.max(1, Math.ceil(sigma * 2.5)));
  const kLen = radius * 2 + 1;
  const kernel = new Float64Array(kLen);
  let kSum = 0;
  for (let k = -radius; k <= radius; k += 1) {
    const w = Math.exp(-(k * k) / (2 * sigma * sigma));
    kernel[k + radius] = w;
    kSum += w;
  }
  for (let i = 0; i < kLen; i += 1) kernel[i] /= kSum;

  const horiz = new Float32Array(width * height);
  const maxX = width - 1;
  for (let y = 0; y < height; y += 1) {
    const row = y * width;
    for (let x = 0; x < width; x += 1) {
      let acc = 0;
      for (let k = -radius; k <= radius; k += 1) {
        const sx = x + k < 0 ? 0 : x + k > maxX ? maxX : x + k;
        acc += src[row + sx] * kernel[k + radius];
      }
      horiz[row + x] = acc / 255;
    }
  }

  const out = new Uint8Array(width * height);
  const maxY = height - 1;
  for (let y = 0; y < height; y += 1) {
    const row = y * width;
    for (let x = 0; x < width; x += 1) {
      let acc = 0;
      for (let k = -radius; k <= radius; k += 1) {
        const sy = y + k < 0 ? 0 : y + k > maxY ? maxY : y + k;
        acc += horiz[sy * width + x] * kernel[k + radius];
      }
      out[row + x] = toByte(acc);
    }
  }
  return out;
}

function resampleLuma(src, srcW, srcH, dstW, dstH, mode) {
  if (srcW === dstW && srcH === dstH) return new Uint8Array(src);

  const scaleX = srcW / dstW;
  const ratioX = Math.max(1.0, scaleX);
  const radiusX = computeAxisRadius(scaleX, mode);
  const maxTapsX = radiusX * 2 + 1;
  const xStarts = new Int32Array(dstW);
  const xCounts = new Int32Array(dstW);
  const xWeights = new Float32Array(dstW * maxTapsX);
  const xIndices = new Int32Array(dstW * maxTapsX);

  for (let ox = 0; ox < dstW; ox += 1) {
    const srcX = (ox + 0.5) * scaleX;
    const baseIdx = Math.floor(srcX);
    const base = baseIdx + 0.5;
    let wSum = 0;
    let count = 0;
    const slot = ox * maxTapsX;
    for (let k = -radiusX; k <= radiusX; k += 1) {
      const w = evalAxisWeight(base + k, srcX, scaleX, ratioX, mode);
      if (Math.abs(w) < 1.0e-7) continue;
      const sx = baseIdx + k < 0 ? 0 : baseIdx + k >= srcW ? srcW - 1 : baseIdx + k;
      xIndices[slot + count] = sx;
      xWeights[slot + count] = w;
      wSum += w;
      count += 1;
    }
    xStarts[ox] = slot;
    xCounts[ox] = count;
    if (Math.abs(wSum) > 1.0e-6) {
      for (let i = 0; i < count; i += 1) xWeights[slot + i] /= wSum;
    } else {
      xCounts[ox] = 1;
      xIndices[slot] = Math.max(0, Math.min(srcW - 1, baseIdx));
      xWeights[slot] = 1;
    }
  }

  const horiz = new Float32Array(dstW * srcH);
  for (let y = 0; y < srcH; y += 1) {
    const srcRow = y * srcW;
    const dstRow = y * dstW;
    for (let ox = 0; ox < dstW; ox += 1) {
      const slot = xStarts[ox];
      const count = xCounts[ox];
      let acc = 0;
      for (let i = 0; i < count; i += 1) {
        acc += src[srcRow + xIndices[slot + i]] * xWeights[slot + i];
      }
      horiz[dstRow + ox] = acc / 255;
    }
  }

  const scaleY = srcH / dstH;
  const ratioY = Math.max(1.0, scaleY);
  const radiusY = computeAxisRadius(scaleY, mode);
  const out = new Uint8Array(dstW * dstH);
  const yIdxBuf = new Int32Array(radiusY * 2 + 1);
  const yWeightBuf = new Float32Array(radiusY * 2 + 1);

  for (let oy = 0; oy < dstH; oy += 1) {
    const srcY = (oy + 0.5) * scaleY;
    const baseIdx = Math.floor(srcY);
    const base = baseIdx + 0.5;
    let wSum = 0;
    let count = 0;
    for (let k = -radiusY; k <= radiusY; k += 1) {
      const w = evalAxisWeight(base + k, srcY, scaleY, ratioY, mode);
      if (Math.abs(w) < 1.0e-7) continue;
      const sy = baseIdx + k < 0 ? 0 : baseIdx + k >= srcH ? srcH - 1 : baseIdx + k;
      yIdxBuf[count] = sy * dstW;
      yWeightBuf[count] = w;
      wSum += w;
      count += 1;
    }
    if (Math.abs(wSum) > 1.0e-6) {
      for (let i = 0; i < count; i += 1) yWeightBuf[i] /= wSum;
    } else {
      count = 1;
      yIdxBuf[0] = Math.max(0, Math.min(srcH - 1, baseIdx)) * dstW;
      yWeightBuf[0] = 1;
    }
    const outRow = oy * dstW;
    for (let ox = 0; ox < dstW; ox += 1) {
      let acc = 0;
      for (let i = 0; i < count; i += 1) {
        acc += horiz[yIdxBuf[i] + ox] * yWeightBuf[i];
      }
      out[outRow + ox] = toByte(acc);
    }
  }
  return out;
}

function usmSharpenLuma(src, width, height, amount, radius, threshold) {
  if (amount <= 0) return new Uint8Array(src);
  const sigma = Math.max(0.5, radius);
  const kRad = Math.min(6, Math.max(1, Math.ceil(sigma * 2.0)));
  const kLen = kRad * 2 + 1;
  const kernel = new Float32Array(kLen);
  let kSum = 0;
  for (let k = -kRad; k <= kRad; k += 1) {
    const w = Math.exp(-(k * k) / (2 * sigma * sigma));
    kernel[k + kRad] = w;
    kSum += w;
  }
  for (let i = 0; i < kLen; i += 1) kernel[i] /= kSum;

  const horiz = new Float32Array(width * height);
  const maxX = width - 1;
  for (let y = 0; y < height; y += 1) {
    const row = y * width;
    for (let x = 0; x < width; x += 1) {
      let acc = 0;
      for (let dx = -kRad; dx <= kRad; dx += 1) {
        const sx = x + dx < 0 ? 0 : x + dx > maxX ? maxX : x + dx;
        acc += (src[row + sx] / 255) * kernel[dx + kRad];
      }
      horiz[row + x] = acc;
    }
  }

  const out = new Uint8Array(width * height);
  const gain = amount / 100;
  const cutoff = threshold / 255;
  const maxY = height - 1;
  for (let y = 0; y < height; y += 1) {
    const row = y * width;
    for (let x = 0; x < width; x += 1) {
      let blur = 0;
      for (let dy = -kRad; dy <= kRad; dy += 1) {
        const sy = y + dy < 0 ? 0 : y + dy > maxY ? maxY : y + dy;
        blur += horiz[sy * width + x] * kernel[dy + kRad];
      }
      const center = src[row + x] / 255;
      const delta = center - blur;
      const value = Math.abs(delta) > cutoff ? center + delta * gain : center;
      out[row + x] = toByte(value);
    }
  }
  return out;
}

function runSpatialLuma(src, srcW, srcH, dstW, dstH, opts, resolveScaleAdaptiveSpatial) {
  const spatial = resolveScaleAdaptiveSpatial(
    srcW,
    srcH,
    dstW,
    dstH,
    opts.descreen,
    opts.usmAmount,
    opts.scaleAdaptive,
  );
  let working = src;
  if (spatial.hasDescreen) {
    working = descreenLumaBySigma(working, srcW, srcH, spatial.effSigma);
  }
  if (srcW !== dstW || srcH !== dstH) {
    working = resampleLuma(working, srcW, srcH, dstW, dstH, opts.interpolation);
  }
  if (spatial.effUSM > 0) {
    working = usmSharpenLuma(
      working,
      dstW,
      dstH,
      spatial.effUSM,
      opts.usmRadius ?? 1.15,
      opts.usmThreshold ?? 4,
    );
  }
  return { luma: working, spatial };
}

function sampleStrokeMinLuma(dst, dstW, dstH, srcW, srcH, strokePoints) {
  const scaleX = dstW / srcW;
  const scaleY = dstH / srcH;
  const samples = [];
  for (const [sx, sy] of strokePoints) {
    const dx = Math.round((sx + 0.5) * scaleX - 0.5);
    const dy = Math.round((sy + 0.5) * scaleY - 0.5);
    // Search a 3x3 neighborhood around projected stroke center to locate exact stroke core.
    let best = 255;
    for (let oy = -1; oy <= 1; oy += 1) {
      const py = Math.max(0, Math.min(dstH - 1, dy + oy));
      for (let ox = -1; ox <= 1; ox += 1) {
        const px = Math.max(0, Math.min(dstW - 1, dx + ox));
        const val = dst[py * dstW + px];
        if (val < best) best = val;
      }
    }
    samples.push(best);
  }
  samples.sort((a, b) => a - b);
  return samples;
}

function percentile(sorted, p) {
  if (sorted.length === 0) return 0;
  const idx = Math.min(sorted.length - 1, Math.max(0, Math.floor((sorted.length - 1) * p)));
  return sorted[idx];
}

function zoneAEdgeGradientP95(buf, w, h) {
  const xEnd = (w >> 1) - 2;
  const yEnd = (h >> 1) - 2;
  const grads = [];
  for (let y = 2; y < yEnd; y += 1) {
    const row = y * w;
    for (let x = 2; x < xEnd; x += 1) {
      const gx = buf[row + x + 1] - buf[row + x - 1];
      const gy = buf[(y + 1) * w + x] - buf[(y - 1) * w + x];
      const mag = Math.hypot(gx, gy) * 0.5;
      if (mag > 0) grads.push(mag);
    }
  }
  grads.sort((a, b) => a - b);
  return percentile(grads, 0.95);
}

function zoneBBeat8Std(buf, w, h, xStart, xEnd, yStart, yEnd) {
  const blockMeans = [];
  for (let by = yStart; by + 8 <= yEnd; by += 8) {
    for (let bx = xStart; bx + 8 <= xEnd; bx += 8) {
      let sum = 0;
      for (let y = by; y < by + 8; y += 1) {
        const row = y * w;
        for (let x = bx; x < bx + 8; x += 1) {
          sum += buf[row + x];
        }
      }
      blockMeans.push(sum / 64);
    }
  }
  const mean = blockMeans.reduce((a, b) => a + b, 0) / blockMeans.length;
  let variance = 0;
  for (const m of blockMeans) {
    const diff = m - mean;
    variance += diff * diff;
  }
  return Math.sqrt(variance / blockMeans.length);
}

function computePsnrAndMaxDiff(actual, expected) {
  let maxDiff = 0;
  let sumSq = 0;
  for (let i = 0; i < actual.length; i += 1) {
    const d = Math.abs(actual[i] - expected[i]);
    if (d > maxDiff) maxDiff = d;
    sumSq += d * d;
  }
  const psnr = sumSq === 0 ? 999 : 10 * Math.log10((255 * 255) / (sumSq / actual.length));
  return { maxDiff, psnr };
}

test('B4-1: near-1:1 (r >= 0.85) zero-blur passthrough and r=1.00 0-LSB identity', async () => {
  const { resolveScaleAdaptiveSpatial } = await import(FILTER_TYPES_URL);

  // 1. r = 1.00 (1200x1600 -> 1200x1600): exact 0-LSB identity
  const chart100 = buildSyntheticTargetChart(1200, 1600);
  const res100 = runSpatialLuma(
    chart100.luma,
    1200,
    1600,
    1200,
    1600,
    { descreen: 25, usmAmount: 40, scaleAdaptive: true, interpolation: 'mitchell' },
    resolveScaleAdaptiveSpatial,
  );
  assert.equal(res100.spatial.effSigma, 0, 'r=1.00 must have effSigma === 0');
  assert.equal(res100.spatial.hasDescreen, false, 'r=1.00 must bypass descreen');
  assert.equal(res100.spatial.effUSM, 0, 'r=1.00 must bypass USM');
  const diff100 = computePsnrAndMaxDiff(res100.luma, chart100.luma);
  assert.equal(diff100.maxDiff, 0, `r=1.00 must be 0-LSB identity, got maxAbsDiff=${diff100.maxDiff}`);

  // 2. r = 0.88 (1280x1706 -> 1128x1504): zero blur, Zone A 1px/2px/3px stroke minLuma <= 5
  const chart088 = buildSyntheticTargetChart(1280, 1706);
  const res088 = runSpatialLuma(
    chart088.luma,
    1280,
    1706,
    1128,
    1504,
    { descreen: 25, usmAmount: 40, scaleAdaptive: true, interpolation: 'mitchell' },
    resolveScaleAdaptiveSpatial,
  );
  assert.equal(res088.spatial.effSigma, 0, 'r=0.88 must have effSigma === 0');
  assert.equal(res088.spatial.hasDescreen, false, 'r=0.88 must bypass descreen');
  assert.equal(res088.spatial.effUSM, 0, 'r=0.88 must bypass USM');

  // Zero-blur equivalence: r=0.88 adaptive output must be 0-LSB identical to pure Mitchell.
  const pure088 = resampleLuma(chart088.luma, 1280, 1706, 1128, 1504, 'mitchell');
  assert.equal(computePsnrAndMaxDiff(res088.luma, pure088).maxDiff, 0, 'r=0.88 adaptive must match pure Mitchell 0-LSB');

  const allZoneA088 = [
    ...sampleStrokeMinLuma(res088.luma, 1128, 1504, 1280, 1706, chart088.strokes[1]),
    ...sampleStrokeMinLuma(res088.luma, 1128, 1504, 1280, 1706, chart088.strokes[2]),
    ...sampleStrokeMinLuma(res088.luma, 1128, 1504, 1280, 1706, chart088.strokes[3]),
  ];
  const minZoneA088 = Math.min(...allZoneA088);
  assert.ok(
    minZoneA088 <= 5,
    `B4-1 r=0.88 Zone A 1px/2px/3px stroke minLuma=${minZoneA088} exceeded 5`,
  );
});

test('B4-2 & B4-3: r=0.47 (2400x3200 -> 1128x1504) stroke blackness, edge gradient >= 0.92, and halftone beat suppression <= 0.75', async () => {
  const { resolveScaleAdaptiveSpatial } = await import(FILTER_TYPES_URL);

  const srcW = 2400;
  const srcH = 3200;
  const dstW = 1128;
  const dstH = 1504;
  const chart = buildSyntheticTargetChart(srcW, srcH);

  // Adaptive anti-moiré (Mitchell + D=25 + USM=40 + scaleAdaptive=true)
  const adaptive = runSpatialLuma(
    chart.luma,
    srcW,
    srcH,
    dstW,
    dstH,
    { descreen: 25, usmAmount: 40, usmRadius: 1.15, usmThreshold: 4, scaleAdaptive: true, interpolation: 'mitchell' },
    resolveScaleAdaptiveSpatial,
  );

  // B4-2a: projected screen-space sigma == 0.42 +- 1e-6
  const sigmaDst = adaptive.spatial.effSigma * adaptive.spatial.scaleRatio;
  assert.ok(
    Math.abs(sigmaDst - 0.42) <= 1e-6,
    `B4-2 expected sigma_dst == 0.42 +- 1e-6, got ${sigmaDst}`,
  );

  // B4-2b: Zone A 2px & 3px strokes retain crisp pure-black core (P10 <= 18)
  for (const sw of [2, 3]) {
    const samples = sampleStrokeMinLuma(adaptive.luma, dstW, dstH, srcW, srcH, chart.strokes[sw]);
    const p10 = percentile(samples, 0.10);
    assert.ok(
      p10 <= 18,
      `B4-2 r=0.47 Zone A ${sw}px stroke P10 luma=${p10} exceeded 18 (text washed out!)`,
    );
  }

  // Regression guard: prove the legacy broken preFactor=2 box-downsample + source-space descreen=40
  // fails B4-2 catastrophically (P10 > 75), confirming this gate catches coordinate-space regressions.
  const halfW = srcW >> 1;
  const halfH = srcH >> 1;
  const preShrunk = new Uint8Array(halfW * halfH);
  for (let y = 0; y < halfH; y += 1) {
    for (let x = 0; x < halfW; x += 1) {
      const s =
        chart.luma[(y * 2) * srcW + x * 2] +
        chart.luma[(y * 2) * srcW + x * 2 + 1] +
        chart.luma[(y * 2 + 1) * srcW + x * 2] +
        chart.luma[(y * 2 + 1) * srcW + x * 2 + 1];
      preShrunk[y * halfW + x] = (s + 2) >> 2;
    }
  }
  const legacyBroken = resampleLuma(
    descreenLumaBySigma(preShrunk, halfW, halfH, 0.3 + (40 / 100) * 2.4),
    halfW,
    halfH,
    dstW,
    dstH,
    'mitchell',
  );
  const broken2pxP10 = percentile(
    sampleStrokeMinLuma(legacyBroken, dstW, dstH, srcW, srcH, chart.strokes[2]),
    0.10,
  );
  assert.ok(
    broken2pxP10 > 75,
    `expected legacy broken preFactor=2+D40 to wash out 2px strokes (>75), got ${broken2pxP10}`,
  );

  // B4-2c: Zone A P95 edge gradient retention >= 0.92 vs pure Mitchell (D=0, USM=0)
  const pureMitchell = resampleLuma(chart.luma, srcW, srcH, dstW, dstH, 'mitchell');
  const gradAdaptive = zoneAEdgeGradientP95(adaptive.luma, dstW, dstH);
  const gradPure = zoneAEdgeGradientP95(pureMitchell, dstW, dstH);
  const retention = gradAdaptive / gradPure;
  assert.ok(
    retention >= 0.92,
    `B4-2 Zone A P95 gradient retention=${retention.toFixed(4)} < 0.92 (adaptive=${gradAdaptive.toFixed(2)}, pure=${gradPure.toFixed(2)})`,
  );

  // B4-3: Zone B (3px/4px 45-deg halftone) 8x8 macroblock beat energy suppression <= 0.75x
  // compared against sharp un-descreened Catmull-Rom & Lanczos3 (D=0).
  // Evaluate period=3 and period=4 sub-quadrants separately so their DC mean step does not dominate std.
  const catmull = resampleLuma(chart.luma, srcW, srcH, dstW, dstH, 'bicubic');
  const lanczos = resampleLuma(chart.luma, srcW, srcH, dstW, dstH, 'lanczos3');
  const bHalf = dstW >> 1;
  const bMidX = bHalf + ((dstW - bHalf) >> 1);
  const bY0 = 16;
  const bY1 = (dstH >> 1) - 16;
  const p3Adaptive = zoneBBeat8Std(adaptive.luma, dstW, dstH, bHalf + 16, bMidX - 16, bY0, bY1);
  const p3Catmull = zoneBBeat8Std(catmull, dstW, dstH, bHalf + 16, bMidX - 16, bY0, bY1);
  const p4Adaptive = zoneBBeat8Std(adaptive.luma, dstW, dstH, bMidX + 16, dstW - 16, bY0, bY1);
  const p4Catmull = zoneBBeat8Std(catmull, dstW, dstH, bMidX + 16, dstW - 16, bY0, bY1);
  const p4Lanczos = zoneBBeat8Std(lanczos, dstW, dstH, bMidX + 16, dstW - 16, bY0, bY1);
  const beatAdaptive = p3Adaptive + p4Adaptive;
  const beatCatmull = p3Catmull + p4Catmull;
  assert.ok(
    beatAdaptive <= 0.75 * beatCatmull,
    `B4-3 halftone beat suppression vs Catmull-Rom failed: adaptive=${beatAdaptive.toFixed(3)}, catmull=${beatCatmull.toFixed(3)}, ratio=${(beatAdaptive / beatCatmull).toFixed(3)}`,
  );
  assert.ok(
    p4Adaptive <= 0.75 * p4Lanczos,
    `B4-3 period=4 halftone beat suppression vs Lanczos3 failed: adaptive=${p4Adaptive.toFixed(3)}, lanczos=${p4Lanczos.toFixed(3)}, ratio=${(p4Adaptive / p4Lanczos).toFixed(3)}`,
  );
});

test('B4-5: cross-platform scaleAdaptiveCases parity, Area kernel exact box average, and Canvas2D target-space sigma', async () => {
  const { resolveScaleAdaptiveSpatial, sanitizeMangaFilter } = await import(FILTER_TYPES_URL);
  const { resolveCanvas2DDescreenSigma } = await import(FILTER_RENDERER_URL);

  const doc = JSON.parse(fs.readFileSync(GOLDEN_PATH, 'utf8'));
  assert.ok(Array.isArray(doc.scaleAdaptiveCases) && doc.scaleAdaptiveCases.length >= 10);
  const srcRgba = hexToRgbaBytes(doc.spatialInput.rgbaHex);

  // 1. Verify all scaleAdaptiveCases match within < 1e-6 on parameters and >= 48 dB / <= 2 LSB on rasters.
  for (const tc of doc.scaleAdaptiveCases) {
    const resolved = resolveScaleAdaptiveSpatial(
      tc.srcW,
      tc.srcH,
      tc.dstW,
      tc.dstH,
      tc.descreen,
      tc.usmAmount,
      tc.scaleAdaptive,
    );
    assert.ok(
      Math.abs(resolved.effSigma - tc.expectedEffSigma) < 1e-6,
      `${tc.id}: effSigma ${resolved.effSigma} != ${tc.expectedEffSigma}`,
    );
    assert.equal(resolved.effUSM, tc.expectedEffUSM, `${tc.id}: effUSM mismatch`);
    assert.equal(resolved.hasDescreen, tc.expectedHasDescreen, `${tc.id}: hasDescreen mismatch`);

    if (tc.rgbaHex) {
      const actual = runSpatialPipeline(
        srcRgba,
        tc.srcW,
        tc.srcH,
        tc.dstW,
        tc.dstH,
        {
          enabled: true,
          interpolation: tc.interpolation,
          descreen: tc.descreen,
          scaleAdaptive: tc.scaleAdaptive,
          dotKeep: false,
          sharpenEnabled: tc.usmAmount > 0,
          sharpenAmount: tc.usmAmount,
          sharpenRadius: tc.usmRadius,
          sharpenThreshold: tc.usmThreshold,
        },
        resolveScaleAdaptiveSpatial,
      );
      const expected = hexToRgbaBytes(tc.rgbaHex);
      const { maxDiff, psnr } = computePsnrAndMaxDiff(actual, expected);
      assert.ok(maxDiff <= 2, `${tc.id}: maxAbsDiff=${maxDiff} > 2 LSB`);
      assert.ok(psnr >= 48, `${tc.id}: PSNR=${psnr.toFixed(2)} dB < 48 dB`);
    }
  }

  // 2. Verify Area kernel exact 2x2 box average on a 4x4 checkerboard -> 2x2 uniform 128 gray.
  const checker = new Uint8Array(4 * 4 * 4);
  for (let y = 0; y < 4; y += 1) {
    for (let x = 0; x < 4; x += 1) {
      const v = (x + y) % 2 === 0 ? 255 : 1;
      const off = (y * 4 + x) * 4;
      checker[off] = v;
      checker[off + 1] = v;
      checker[off + 2] = v;
      checker[off + 3] = 255;
    }
  }
  const areaOut = resampleRgba(checker, 4, 4, 2, 2, 'area');
  for (let i = 0; i < 4; i += 1) {
    assert.equal(areaOut[i * 4], 128, '2x2 Area box average of {255,1,1,255} must be exact 128');
    assert.equal(areaOut[i * 4 + 3], 255);
  }

  // 3. Verify Canvas2D fallback strictly uses target-space sigma (`effSigma * r`, skip < 0.25)
  //    and never feeds source-space sigma into post-scale Canvas2D descreen.
  const antiMoire = sanitizeMangaFilter({
    antiMoire: { enabled: true, interpolation: 'mitchell', descreen: 25, scaleAdaptive: true, sharpenEnabled: true, sharpenAmount: 40 },
  }).antiMoire;
  assert.equal(resolveCanvas2DDescreenSigma(1200, 1600, 1200, 1600, antiMoire), 0);
  assert.equal(resolveCanvas2DDescreenSigma(1280, 1706, 1128, 1504, antiMoire), 0);
  assert.equal(resolveCanvas2DDescreenSigma(1000, 1000, 700, 700, antiMoire), 0);
  const sigma047 = resolveCanvas2DDescreenSigma(2400, 3200, 1128, 1504, antiMoire);
  assert.ok(Math.abs(sigma047 - 0.42) < 1e-6, `Canvas2D r=0.47 sigma must be 0.42, got ${sigma047}`);
  assert.equal(resolveCanvas2DDescreenSigma(2400, 3200, 480, 640, antiMoire), 0);
});
