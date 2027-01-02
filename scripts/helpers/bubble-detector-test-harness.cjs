'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const moduleApi = require('node:module');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const repo = path.join(__dirname, '../..');
const hostDir = path.join(repo, 'web/reader/host');
const wasmPromise = import(pathToFileURL(path.join(hostDir, 'BubbleCoreWasm.ts')).href);
const geometryPromise = import(pathToFileURL(path.join(hostDir, 'BubbleGeometry.ts')).href);
const typesPromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorTypes.ts')).href);
const servicePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectionService.ts')).href);
const loaderPromise = import(pathToFileURL(path.join(hostDir, 'BubbleModelAssetLoader.ts')).href);
const stickerPromise = import(pathToFileURL(path.join(hostDir, 'NaturalBubbleStickerEngine.ts')).href);

const WASM_PATH = path.join(repo, 'web/reader/public/models/bubble_core.wasm');
const MABM_PATH = path.join(repo, 'web/reader/public/models/bubble_micro_unet_v2.mabm');
const ANDROID_MABM_PATH = path.join(repo, 'android/app/src/standard/assets/bubble_micro_unet_v2.mabm');
const WEB_GOLDEN_FIXTURE_PATH = path.join(repo, 'tests/fixtures/manga-bubble-mask-golden-web.json');
const FALLBACK_GOLDEN_FIXTURE_PATH = path.join(repo, 'tests/fixtures/manga-bubble-mask-golden.json');

function readWasmBytes() {
  return fs.readFileSync(WASM_PATH);
}

function readMabmBytes() {
  return fs.readFileSync(MABM_PATH);
}

function readAndroidMabmBytes() {
  return fs.readFileSync(ANDROID_MABM_PATH);
}

function hasMabmAsset() {
  return fs.existsSync(MABM_PATH);
}

function readGoldenFixtureJson() {
  const fixturePath = fs.existsSync(WEB_GOLDEN_FIXTURE_PATH)
    ? WEB_GOLDEN_FIXTURE_PATH
    : FALLBACK_GOLDEN_FIXTURE_PATH;
  return JSON.parse(fs.readFileSync(fixturePath, 'utf8'));
}

let cachedWasmNoModel = null;
let cachedWasmWithModel = null;

async function createFreshWasm() {
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  return instantiateBubbleCoreWasmFromBytes(readWasmBytes());
}

async function getWasm() {
  if (!cachedWasmNoModel) {
    cachedWasmNoModel = await createFreshWasm();
  }
  return cachedWasmNoModel;
}

async function getWasmWithModel() {
  if (!cachedWasmWithModel) {
    const wasm = await createFreshWasm();
    const info = wasm.loadModel(readMabmBytes());
    assert.equal(info.loaded, true, 'real bubble_micro_unet_v2.mabm must load cleanly in bubble_core.wasm');
    cachedWasmWithModel = wasm;
  }
  return cachedWasmWithModel;
}

function wasmDetectBubbles(wasm, input, options = {}) {
  return wasm.detectBubblesRgba(input.rgba, input.width, input.height, options);
}

function wasmDetectLocalSeed(wasm, input, tapX, tapY, options = {}) {
  return wasm.detectLocalSeedRgba(input.rgba, input.width, input.height, tapX, tapY, options);
}

function installMockHardwareGlobals() {
  const originalWorker = globalThis.Worker;
  const originalCreateImageBitmap = globalThis.createImageBitmap;
  const originalOffscreenCanvas = globalThis.OffscreenCanvas;
  if (typeof globalThis.Worker !== 'function') {
    globalThis.Worker = class StubWorker {
      postMessage() {}
      terminate() {}
    };
  }
  if (typeof globalThis.createImageBitmap !== 'function' && typeof globalThis.OffscreenCanvas !== 'function') {
    globalThis.createImageBitmap = async () => ({ width: 1, height: 1, close() {} });
  }
  return () => {
    globalThis.Worker = originalWorker;
    globalThis.createImageBitmap = originalCreateImageBitmap;
    globalThis.OffscreenCanvas = originalOffscreenCanvas;
  };
}

function extractExportedTsFunction(source, name) {
  const fnStart = source.indexOf(`export function ${name}`);
  assert.ok(fnStart >= 0, `expected exported function ${name}`);
  const endMatch = /\r?\n\}(?=\r?\n|$)/.exec(source.slice(fnStart));
  assert.ok(endMatch, `${name} top-level closing brace not found`);
  const rawTs = source.slice(fnStart, fnStart + endMatch.index + endMatch[0].length).replace(/^export\s+/, '');
  return typeof moduleApi.stripTypeScriptTypes === 'function' ? moduleApi.stripTypeScriptTypes(rawTs) : rawTs;
}

function buildModelRgbaFromPage(img, roi, gridSize = 256) {
  const modelRgba = new Uint8ClampedArray(gridSize * gridSize * 4);
  for (let y = 0; y < gridSize; y += 1) {
    for (let x = 0; x < gridSize; x += 1) {
      const sx = Math.floor(roi.roiX + ((x + 0.5) / gridSize) * roi.roiSpan);
      const sy = Math.floor(roi.roiY + ((y + 0.5) / gridSize) * roi.roiSpan);
      const dstP = (y * gridSize + x) * 4;
      if (sx >= 0 && sy >= 0 && sx < img.width && sy < img.height) {
        const srcP = (sy * img.width + sx) * 4;
        modelRgba[dstP] = img.rgba[srcP];
        modelRgba[dstP + 1] = img.rgba[srcP + 1];
        modelRgba[dstP + 2] = img.rgba[srcP + 2];
        modelRgba[dstP + 3] = 255;
      } else {
        modelRgba[dstP] = 255;
        modelRgba[dstP + 1] = 255;
        modelRgba[dstP + 2] = 255;
        modelRgba[dstP + 3] = 255;
      }
    }
  }
  return modelRgba;
}

function createImage(width, height, value = 245) {
  const rgba = new Uint8ClampedArray(width * height * 4);
  for (let i = 0; i < width * height; i += 1) {
    rgba[i * 4] = value;
    rgba[i * 4 + 1] = value;
    rgba[i * 4 + 2] = value;
    rgba[i * 4 + 3] = 255;
  }
  return rgba;
}

function fillRect(rgba, width, height, x, y, w, h, value) {
  for (let yy = Math.max(0, y); yy < Math.min(height, y + h); yy += 1) {
    for (let xx = Math.max(0, x); xx < Math.min(width, x + w); xx += 1) {
      const p = (yy * width + xx) * 4;
      rgba[p] = value;
      rgba[p + 1] = value;
      rgba[p + 2] = value;
    }
  }
}

function outlineRect(rgba, width, height, x, y, w, h, thickness, value) {
  fillRect(rgba, width, height, x, y, w, thickness, value);
  fillRect(rgba, width, height, x, y + h - thickness, w, thickness, value);
  fillRect(rgba, width, height, x, y, thickness, h, value);
  fillRect(rgba, width, height, x + w - thickness, y, thickness, h, value);
}

function ellipse(rgba, width, height, cx, cy, rx, ry, value, thickness = 0) {
  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      const outer = ((x - cx) / rx) ** 2 + ((y - cy) / ry) ** 2;
      const inner =
        thickness > 0 ? ((x - cx) / (rx - thickness)) ** 2 + ((y - cy) / (ry - thickness)) ** 2 : -1;
      if (outer <= 1 && (thickness <= 0 || inner >= 1)) {
        const p = (y * width + x) * 4;
        rgba[p] = value;
        rgba[p + 1] = value;
        rgba[p + 2] = value;
      }
    }
  }
}

function drawText(rgba, width, height, cx, cy, columns = 4, rows = 3, value = 10) {
  const barW = 14;
  const barH = 15;
  const gapX = 7;
  const gapY = 8;
  const startX = Math.round(cx - (columns * barW + (columns - 1) * gapX) / 2);
  const startY = Math.round(cy - (rows * barH + (rows - 1) * gapY) / 2);
  for (let row = 0; row < rows; row += 1) {
    for (let col = 0; col < columns; col += 1) {
      fillRect(
        rgba,
        width,
        height,
        startX + col * (barW + gapX),
        startY + row * (barH + gapY),
        barW,
        barH,
        value,
      );
    }
  }
}

function iou(a, b) {
  const left = Math.max(a.x, b.x);
  const top = Math.max(a.y, b.y);
  const right = Math.min(a.x + a.w, b.x + b.w);
  const bottom = Math.min(a.y + a.h, b.y + b.h);
  if (right <= left || bottom <= top) return 0;
  const intersection = (right - left) * (bottom - top);
  return intersection / (a.w * a.h + b.w * b.h - intersection);
}

function bubbleImage({ outlineGap = 0, innerPanel = false } = {}) {
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  if (innerPanel) outlineRect(rgba, width, height, 20, 20, 360, 280, 6, 10);
  ellipse(rgba, width, height, 200, 160, 100, 75, 10, 6);
  drawText(rgba, width, height, 200, 160);
  if (outlineGap > 0) fillRect(rgba, width, height, 198, 232, outlineGap, 10, 245);
  return { width, height, rgba };
}

function cropImage(image, { sx, sy, sw, sh }) {
  const rgba = new Uint8ClampedArray(sw * sh * 4);
  for (let y = 0; y < sh; y += 1) {
    const srcStart = ((sy + y) * image.width + sx) * 4;
    rgba.set(image.rgba.subarray(srcStart, srcStart + sw * 4), y * sw * 4);
  }
  return { width: sw, height: sh, rgba };
}

function setGrayPixel(rgba, size, x, y, v) {
  if (x < 0 || y < 0 || x >= size || y >= size) return;
  const p = (y * size + x) * 4;
  rgba[p] = v;
  rgba[p + 1] = v;
  rgba[p + 2] = v;
  rgba[p + 3] = 255;
}

function drawGateTextGrid(rgba, size, cx, cy, cols, rows, value, barW, barH, gapX, gapY) {
  const startX = Math.round(cx - (cols * barW + (cols - 1) * gapX) / 2);
  const startY = Math.round(cy - (rows * barH + (rows - 1) * gapY) / 2);
  for (let r = 0; r < rows; r += 1) {
    for (let c = 0; c < cols; c += 1) {
      fillRect(rgba, size, size, startX + c * (barW + gapX), startY + r * (barH + gapY), barW, barH, value);
    }
  }
}

function runWasmStage3And4(wasm, guideRgba, probIn, rimIn, neckIn, S, tapX, tapY) {
  const stage3 = wasm.extractTightBoundsV4({
    probSticker: probIn,
    probOwnRim: rimIn,
    probNeckWall: neckIn,
    guideRgba,
    size: S,
    invertLuma: false,
    isDarkBubble: 2,
    tapX,
    tapY,
    probThreshold: 0.45,
    marginPx: 4,
    suppressForeign: true,
    validX0: 0,
    validY0: 0,
    validX1: S,
    validY1: S,
  });
  assert.ok(stage3, 'WASM Stage-3 extractTightBoundsV4 must succeed');
  const fgOut = wasm.applyGuidedStickerCutoutDualClipped({
    srcRgba: guideRgba,
    srcW: S,
    srcH: S,
    probSticker: stage3.cleanedSticker,
    probRim: stage3.cleanedRim,
    gridSize: S,
    roiX: 0,
    roiY: 0,
    roiSpan: S,
    cropX: 0,
    cropY: 0,
    cropW: S,
    cropH: S,
    validW: S,
    validH: S,
    isDarkBubble: stage3.isDarkBubble,
    dropShadow: false,
    invertLuma: false,
  });
  return { stage3, fgOut };
}

function computeMaxDarkOverhangPx(guideRgba, fgOut, gtWhite, S) {
  const bndX = [];
  const bndY = [];
  for (let y = 0; y < S; y += 1) {
    for (let x = 0; x < S; x += 1) {
      const i = y * S + x;
      if (!gtWhite[i]) continue;
      if (
        x === 0 ||
        x === S - 1 ||
        y === 0 ||
        y === S - 1 ||
        !gtWhite[i - 1] ||
        !gtWhite[i + 1] ||
        !gtWhite[i - S] ||
        !gtWhite[i + S]
      ) {
        bndX.push(x);
        bndY.push(y);
      }
    }
  }
  let maxOverhang = 0;
  for (let y = 0; y < S; y += 1) {
    for (let x = 0; x < S; x += 1) {
      const i = y * S + x;
      if (gtWhite[i]) continue;
      const p = i * 4;
      if (fgOut[p + 3] < 64) continue;
      const luma = (54 * guideRgba[p] + 183 * guideRgba[p + 1] + 19 * guideRgba[p + 2] + 128) >> 8;
      if (luma >= 142) continue;
      let bestD2 = 0x7fffffff;
      for (let k = 0; k < bndX.length; k += 1) {
        const dx = x - bndX[k];
        const dy = y - bndY[k];
        const d2 = dx * dx + dy * dy;
        if (d2 < bestD2) bestD2 = d2;
      }
      const dist = Math.sqrt(bestD2);
      if (dist > maxOverhang) maxOverhang = dist;
    }
  }
  return maxOverhang;
}

function measureBubble3DEdgeMetricsJs(rgba, w, h, touch, expectedFgMask = null) {
  let roiBorderClipPixels = 0;
  for (let x = 0; x < w; x += 1) {
    if (!touch.top && rgba[x * 4 + 3] > 4) roiBorderClipPixels += 1;
    if (!touch.bottom && rgba[((h - 1) * w + x) * 4 + 3] > 4) roiBorderClipPixels += 1;
  }
  for (let y = 1; y < h - 1; y += 1) {
    if (!touch.left && rgba[(y * w) * 4 + 3] > 4) roiBorderClipPixels += 1;
    if (!touch.right && rgba[(y * w + (w - 1)) * 4 + 3] > 4) roiBorderClipPixels += 1;
  }

  const n = w * h;
  const bin = new Uint8Array(n);
  const luma = new Uint8Array(n);
  const hist = new Int32Array(256);
  let fgPixels = 0;
  for (let i = 0; i < n; i += 1) {
    const off = i * 4;
    const a = rgba[off + 3];
    const lv = (54 * rgba[off] + 183 * rgba[off + 1] + 19 * rgba[off + 2] + 128) >> 8;
    luma[i] = lv;
    if (a >= 128) {
      bin[i] = 1;
      fgPixels += 1;
      hist[lv] += 1;
    }
  }
  if (fgPixels === 0) {
    return { roiBorderClipPixels, rimDarkBleedRatio: 0, contourJaggednessTv: 0, fgPixels: 0 };
  }

  let cum = 0;
  const halfFg = Math.floor(fgPixels / 2);
  let medianInteriorLuma = 255;
  for (let v = 0; v < 256; v += 1) {
    cum += hist[v];
    if (cum >= halfFg) {
      medianInteriorLuma = v;
      break;
    }
  }
  const darkThresh = medianInteriorLuma - 45;
  let rimPixels = 0;
  let rimDarkCount = 0;
  for (let y = 0; y < h; y += 1) {
    for (let x = 0; x < w; x += 1) {
      const idx = y * w + x;
      if (!bin[idx]) continue;
      let nearOutside = false;
      for (let dy = -2; dy <= 2 && !nearOutside; dy += 1) {
        for (let dx = -2; dx <= 2; dx += 1) {
          if (Math.abs(dx) + Math.abs(dy) > 2) continue;
          const nx = x + dx;
          const ny = y + dy;
          if (nx < 0 || nx >= w || ny < 0 || ny >= h || !bin[ny * w + nx]) {
            nearOutside = true;
            break;
          }
        }
      }
      if (!nearOutside) continue;
      rimPixels += 1;
      if (luma[idx] < darkThresh && (!expectedFgMask || expectedFgMask[idx] === 0)) {
        rimDarkCount += 1;
      }
    }
  }
  const rimDarkBleedRatio = rimPixels > 0 ? rimDarkCount / rimPixels : 0;

  // Moore-neighbor outer contour trace + step-8 chord tangent turning TV / (2*pi).
  // Start from leftmost foreground pixel near mid-height (avoids degree-1 spike tips).
  let startX = -1;
  let startY = -1;
  const midRow = Math.floor(h / 2);
  for (let dr = 0; dr < h && startY < 0; dr += 1) {
    for (const sign of dr === 0 ? [0] : [-1, 1]) {
      const y = midRow + sign * dr;
      if (y < 0 || y >= h) continue;
      for (let x = 0; x < w; x += 1) {
        if (bin[y * w + x]) {
          startX = x;
          startY = y;
          break;
        }
      }
      if (startY >= 0) break;
    }
  }
  let contourJaggednessTv = 0;
  if (startX >= 0) {
    const ddx = [1, 1, 0, -1, -1, -1, 0, 1];
    const ddy = [0, 1, 1, 1, 0, -1, -1, -1];
    const maxPts = (w + h) * 8 + 64;
    const cxArr = new Int32Array(maxPts);
    const cyArr = new Int32Array(maxPts);
    let cnt = 0;
    let curX = startX;
    let curY = startY;
    let backDir = 4;
    let firstDir = -1;
    for (let step = 0; step < maxPts; step += 1) {
      cxArr[cnt] = curX;
      cyArr[cnt] = curY;
      cnt += 1;
      let foundDir = -1;
      for (let k = 1; k <= 8; k += 1) {
        const dir = (backDir + k) & 7;
        const nx = curX + ddx[dir];
        const ny = curY + ddy[dir];
        if (nx >= 0 && nx < w && ny >= 0 && ny < h && bin[ny * w + nx]) {
          foundDir = dir;
          break;
        }
      }
      if (foundDir < 0) break;
      if (cnt === 1) {
        firstDir = foundDir;
      } else if (curX === startX && curY === startY && foundDir === firstDir) {
        cnt -= 1;
        break;
      }
      curX += ddx[foundDir];
      curY += ddy[foundDir];
      backDir = (foundDir + 4) & 7;
    }
    const strideK = 8;
    if (cnt >= strideK * 3) {
      let totalTurn = 0;
      for (let i = 0; i < cnt; i += 1) {
        const ip = (i - strideK + cnt) % cnt;
        const inn = (i + strideK) % cnt;
        const vx1 = cxArr[i] - cxArr[ip];
        const vy1 = cyArr[i] - cyArr[ip];
        const vx2 = cxArr[inn] - cxArr[i];
        const vy2 = cyArr[inn] - cyArr[i];
        totalTurn += Math.abs(Math.atan2(vx1 * vy2 - vy1 * vx2, vx1 * vx2 + vy1 * vy2));
      }
      contourJaggednessTv = totalTurn / (strideK * 2 * Math.PI);
    }
  }

  return { roiBorderClipPixels, rimDarkBleedRatio, contourJaggednessTv, fgPixels };
}

module.exports = {
  repo,
  hostDir,
  wasmPromise,
  geometryPromise,
  typesPromise,
  servicePromise,
  loaderPromise,
  stickerPromise,
  WASM_PATH,
  MABM_PATH,
  ANDROID_MABM_PATH,
  readWasmBytes,
  readMabmBytes,
  readAndroidMabmBytes,
  hasMabmAsset,
  readGoldenFixtureJson,
  createFreshWasm,
  getWasm,
  getWasmWithModel,
  wasmDetectBubbles,
  wasmDetectLocalSeed,
  installMockHardwareGlobals,
  extractExportedTsFunction,
  buildModelRgbaFromPage,
  createImage,
  fillRect,
  outlineRect,
  ellipse,
  drawText,
  iou,
  bubbleImage,
  cropImage,
  setGrayPixel,
  drawGateTextGrid,
  runWasmStage3And4,
  computeMaxDarkOverhangPx,
  measureBubble3DEdgeMetricsJs,
};
