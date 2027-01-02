'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const REPO_ROOT = path.join(__dirname, '../..');
const FILTER_TYPES = pathToFileURL(path.join(REPO_ROOT, 'web/reader/host/ReaderFilterTypes.ts')).href;
const FILTER_RENDERER = pathToFileURL(path.join(REPO_ROOT, 'web/reader/host/WebGLFilterRenderer.ts')).href;

const LEVEL_LIMITS = { enabled: true, black: 0, white: 100, center: 50, minimum: 0, maximum: 100 };

function loadFilterTypes() {
  return import(FILTER_TYPES);
}

const PAGE_SCALE = { WIDTH: 0, HEIGHT: 1, SCREEN: 2, ORIGINAL: 3 };
const READING_MODE = {
  SINGLE_PAGE: 0,
  DOUBLE_PAGE: 1,
  CONTINUOUS_VERTICAL: 2,
  CONTINUOUS_HORIZONTAL: 3,
  WEBTOON: 4,
};
const MAX_DIMENSION = 8192;
const MAX_PIXELS = 32_000_000;

function loadRenderer() {
  return import(FILTER_RENDERER);
}

async function computeSize(overrides = {}) {
  const { computeTargetFilterSize } = await loadFilterTypes();
  const {
    sourceWidth = 800,
    sourceHeight = 1200,
    pageScaleMode = PAGE_SCALE.WIDTH,
    readingMode = READING_MODE.SINGLE_PAGE,
    doublePage = false,
    readerWidth,
    shouldStretchPage = false,
    viewport = { width: 1000, height: 800 },
    devicePixelRatio = 2,
    options = {},
  } = overrides;
  return computeTargetFilterSize(
    sourceWidth,
    sourceHeight,
    pageScaleMode,
    readingMode,
    doublePage,
    readerWidth,
    shouldStretchPage,
    0,
    0,
    viewport,
    devicePixelRatio,
    options,
  );
}

function assertBudget(size, sourceWidth, sourceHeight, extra = '') {
  assert.ok(size.width >= 1 && size.height >= 1, `positive size ${extra}`);
  assert.ok(size.width <= MAX_DIMENSION, `width <= 8192 ${extra}: ${size.width}`);
  assert.ok(size.height <= MAX_DIMENSION, `height <= 8192 ${extra}: ${size.height}`);
  assert.ok(size.width * size.height <= MAX_PIXELS, `pixels <= 32M ${extra}: ${size.width}x${size.height}`);
  if (sourceWidth) assert.ok(size.width <= sourceWidth, `width <= source ${extra}: ${size.width} > ${sourceWidth}`);
  if (sourceHeight) assert.ok(size.height <= sourceHeight, `height <= source ${extra}: ${size.height} > ${sourceHeight}`);
}


function clamp01(value) {
  return Math.min(1, Math.max(0, value));
}

function rgbToHsvRef(r, g, b) {
  const maximum = Math.max(r, g, b);
  const minimum = Math.min(r, g, b);
  const delta = maximum - minimum;
  let hue = 0;
  if (delta > 1e-10) {
    if (maximum === r) hue = ((g - b) / delta) % 6;
    else if (maximum === g) hue = (b - r) / delta + 2;
    else hue = (r - g) / delta + 4;
    hue /= 6;
    if (hue < 0) hue += 1;
  }
  return [hue, maximum > 1e-10 ? delta / maximum : 0, maximum];
}

function hsvToRgbRef(hue, saturation, value) {
  const wrapped = hue - Math.floor(hue);
  const sector = Math.floor(wrapped * 6);
  const fraction = wrapped * 6 - sector;
  const p = value * (1 - saturation);
  const q = value * (1 - fraction * saturation);
  const t = value * (1 - (1 - fraction) * saturation);
  switch (((sector % 6) + 6) % 6) {
    case 0:
      return [value, t, p];
    case 1:
      return [q, value, p];
    case 2:
      return [p, value, t];
    case 3:
      return [p, q, value];
    case 4:
      return [t, p, value];
    default:
      return [value, p, q];
  }
}

function hsvEffectRef(r, g, b, hue, saturation, value) {
  const hsv = rgbToHsvRef(r, g, b);
  hsv[0] = hsv[0] + hue / 360 + 1;
  hsv[0] -= Math.floor(hsv[0]);
  const sat = saturation / 100;
  hsv[1] = sat >= 0 ? hsv[1] + (1 - hsv[1]) * sat * hsv[1] : hsv[1] * (1 + sat);
  const val = value / 100;
  hsv[2] = val >= 0 ? hsv[2] + (1 - hsv[2]) * val * hsv[2] : hsv[2] * (1 + val);
  return hsvToRgbRef(clamp01(hsv[0]), clamp01(hsv[1]), clamp01(hsv[2]));
}

function assertClose(actual, expected, tolerance, message) {
  for (let index = 0; index < actual.length; index += 1) {
    assert.ok(
      Math.abs(actual[index] - expected[index]) <= tolerance,
      `${message} channel ${index}: ${actual[index]} != ${expected[index]}`,
    );
  }
}


function clampIntJs(v, lo, hi) {
  return v < lo ? lo : v > hi ? hi : v;
}

function roundClampU8Js(v) {
  if (!Number.isFinite(v) || v <= 0) return 0;
  if (v >= 255) return 255;
  return Math.round(v);
}

function buildExtendedB4ZoneAChartJs(w, h) {
  const rgba = new Uint8Array(w * h * 4);
  const fillRect = (x0, y0, x1, y1, val) => {
    const cx0 = clampIntJs(x0, 0, w);
    const cx1 = clampIntJs(x1, 0, w);
    const cy0 = clampIntJs(y0, 0, h);
    const cy1 = clampIntJs(y1, 0, h);
    for (let y = cy0; y < cy1; y += 1) {
      let off = (y * w + cx0) * 4;
      for (let x = cx0; x < cx1; x += 1) {
        rgba[off] = val;
        rgba[off + 1] = val;
        rgba[off + 2] = val;
        rgba[off + 3] = 255;
        off += 4;
      }
    }
  };
  fillRect(0, 0, w, h, 255);

  const combos = [
    [1, 2],
    [1, 3],
    [2, 2],
    [2, 3],
  ];
  const rows = [
    { bg: 255, horizontal: false, tag: 'w255_V' },
    { bg: 255, horizontal: true, tag: 'w255_H' },
    { bg: 232, horizontal: false, tag: 'g232_V' },
    { bg: 232, horizontal: true, tag: 'g232_H' },
  ];

  const margin = 24;
  const gridH = Math.floor((h * 5) / 8);
  const cellW = Math.floor((w - 2 * margin) / 4);
  const cellH = Math.floor((gridH - margin) / 4);
  const doublets = [];

  for (let ri = 0; ri < rows.length; ri += 1) {
    const rcfg = rows[ri];
    for (let ci = 0; ci < combos.length; ci += 1) {
      const [sw, gap] = combos[ci];
      const x0 = margin + ci * cellW + 8;
      const y0 = margin + ri * cellH + 8;
      const x1 = margin + (ci + 1) * cellW - 8;
      const y1 = margin + (ri + 1) * cellH - 8;
      fillRect(x0, y0, x1, y1, rcfg.bg);

      const totalSpan = sw * 2 + gap;
      if (!rcfg.horizontal) {
        const sx1 = x0 + Math.floor((x1 - x0 - totalSpan) / 2);
        const sx2 = sx1 + sw + gap;
        const syStart = y0 + 16;
        const syEnd = y1 - 16;
        fillRect(sx1, syStart, sx1 + sw, syEnd, 0);
        fillRect(sx2, syStart, sx2 + sw, syEnd, 0);
        doublets.push({
          name: `${rcfg.tag}_${sw}px_g${gap}`,
          bg: rcfg.bg,
          strokeW: sw,
          gap,
          horizontal: false,
          stroke1Pos: sx1 + sw * 0.5,
          stroke2Pos: sx2 + sw * 0.5,
          valleyPos: sx1 + sw + gap * 0.5,
          spanStart: syStart + 8,
          spanEnd: syEnd - 8,
        });
      } else {
        const sy1 = y0 + Math.floor((y1 - y0 - totalSpan) / 2);
        const sy2 = sy1 + sw + gap;
        const sxStart = x0 + 16;
        const sxEnd = x1 - 16;
        fillRect(sxStart, sy1, sxEnd, sy1 + sw, 0);
        fillRect(sxStart, sy2, sxEnd, sy2 + sw, 0);
        doublets.push({
          name: `${rcfg.tag}_${sw}px_g${gap}`,
          bg: rcfg.bg,
          strokeW: sw,
          gap,
          horizontal: true,
          stroke1Pos: sy1 + sw * 0.5,
          stroke2Pos: sy2 + sw * 0.5,
          valleyPos: sy1 + sw + gap * 0.5,
          spanStart: sxStart + 8,
          spanEnd: sxEnd - 8,
        });
      }
    }
  }

  const edgeTop = gridH + 16;
  const edgeBot = h - margin;
  const edgeCellW = Math.floor((w - 2 * margin) / 4);
  const edgeDefs = [
    { name: 'edge_0_255_V', lo: 0, hi: 255, horizontal: false, slant: 0.0 },
    { name: 'edge_32_224_V', lo: 32, hi: 224, horizontal: false, slant: 1.0 / 16.0 },
    { name: 'edge_0_255_H', lo: 0, hi: 255, horizontal: true, slant: 0.0 },
    { name: 'edge_32_224_H', lo: 32, hi: 224, horizontal: true, slant: 1.0 / 16.0 },
  ];
  const edges = [];
  for (let i = 0; i < edgeDefs.length; i += 1) {
    const ed = edgeDefs[i];
    const x0 = margin + i * edgeCellW + 8;
    const x1 = margin + (i + 1) * edgeCellW - 8;
    if (!ed.horizontal) {
      const midX = (x0 + x1) * 0.5;
      const span0 = edgeTop + 16;
      const span1 = edgeBot - 16;
      for (let y = edgeTop; y < edgeBot; y += 1) {
        const ex = midX + ed.slant * (y - span0);
        for (let x = x0; x < x1; x += 1) {
          const v = x + 0.5 < ex ? ed.lo : ed.hi;
          const off = (y * w + x) * 4;
          rgba[off] = v;
          rgba[off + 1] = v;
          rgba[off + 2] = v;
          rgba[off + 3] = 255;
        }
      }
      edges.push({ ...ed, edgePos: midX, spanStart: span0, spanEnd: span1 });
    } else {
      const midY = (edgeTop + edgeBot) * 0.5;
      const span0 = x0 + 16;
      const span1 = x1 - 16;
      for (let y = edgeTop; y < edgeBot; y += 1) {
        for (let x = x0; x < x1; x += 1) {
          const ey = midY + ed.slant * (x - span0);
          const v = y + 0.5 < ey ? ed.lo : ed.hi;
          const off = (y * w + x) * 4;
          rgba[off] = v;
          rgba[off + 1] = v;
          rgba[off + 2] = v;
          rgba[off + 3] = 255;
        }
      }
      edges.push({ ...ed, edgePos: midY, spanStart: span0, spanEnd: span1 });
    }
  }
  return { rgba, doublets, edges };
}

function sampleLumaRgbaJs(rgba, w, x, y) {
  const off = (y * w + x) * 4;
  return 0.2126 * rgba[off] + 0.7152 * rgba[off + 1] + 0.0722 * rgba[off + 2];
}

function measureFuriganaValleyModulationJs(rgba, w, h, sp, scaleX, scaleY) {
  const scaleCross = sp.horizontal ? scaleY : scaleX;
  const scaleAlong = sp.horizontal ? scaleX : scaleY;
  const maxCross = (sp.horizontal ? h : w) - 1;
  const maxAlong = (sp.horizontal ? w : h) - 1;

  const a0 = clampIntJs(Math.ceil(sp.spanStart * scaleAlong) + 2, 0, maxAlong);
  const a1 = clampIntJs(Math.floor(sp.spanEnd * scaleAlong) - 2, a0 + 1, maxAlong + 1);
  if (a1 <= a0) return 0;

  const c1 = sp.stroke1Pos * scaleCross;
  const c2 = sp.stroke2Pos * scaleCross;
  const pitchDst = Math.abs(c2 - c1);
  const winHalf = Math.ceil(pitchDst) + 4;
  const midDst = Math.round(sp.valleyPos * scaleCross);
  const p0 = clampIntJs(midDst - winHalf, 0, maxCross);
  const p1 = clampIntJs(midDst + winHalf, p0 + 2, maxCross);
  const profile = new Float64Array(p1 - p0 + 1);

  for (let i = 0; i < profile.length; i += 1) {
    const pos = p0 + i;
    let sum = 0;
    for (let a = a0; a < a1; a += 1) {
      sum += sp.horizontal ? sampleLumaRgbaJs(rgba, w, a, pos) : sampleLumaRgbaJs(rgba, w, pos, a);
    }
    profile[i] = sum / (a1 - a0);
  }

  const searchRad = Math.max(1, Math.ceil(pitchDst * 0.42));
  let idx1Center = clampIntJs(Math.round(c1 - 0.5) - p0, 0, profile.length - 1);
  let idx2Center = clampIntJs(Math.round(c2 - 0.5) - p0, 0, profile.length - 1);
  if (idx2Center <= idx1Center + 1) {
    idx1Center = clampIntJs(Math.floor(c1 - 0.5) - p0, 0, profile.length - 2);
    idx2Center = clampIntJs(Math.ceil(c2 - 0.5) - p0, idx1Center + 2, profile.length - 1);
  }

  let minIdx1 = idx1Center;
  let minVal1 = 256;
  for (let i = Math.max(0, idx1Center - searchRad); i <= Math.min(idx2Center - 1, idx1Center + searchRad); i += 1) {
    if (profile[i] < minVal1) {
      minVal1 = profile[i];
      minIdx1 = i;
    }
  }
  let minIdx2 = idx2Center;
  let minVal2 = 256;
  for (let i = Math.max(minIdx1 + 1, idx2Center - searchRad); i <= Math.min(profile.length - 1, idx2Center + searchRad); i += 1) {
    if (profile[i] < minVal2) {
      minVal2 = profile[i];
      minIdx2 = i;
    }
  }
  if (minIdx2 <= minIdx1 + 1) return 0;
  let valleyVal = -1;
  for (let i = minIdx1 + 1; i < minIdx2; i += 1) {
    if (profile[i] > valleyVal) valleyVal = profile[i];
  }
  const iCore = 0.5 * (minVal1 + minVal2);
  return (valleyVal - iCore) / Math.max(1, sp.bg - iCore);
}

function measureKnifeEdgeJs(rgba, w, h, ed, scaleX, scaleY) {
  const scaleCross = ed.horizontal ? scaleY : scaleX;
  const scaleAlong = ed.horizontal ? scaleX : scaleY;
  const maxCross = (ed.horizontal ? h : w) - 1;
  const maxAlong = (ed.horizontal ? w : h) - 1;
  const a0 = clampIntJs(Math.ceil(ed.spanStart * scaleAlong) + 4, 0, maxAlong);
  const a1 = clampIntJs(Math.floor(ed.spanEnd * scaleAlong) - 4, a0 + 1, maxAlong + 1);
  const lvl10 = ed.lo + 0.1 * (ed.hi - ed.lo);
  const lvl90 = ed.lo + 0.9 * (ed.hi - ed.lo);

  const m = { w1090: 99, overshoot: 0, undershoot: 0, outerOvershoot: 0, outerUndershoot: 0 };
  if (Math.abs(ed.slant) > 1e-6) {
    const oversample = 8;
    const halfRange = 12;
    const numBins = halfRange * 2 * oversample;
    const binSum = new Float64Array(numBins);
    const binCnt = new Int32Array(numBins);
    const cosTheta = 1.0 / Math.hypot(1.0, ed.slant * (scaleCross / scaleAlong));

    for (let a = a0; a < a1; a += 1) {
      const srcAlong = (a + 0.5) / scaleAlong;
      const edgeCrossDst = (ed.edgePos + ed.slant * (srcAlong - ed.spanStart)) * scaleCross;
      const cMin = clampIntJs(Math.floor(edgeCrossDst) - halfRange, 0, maxCross);
      const cMax = clampIntJs(Math.ceil(edgeCrossDst) + halfRange, cMin, maxCross);
      for (let c = cMin; c <= cMax; c += 1) {
        const v = ed.horizontal ? sampleLumaRgbaJs(rgba, w, a, c) : sampleLumaRgbaJs(rgba, w, c, a);
        const dist = (c + 0.5 - edgeCrossDst) * cosTheta;
        const binIdx = Math.floor((dist + halfRange) * oversample);
        if (binIdx >= 0 && binIdx < numBins) {
          binSum[binIdx] += v;
          binCnt[binIdx] += 1;
        }
      }
    }

    const pts = [];
    for (let i = 0; i < numBins; i += 1) {
      if (binCnt[i] > 0) {
        const d = (i + 0.5) / oversample - halfRange;
        const v = binSum[i] / binCnt[i];
        pts.push({ d, v });
        if (v - ed.hi > m.overshoot) m.overshoot = v - ed.hi;
        if (ed.lo - v > m.undershoot) m.undershoot = ed.lo - v;
        if (Math.abs(d) >= 2.0) {
          if (v - ed.hi > m.outerOvershoot) m.outerOvershoot = v - ed.hi;
          if (ed.lo - v > m.outerUndershoot) m.outerUndershoot = ed.lo - v;
        }
      }
    }
    let x10 = NaN;
    let x90 = NaN;
    for (let i = 0; i + 1 < pts.length; i += 1) {
      if (Number.isNaN(x10) && pts[i].v <= lvl10 && pts[i + 1].v >= lvl10 && pts[i + 1].v > pts[i].v) {
        x10 = pts[i].d + ((lvl10 - pts[i].v) / (pts[i + 1].v - pts[i].v)) * (pts[i + 1].d - pts[i].d);
      }
      if (Number.isNaN(x90) && pts[i].v <= lvl90 && pts[i + 1].v >= lvl90 && pts[i + 1].v > pts[i].v) {
        x90 = pts[i].d + ((lvl90 - pts[i].v) / (pts[i + 1].v - pts[i].v)) * (pts[i + 1].d - pts[i].d);
      }
    }
    if (!Number.isNaN(x10) && !Number.isNaN(x90)) m.w1090 = Math.abs(x90 - x10);
    return m;
  }

  const edgeDst = ed.edgePos * scaleCross;
  const cMin = clampIntJs(Math.floor(edgeDst) - 16, 0, maxCross);
  const cMax = clampIntJs(Math.ceil(edgeDst) + 16, cMin + 4, maxCross);
  const profile = new Float64Array(cMax - cMin + 1);
  for (let i = 0; i < profile.length; i += 1) {
    const pos = cMin + i;
    let sum = 0;
    for (let a = a0; a < a1; a += 1) {
      sum += ed.horizontal ? sampleLumaRgbaJs(rgba, w, a, pos) : sampleLumaRgbaJs(rgba, w, pos, a);
    }
    profile[i] = sum / (a1 - a0);
    if (profile[i] - ed.hi > m.overshoot) m.overshoot = profile[i] - ed.hi;
    if (ed.lo - profile[i] > m.undershoot) m.undershoot = ed.lo - profile[i];
  }
  let x10 = NaN;
  let x90 = NaN;
  for (let i = 0; i + 1 < profile.length; i += 1) {
    if (Number.isNaN(x10) && profile[i] <= lvl10 && profile[i + 1] >= lvl10 && profile[i + 1] > profile[i]) {
      x10 = i + (lvl10 - profile[i]) / (profile[i + 1] - profile[i]);
    }
    if (Number.isNaN(x90) && profile[i] <= lvl90 && profile[i + 1] >= lvl90 && profile[i + 1] > profile[i]) {
      x90 = i + (lvl90 - profile[i]) / (profile[i + 1] - profile[i]);
    }
  }
  if (!Number.isNaN(x10) && !Number.isNaN(x90)) m.w1090 = Math.abs(x90 - x10);
  return m;
}

// Mirrors WebGLFilterRenderer.ts tiled loop (renderTile) using computeWebGLTilePlan
// so Node tests verify exact GPU tile-boundary math (uSrcOriginX/Y, uTargetOriginX/Y,
// TILE_OVERLAP=16, descreen, resample, sharpen) without requiring a headless GPU.
function runWebGLTiledSpatialJs(
  srcRgba,
  sourceWidth,
  sourceHeight,
  targetWidth,
  targetHeight,
  mangaFilter,
  maxTextureSize,
  helpers,
) {
  const {
    computeWebGLTilePlan,
    resolveScaleAdaptiveSpatial,
    descreenRgbaBySigma,
    usmSharpenRgba,
    evalAxisWeight,
    computeAxisRadius,
  } = helpers;
  const TILE_OVERLAP = 16;
  const plan = computeWebGLTilePlan(
    sourceWidth,
    sourceHeight,
    targetWidth,
    targetHeight,
    mangaFilter,
    maxTextureSize,
  );
  assert.equal(plan.fitsTileLimit, true, `tile plan must fit maxTextureSize=${maxTextureSize}`);

  const spatial = resolveScaleAdaptiveSpatial(
    sourceWidth,
    sourceHeight,
    targetWidth,
    targetHeight,
    mangaFilter.antiMoire,
  );
  const descreenEnabled = mangaFilter.antiMoire.enabled && spatial.hasDescreen && spatial.effSigma >= 0.30;
  const sharpenEnabled = mangaFilter.antiMoire.enabled && mangaFilter.antiMoire.sharpenEnabled && spatial.effUSM > 0;
  const mode = mangaFilter.antiMoire.interpolation || 'lanczos3';

  const output = new Uint8Array(targetWidth * targetHeight * 4);
  let tileCount = 0;

  for (let coreY = 0; coreY < targetHeight; coreY += plan.maxCoreHeight) {
    const coreY1 = Math.min(targetHeight, coreY + plan.maxCoreHeight);
    for (let coreX = 0; coreX < targetWidth; coreX += plan.maxCoreWidth) {
      const coreX1 = Math.min(targetWidth, coreX + plan.maxCoreWidth);
      tileCount += 1;

      const expandedX0 = Math.max(0, coreX - plan.padTargetX);
      const expandedY0 = Math.max(0, coreY - plan.padTargetY);
      const expandedX1 = Math.min(targetWidth, coreX1 + plan.padTargetX);
      const expandedY1 = Math.min(targetHeight, coreY1 + plan.padTargetY);
      const expandedWidth = expandedX1 - expandedX0;
      const expandedHeight = expandedY1 - expandedY0;

      const sourceX0 = plan.needsResample
        ? Math.max(0, Math.floor(expandedX0 * plan.scaleX - plan.supportX - TILE_OVERLAP))
        : expandedX0;
      const sourceY0 = plan.needsResample
        ? Math.max(0, Math.floor(expandedY0 * plan.scaleY - plan.supportY - TILE_OVERLAP))
        : expandedY0;
      const sourceX1 = plan.needsResample
        ? Math.min(sourceWidth, Math.ceil(expandedX1 * plan.scaleX + plan.supportX + TILE_OVERLAP))
        : expandedX1;
      const sourceY1 = plan.needsResample
        ? Math.min(sourceHeight, Math.ceil(expandedY1 * plan.scaleY + plan.supportY + TILE_OVERLAP))
        : expandedY1;
      const regionW = sourceX1 - sourceX0;
      const regionH = sourceY1 - sourceY0;

      // Crop source tile matching uploadSource().
      let cur = new Uint8Array(regionW * regionH * 4);
      for (let ry = 0; ry < regionH; ry += 1) {
        const sOff = ((sourceY0 + ry) * sourceWidth + sourceX0) * 4;
        cur.set(srcRgba.subarray(sOff, sOff + regionW * 4), ry * regionW * 4);
      }

      if (descreenEnabled) {
        cur = descreenRgbaBySigma(cur, regionW, regionH, spatial.effSigma);
      }

      if (plan.needsResample) {
        const ratioX = Math.max(1.0, plan.scaleX);
        const radX = computeAxisRadius(plan.scaleX, mode);
        const horiz = new Float64Array(expandedWidth * regionH * 4);
        for (let ry = 0; ry < regionH; ry += 1) {
          for (let ox = 0; ox < expandedWidth; ox += 1) {
            const gx = expandedX0 + ox + 0.5;
            const srcX = gx * plan.scaleX - sourceX0;
            const baseIdx = Math.floor(srcX);
            const base = baseIdx + 0.5;
            let accR = 0;
            let accG = 0;
            let accB = 0;
            let accA = 0;
            let wSum = 0;
            for (let k = -radX; k <= radX; k += 1) {
              const wt = evalAxisWeight(base + k, srcX, plan.scaleX, ratioX, mode);
              if (Math.abs(wt) < 1e-7) continue;
              const sx = clampIntJs(baseIdx + k, 0, regionW - 1);
              const sOff = (ry * regionW + sx) * 4;
              const a = cur[sOff + 3] / 255;
              accR += (cur[sOff] / 255) * a * wt;
              accG += (cur[sOff + 1] / 255) * a * wt;
              accB += (cur[sOff + 2] / 255) * a * wt;
              accA += a * wt;
              wSum += wt;
            }
            const dOff = (ry * expandedWidth + ox) * 4;
            if (Math.abs(wSum) > 1e-6) {
              const outA = accA / wSum;
              if (outA > 1e-5) {
                horiz[dOff] = accR / wSum / outA;
                horiz[dOff + 1] = accG / wSum / outA;
                horiz[dOff + 2] = accB / wSum / outA;
                horiz[dOff + 3] = outA;
              }
            }
          }
        }
        const ratioY = Math.max(1.0, plan.scaleY);
        const radY = computeAxisRadius(plan.scaleY, mode);
        const resampled = new Uint8Array(expandedWidth * expandedHeight * 4);
        for (let oy = 0; oy < expandedHeight; oy += 1) {
          const gy = expandedY0 + oy + 0.5;
          const srcY = gy * plan.scaleY - sourceY0;
          const baseIdx = Math.floor(srcY);
          const base = baseIdx + 0.5;
          for (let ox = 0; ox < expandedWidth; ox += 1) {
            let accR = 0;
            let accG = 0;
            let accB = 0;
            let accA = 0;
            let wSum = 0;
            for (let k = -radY; k <= radY; k += 1) {
              const wt = evalAxisWeight(base + k, srcY, plan.scaleY, ratioY, mode);
              if (Math.abs(wt) < 1e-7) continue;
              const sy = clampIntJs(baseIdx + k, 0, regionH - 1);
              const sOff = (sy * expandedWidth + ox) * 4;
              const a = horiz[sOff + 3];
              accR += horiz[sOff] * a * wt;
              accG += horiz[sOff + 1] * a * wt;
              accB += horiz[sOff + 2] * a * wt;
              accA += a * wt;
              wSum += wt;
            }
            const dOff = (oy * expandedWidth + ox) * 4;
            if (Math.abs(wSum) > 1e-6) {
              const outA = accA / wSum;
              if (outA > 1e-5) {
                resampled[dOff] = roundClampU8Js((accR / wSum / outA) * 255);
                resampled[dOff + 1] = roundClampU8Js((accG / wSum / outA) * 255);
                resampled[dOff + 2] = roundClampU8Js((accB / wSum / outA) * 255);
                resampled[dOff + 3] = roundClampU8Js(outA * 255);
              }
            }
          }
        }
        cur = resampled;
      }

      if (sharpenEnabled) {
        cur = usmSharpenRgba(
          cur,
          expandedWidth,
          expandedHeight,
          spatial.effUSM,
          mangaFilter.antiMoire.sharpenRadius,
          mangaFilter.antiMoire.sharpenThreshold,
        );
      }

      const coreW = coreX1 - coreX;
      for (let y = coreY; y < coreY1; y += 1) {
        const srcRow = (y - expandedY0) * expandedWidth + (coreX - expandedX0);
        const dstRow = y * targetWidth + coreX;
        output.set(cur.subarray(srcRow * 4, (srcRow + coreW) * 4), dstRow * 4);
      }
    }
  }
  return { output, tileCount, plan };
}


module.exports = {
  LEVEL_LIMITS,
  PAGE_SCALE,
  READING_MODE,
  MAX_DIMENSION,
  MAX_PIXELS,
  loadFilterTypes,
  loadRenderer,
  computeSize,
  assertBudget,
  clamp01,
  rgbToHsvRef,
  hsvToRgbRef,
  hsvEffectRef,
  assertClose,
  clampIntJs,
  roundClampU8Js,
  buildExtendedB4ZoneAChartJs,
  sampleLumaRgbaJs,
  measureFuriganaValleyModulationJs,
  measureKnifeEdgeJs,
  runWebGLTiledSpatialJs,
};
