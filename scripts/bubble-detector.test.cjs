'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const moduleApi = require('node:module');
const path = require('node:path');
const test = require('node:test');
const { pathToFileURL } = require('node:url');

const repo = path.join(__dirname, '..');
const hostDir = path.join(repo, 'web/reader/host');
const wasmPromise = import(pathToFileURL(path.join(hostDir, 'BubbleCoreWasm.ts')).href);
const geometryPromise = import(pathToFileURL(path.join(hostDir, 'BubbleGeometry.ts')).href);
const typesPromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorTypes.ts')).href);
const servicePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectionService.ts')).href);
const loaderPromise = import(pathToFileURL(path.join(hostDir, 'BubbleModelAssetLoader.ts')).href);
const stickerPromise = import(pathToFileURL(path.join(hostDir, 'NaturalBubbleStickerEngine.ts')).href);

const WASM_PATH = path.join(repo, 'web/reader/public/models/bubble_core.wasm');
const MABM_PATH = path.join(repo, 'web/reader/public/models/bubble_micro_unet_v2.mabm');

let cachedWasmNoModel = null;
let cachedWasmWithModel = null;

async function getWasm() {
  if (!cachedWasmNoModel) {
    const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
    cachedWasmNoModel = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  }
  return cachedWasmNoModel;
}

async function getWasmWithModel() {
  if (!cachedWasmWithModel) {
    const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
    const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
    const info = wasm.loadModel(fs.readFileSync(MABM_PATH));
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

test('white speech bubble with text is detected with a tight bounding box', async () => {
  const wasm = await getWasm();
  const heapBefore = wasm.heapUsedBytes();
  const input = bubbleImage();
  const bubbles = wasmDetectBubbles(wasm, input, { readingDirection: 'rtl' });
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'WASM heap must not leak after detectBubblesRgba');
  assert.equal(bubbles.length, 1);
  const [bubble] = bubbles;
  assert.equal(bubble.kind, 'white');
  assert.ok(bubble.score >= 0.45);
  const expected = { x: 100, y: 85, w: 200, h: 150 };
  assert.ok(iou(bubble.rect, expected) > 0.7, `IoU too low: ${JSON.stringify(bubble.rect)}`);
});

test('black inverted bubbles use the dark channel', async () => {
  const wasm = await getWasm();
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  ellipse(rgba, width, height, 200, 160, 90, 65, 10);
  drawText(rgba, width, height, 200, 160, 4, 3, 245);
  const bubbles = wasmDetectBubbles(wasm, { width, height, rgba }, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'dark');
  assert.ok(bubbles[0].score >= 0.5);
});

test('a panel containing a bubble is rejected while the inner bubble survives', async () => {
  const wasm = await getWasm();
  const input = bubbleImage({ innerPanel: true });
  const bubbles = wasmDetectBubbles(wasm, input, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.ok(bubbles[0].rect.w < 200, 'the outer panel must not be returned');
});

test('closed white clothing with internal folds is not treated as a bubble', async () => {
  const wasm = await getWasm();
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  ellipse(rgba, width, height, 200, 160, 90, 70, 10, 6);
  for (let i = 0; i < 7; i += 1) fillRect(rgba, width, height, 140 + i * 20, 118, 3, 84, 120);
  const bubbles = wasmDetectBubbles(wasm, { width, height, rgba }, { readingDirection: 'rtl' });
  assert.deepEqual(bubbles, []);
});

test('a 1-3 px outline gap is sealed by the barrier closing pass', async () => {
  const wasm = await getWasm();
  const bubbles = wasmDetectBubbles(wasm, bubbleImage({ outlineGap: 2 }), { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'white');
});

test('a tinted gradient background still yields the bubble', async () => {
  const wasm = await getWasm();
  const width = 400;
  const height = 320;
  const rgba = new Uint8ClampedArray(width * height * 4);
  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      const p = (y * width + x) * 4;
      const value = 180 + Math.round(50 * (x / width));
      rgba[p] = value;
      rgba[p + 1] = value - 12;
      rgba[p + 2] = value - 45;
      rgba[p + 3] = 255;
    }
  }
  ellipse(rgba, width, height, 200, 160, 100, 75, 20, 6);
  drawText(rgba, width, height, 200, 160, 4, 3, 20);
  const bubbles = wasmDetectBubbles(wasm, { width, height, rgba }, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'white');
});

test('long-strip band planning overlaps enough to find bubbles near the join', async () => {
  const { planBubbleBands } = await servicePromise;
  const bands = planBubbleBands(480, 1800);
  assert.ok(bands.length >= 2);
  assert.equal(bands[0].sy, 0);
  assert.ok(bands[bands.length - 1].sy + bands[bands.length - 1].sh >= 1800);
  const step = bands[1].sy - bands[0].sy;
  assert.ok(step < bands[0].sh, 'bands must overlap');
});

test('reading order follows RTL/LTR and ignores near-equal vertical rows', async () => {
  const { sortBubbles } = await geometryPromise;
  const bubbles = [
    { rect: { x: 260, y: 100, w: 60, h: 50 }, kind: 'white', score: 0.8, textDensity: 0.1 },
    { rect: { x: 60, y: 108, w: 60, h: 50 }, kind: 'white', score: 0.8, textDensity: 0.1 },
    { rect: { x: 150, y: 220, w: 60, h: 50 }, kind: 'white', score: 0.8, textDensity: 0.1 },
  ];
  assert.deepEqual(
    sortBubbles(bubbles, 'rtl').map((bubble) => bubble.rect.x),
    [260, 60, 150],
  );
  assert.deepEqual(
    sortBubbles(bubbles, 'ltr').map((bubble) => bubble.rect.x),
    [60, 260, 150],
  );
});

test('local seed wraps floating text and stays inside the page', async () => {
  const wasm = await getWasm();
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  drawText(rgba, width, height, 180, 150, 7, 2, 10);
  const seed = wasmDetectLocalSeed(wasm, { width, height, rgba }, 150, 150);
  assert.ok(seed);
  assert.equal(seed.kind, 'local');
  assert.ok(seed.rect.x < 150 && seed.rect.x + seed.rect.w > 230);
  assert.ok(seed.rect.y < 150 && seed.rect.y + seed.rect.h > 180);
  assert.ok(seed.rect.x >= 0 && seed.rect.y >= 0);
  assert.ok(seed.rect.x + seed.rect.w <= width);
  assert.ok(seed.rect.y + seed.rect.h <= height);
});

test('bubble settings sanitize defaults, unknown fields, displayStyle, hoverToZoom, and invalid zoom', async () => {
  const { DEFAULT_BUBBLE_SETTINGS, sanitizeBubbleSettings, bubbleSettingsSignature } = await typesPromise;
  assert.deepEqual(sanitizeBubbleSettings(undefined), DEFAULT_BUBBLE_SETTINGS);
  assert.equal(DEFAULT_BUBBLE_SETTINGS.displayStyle, 'natural_sticker');
  assert.equal(DEFAULT_BUBBLE_SETTINGS.hoverToZoom, false);
  assert.equal(DEFAULT_BUBBLE_SETTINGS.magnifierMode, 'off');
  assert.equal(DEFAULT_BUBBLE_SETTINGS.freeLoupeKey, 'KeyZ');
  assert.equal(DEFAULT_BUBBLE_SETTINGS.freeLoupeZoom, 2.2);
  assert.equal(DEFAULT_BUBBLE_SETTINGS.freeLoupeSize, 'medium');
  assert.deepEqual(
    sanitizeBubbleSettings({
      enabled: 1,
      showOutlines: 'yes',
      zoom: '9',
      displayStyle: 'invalid',
      hoverToZoom: 'true',
      extra: true,
    }),
    {
      enabled: false,
      magnifierMode: 'off',
      showOutlines: false,
      zoom: 'auto',
      displayStyle: 'natural_sticker',
      hoverToZoom: false,
      freeLoupeKey: 'KeyZ',
      freeLoupeZoom: 2.2,
      freeLoupeSize: 'medium',
    },
  );
  assert.deepEqual(
    sanitizeBubbleSettings({
      enabled: true,
      showOutlines: true,
      zoom: '2.5',
      displayStyle: 'classic_card',
      hoverToZoom: true,
    }),
    {
      enabled: true,
      magnifierMode: 'bubble',
      showOutlines: true,
      zoom: '2.5',
      displayStyle: 'classic_card',
      hoverToZoom: true,
      freeLoupeKey: 'KeyZ',
      freeLoupeZoom: 2.2,
      freeLoupeSize: 'medium',
    },
  );
  assert.equal(
    bubbleSettingsSignature({
      enabled: true,
      showOutlines: false,
      zoom: '2',
      displayStyle: 'natural_sticker',
      hoverToZoom: false,
    }),
    '1:0:2:natural_sticker:0:bubble:KeyZ:2.2:medium',
  );
  assert.equal(
    bubbleSettingsSignature({
      enabled: true,
      showOutlines: false,
      zoom: '2',
      displayStyle: 'classic_card',
      hoverToZoom: true,
    }),
    '1:0:2:classic_card:1:bubble:KeyZ:2.2:medium',
  );
});

test('object-fit contain mapping honours object-position and letterboxing', async () => {
  const {
    computeImageContentRect,
    clientToNatural,
    naturalRectToClient,
    parseObjectPosition,
  } = await geometryPromise;
  assert.deepEqual(parseObjectPosition('left center'), { px: 0, py: 0.5 });
  assert.deepEqual(parseObjectPosition('right bottom'), { px: 1, py: 1 });
  assert.deepEqual(parseObjectPosition('25% 75%'), { px: 0.25, py: 0.75 });
  assert.deepEqual(parseObjectPosition(undefined), { px: 0.5, py: 0.5 });

  const image = {
    naturalWidth: 800,
    naturalHeight: 500,
    getBoundingClientRect: () => ({ left: 100, top: 50, width: 400, height: 400 }),
  };
  const style = { objectPosition: 'left top' };
  const content = computeImageContentRect(image, () => style);
  assert.deepEqual(content, { x: 100, y: 50, w: 400, h: 250, scale: 0.5 });

  style.objectPosition = 'right bottom';
  const rightBottom = computeImageContentRect(image, () => style);
  assert.deepEqual(rightBottom, { x: 100, y: 200, w: 400, h: 250, scale: 0.5 });

  style.objectPosition = 'left top';
  assert.deepEqual(clientToNatural(image, 180, 90, content), { x: 160, y: 80 });
  assert.equal(clientToNatural(image, 99, 90, content), null);
  assert.deepEqual(naturalRectToClient(image, { x: 200, y: 100, w: 80, h: 50 }, content), {
    x: 200,
    y: 100,
    w: 40,
    h: 25,
  });
});

test('popup scale clamps to the viewport and caps canvas memory', async () => {
  const { computePopupScale } = await geometryPromise;
  const normal = computePopupScale({
    cropWidth: 200,
    cropHeight: 100,
    contentScale: 0.5,
    viewportWidth: 390,
    viewportHeight: 844,
    zoom: '3',
    padding: 12,
    devicePixelRatio: 2,
  });
  assert.equal(normal.scale, 3);
  assert.equal(normal.cardWidth, 324);
  assert.equal(normal.cardHeight, 174);
  assert.equal(normal.canvasWidth, 600);
  assert.equal(normal.canvasHeight, 300);

  const clamped = computePopupScale({
    cropWidth: 400,
    cropHeight: 300,
    contentScale: 2,
    viewportWidth: 390,
    viewportHeight: 844,
    zoom: '3',
    padding: 12,
    devicePixelRatio: 3,
  });
  assert.ok(clamped.scale < 1);
  assert.ok(clamped.cardWidth <= 390);
  assert.ok(clamped.canvasWidth <= 4096 && clamped.canvasHeight <= 4096);
  assert.ok(clamped.canvasWidth * clamped.canvasHeight <= 8_000_000);

  const auto = computePopupScale({
    cropWidth: 100,
    cropHeight: 100,
    contentScale: 1,
    viewportWidth: 1200,
    viewportHeight: 900,
    zoom: 'auto',
    padding: 12,
    devicePixelRatio: 1,
  });
  assert.ok(auto.scale >= 1.5 && auto.scale <= 3);
});

test('popup placement picks a fitting side and clamps into 360x640', async () => {
  const { choosePopupPlacement } = await geometryPromise;
  const above = choosePopupPlacement({
    source: { x: 150, y: 300, w: 80, h: 60 },
    cardWidth: 240,
    cardHeight: 180,
    viewportWidth: 390,
    viewportHeight: 640,
    gap: 14,
    margin: 8,
  });
  assert.equal(above.placement, 'above');
  assert.ok(above.x >= 8 && above.x + 240 <= 382);
  assert.ok(above.y >= 8 && above.y + 180 <= 632);

  const edge = choosePopupPlacement({
    source: { x: 2, y: 2, w: 20, h: 20 },
    cardWidth: 360,
    cardHeight: 300,
    viewportWidth: 360,
    viewportHeight: 640,
    gap: 14,
    margin: 8,
  });
  assert.ok(edge.x >= 8);
  assert.ok(edge.y >= 8);
  assert.ok(edge.x + 360 <= 360 || edge.x === 8);
});

test('bubble hit testing and selection wrap around', async () => {
  const { findBubbleAt, moveBubbleSelection } = await geometryPromise;
  const bubbles = [
    { rect: { x: 10, y: 10, w: 50, h: 40 }, kind: 'white', score: 0.8, textDensity: 0.1 },
    { rect: { x: 100, y: 10, w: 50, h: 40 }, kind: 'white', score: 0.8, textDensity: 0.1 },
  ];
  assert.equal(findBubbleAt(bubbles, 20, 20, 24), bubbles[0]);
  assert.equal(findBubbleAt(bubbles, 155, 30, 30), bubbles[1]);
  assert.equal(findBubbleAt(bubbles, 300, 300, 24), null);
  assert.equal(moveBubbleSelection(0, -1, 2), 1);
  assert.equal(moveBubbleSelection(1, 1, 2), 0);
  assert.equal(moveBubbleSelection(-1, 1, 2), 0);
});

test('auto popup zoom keeps the 0.65 multiplier and is not locked to 3', async () => {
  const { computePopupScale } = await geometryPromise;
  const result = computePopupScale({
    cropWidth: 100,
    cropHeight: 100,
    contentScale: 1,
    viewportWidth: 300,
    viewportHeight: 300,
    padding: 12,
    footerHeight: 40,
    zoom: 'auto',
  });
  assert.equal(result.scale, 1.95);
});

test('min card width holds the footer without distorting tiny crops', async () => {
  const { computePopupScale } = await geometryPromise;
  const result = computePopupScale({
    cropWidth: 8,
    cropHeight: 8,
    contentScale: 1,
    viewportWidth: 390,
    viewportHeight: 844,
    padding: 12,
    minCardWidth: 176,
    footerHeight: 40,
    zoom: '3',
  });
  assert.ok(result.cardWidth >= 176, `cardWidth ${result.cardWidth} must respect minCardWidth`);
  assert.equal(result.cardHeight, result.contentHeight + 24 + 40);
  assert.equal(result.contentHeight, 24);
});

test('very long strips stay bounded to 64 bands that cover the full height', async () => {
  const { planBubbleBands } = await servicePromise;
  const bands = planBubbleBands(480, 120000);
  assert.ok(bands.length <= 64, `expected <= 64 bands, got ${bands.length}`);
  const last = bands[bands.length - 1];
  assert.ok(last.sy + last.sh >= 120000, `last band ends at ${last.sy + last.sh}`);
});

test('custom bubble detector providers swap the active detector and restore classic-cv', async () => {
  const {
    getActiveBubbleDetector,
    getBubbleDetectorSourceToken,
    registerBubbleDetectorProvider,
  } = await servicePromise;
  const img = {
    currentSrc: 'blob:reader-page',
    src: 'blob:reader-page',
    naturalWidth: 800,
    naturalHeight: 1200,
    dataset: { readerPageSrc: '/api/v1/books/1/pages/0' },
  };
  assert.equal(getActiveBubbleDetector().id, 'classic-cv');

  const customDetector = {
    id: 'unit-test-detector',
    version: '42',
    detect: () => [],
  };
  const unregister = registerBubbleDetectorProvider({
    id: 'unit-test-provider',
    getDetector: () => customDetector,
  });
  try {
    assert.equal(getActiveBubbleDetector(), customDetector);
    assert.match(getBubbleDetectorSourceToken(img), /^unit-test-detector@42\|/);
  } finally {
    unregister();
  }
  assert.equal(getActiveBubbleDetector().id, 'classic-cv');
  assert.match(getBubbleDetectorSourceToken(img), /^classic-cv@/);
});

test('long-strip local window keeps its full width near the right/bottom edge', async () => {
  const wasm = await getWasm();
  const { computeLocalRegionBounds } = await servicePromise;
  const width = 480;
  const height = 1800;
  const rgba = createImage(width, height);
  const cx = 330;
  const cy = 1330;
  ellipse(rgba, width, height, cx, cy, 76, 66, 10, 6);
  drawText(rgba, width, height, cx, cy, 4, 3, 10);

  // Click on the lower-right bubble: clamping must not truncate the crop to
  // 342px, because the detector's max stroke width scales with region width.
  const bounds = computeLocalRegionBounds(cx, cy, width, height, 240, 384, 0.45);
  assert.deepEqual(bounds, { sx: 0, sy: 1090, sw: 480, sh: 480 });

  const local = cropImage({ width, height, rgba }, bounds);
  const bubbles = wasmDetectBubbles(wasm, local, { readingDirection: 'rtl', maxCandidates: 8 });
  assert.equal(bubbles.length, 1, `expected one bubble, got ${JSON.stringify(bubbles)}`);
  const expected = { x: cx - 76, y: cy - bounds.sy - 66, w: 152, h: 132 };
  assert.ok(
    iou(bubbles[0].rect, expected) > 0.7,
    `IoU too low: ${JSON.stringify(bubbles[0].rect)} vs ${JSON.stringify(expected)}`,
  );
});

test('parsePositionComponent distinguishes pixel offsets from ratios in computeImageContentRect', async () => {
  const { computeImageContentRect, parsePositionComponent } = await geometryPromise;
  assert.deepEqual(parsePositionComponent('16px'), { pxOffset: 16, ratio: 0 });
  assert.deepEqual(parsePositionComponent('-8px'), { pxOffset: -8, ratio: 0 });
  assert.deepEqual(parsePositionComponent('50%'), { pxOffset: 0, ratio: 0.5 });
  assert.deepEqual(parsePositionComponent('center'), { pxOffset: 0, ratio: 0.5 });
  assert.deepEqual(parsePositionComponent('left'), { pxOffset: 0, ratio: 0 });
  assert.deepEqual(parsePositionComponent('bottom'), { pxOffset: 0, ratio: 1 });
  assert.equal(parsePositionComponent('not-a-pos'), null);

  const image = {
    naturalWidth: 800,
    naturalHeight: 500,
    getBoundingClientRect: () => ({ left: 100, top: 50, width: 400, height: 400 }),
  };
  const pxBoth = computeImageContentRect(image, () => ({ objectPosition: '16px 24px' }));
  assert.deepEqual(pxBoth, { x: 116, y: 74, w: 400, h: 250, scale: 0.5 });

  const mixed = computeImageContentRect(image, () => ({ objectPosition: '16px center' }));
  assert.deepEqual(mixed, { x: 116, y: 125, w: 400, h: 250, scale: 0.5 });
});

test('findBubbleAt measures shortest Euclidean distance to rect border for large bubbles', async () => {
  const { findBubbleAt } = await geometryPromise;
  const large = { rect: { x: 100, y: 100, w: 240, h: 320 }, kind: 'white', score: 0.9, textDensity: 0.12 };
  const bubbles = [large];

  // 12px outside each edge of a 240x320 bubble must hit with toleranceNatural=24
  // (center distance would be >= 132px and falsely miss).
  assert.equal(findBubbleAt(bubbles, 352, 260, 24), large, '12px outside right edge');
  assert.equal(findBubbleAt(bubbles, 88, 260, 24), large, '12px outside left edge');
  assert.equal(findBubbleAt(bubbles, 220, 88, 24), large, '12px outside top edge');
  assert.equal(findBubbleAt(bubbles, 220, 432, 24), large, '12px outside bottom edge');

  // 12px diagonally outside bottom-right corner: hypot(12, 12) ~= 16.97 <= 24.
  assert.equal(findBubbleAt(bubbles, 352, 432, 24), large, '12px diagonal corner hit');
  // 25px outside right edge exceeds tolerance=24.
  assert.equal(findBubbleAt(bubbles, 365, 260, 24), null, '25px outside must miss');
  // 20px diagonally outside corner: hypot(20, 20) ~= 28.28 > 24.
  assert.equal(findBubbleAt(bubbles, 360, 440, 24), null, 'corner distance > 24 must miss');
});

test('findBubbleAt prefers smallest enclosing bubble regardless of array order (1:1 Android parity)', async () => {
  const { findBubbleAt } = await geometryPromise;
  const panelBox = { rect: { x: 660, y: 1770, w: 780, h: 870 }, kind: 'white', score: 0.78, textDensity: 0.08 };
  const tightBubble = { rect: { x: 545, y: 1858, w: 376, h: 391 }, kind: 'white', score: 0.75, textDensity: 0.14 };

  // Tap inside both overlapping boxes must select the smaller enclosing bubble in either order.
  assert.equal(findBubbleAt([panelBox, tightBubble], 670, 2062, 24), tightBubble);
  assert.equal(findBubbleAt([tightBubble, panelBox], 670, 2062, 24), tightBubble);

  // Tap inside only the larger box selects the larger box.
  assert.equal(findBubbleAt([panelBox, tightBubble], 1200, 2400, 24), panelBox);

  // Equal-area inside boxes break ties by higher score.
  const lowScore = { rect: { x: 100, y: 100, w: 120, h: 120 }, kind: 'white', score: 0.65, textDensity: 0.1 };
  const highScore = { rect: { x: 100, y: 100, w: 120, h: 120 }, kind: 'white', score: 0.85, textDensity: 0.1 };
  assert.equal(findBubbleAt([lowScore, highScore], 150, 150, 24), highScore);
  assert.equal(findBubbleAt([highScore, lowScore], 150, 150, 24), highScore);

  // Equal border distance outside boxes breaks ties by smaller area.
  const outerBig = { rect: { x: 100, y: 100, w: 400, h: 400 }, kind: 'white', score: 0.9, textDensity: 0.1 };
  const outerSmall = { rect: { x: 100, y: 200, w: 80, h: 80 }, kind: 'white', score: 0.7, textDensity: 0.1 };
  assert.equal(findBubbleAt([outerBig, outerSmall], 90, 240, 24), outerSmall);
});

test('computePopupScale deducts reservedLeft and margin so desktop popups never overflow or clip footer', async () => {
  const { choosePopupPlacement, computePopupScale } = await geometryPromise;
  const insets = { top: 8, right: 8, bottom: 8, left: 8 };
  const reservedLeft = 260;
  const margin = 8;

  // Wide bubble on desktop with sidebar: must stay strictly inside [leftBound, rightBound].
  const wideScale = computePopupScale({
    cropWidth: 1000,
    cropHeight: 400,
    contentScale: 1,
    viewportWidth: 1280,
    viewportHeight: 800,
    insets,
    margin,
    reservedLeft,
    zoom: '3',
    padding: 12,
    minCardWidth: 176,
    footerHeight: 40,
    devicePixelRatio: 1,
  });
  const maxAvailW = 1280 - insets.left - insets.right - reservedLeft - margin * 2;
  assert.ok(wideScale.cardWidth <= maxAvailW + 1e-6, `cardWidth ${wideScale.cardWidth} > ${maxAvailW}`);

  const widePlacement = choosePopupPlacement({
    source: { x: 600, y: 300, w: 120, h: 80 },
    cardWidth: wideScale.cardWidth,
    cardHeight: wideScale.cardHeight,
    viewportWidth: 1280,
    viewportHeight: 800,
    insets,
    margin,
    reservedLeft,
  });
  assert.ok(widePlacement.x >= insets.left + margin + reservedLeft - 1e-6);
  assert.ok(widePlacement.x + wideScale.cardWidth <= 1280 - insets.right - margin + 1e-6);

  // Tall bubble: total card height including 40px footer must fit within available height.
  const tallScale = computePopupScale({
    cropWidth: 260,
    cropHeight: 920,
    contentScale: 1,
    viewportWidth: 1280,
    viewportHeight: 720,
    insets,
    margin,
    reservedLeft,
    zoom: '3',
    padding: 12,
    minCardWidth: 176,
    footerHeight: 40,
    devicePixelRatio: 1,
  });
  const maxAvailH = 720 - insets.top - insets.bottom - margin * 2;
  assert.ok(tallScale.cardHeight <= maxAvailH + 1e-6, `cardHeight ${tallScale.cardHeight} > ${maxAvailH}`);
  assert.equal(tallScale.cardHeight, tallScale.contentHeight + 24 + 40);

  const tallPlacement = choosePopupPlacement({
    source: { x: 500, y: 120, w: 80, h: 200 },
    cardWidth: tallScale.cardWidth,
    cardHeight: tallScale.cardHeight,
    viewportWidth: 1280,
    viewportHeight: 720,
    insets,
    margin,
    reservedLeft,
  });
  assert.ok(tallPlacement.y >= insets.top + margin - 1e-6);
  assert.ok(tallPlacement.y + tallScale.cardHeight <= 720 - insets.bottom - margin + 1e-6);
});

test('getBubbleDetectorSourceToken prefers latest src attribute over stale currentSrc', async () => {
  const { getBubbleDetectorSourceToken } = await servicePromise;
  const img = {
    currentSrc: '/api/v1/books/1/pages/0?u=1',
    src: 'http://localhost/blob-next',
    getAttribute: (name) => (name === 'src' ? 'blob:filtered-page-2' : null),
    naturalWidth: 640,
    naturalHeight: 900,
    dataset: { readerPageSrc: '/api/v1/books/1/pages/0' },
  };
  assert.match(getBubbleDetectorSourceToken(img), /\|blob:filtered-page-2\|640x900\|/);
});

test('concurrent multi-image detectForImage serializes via priority queue and never falls back on cancel/supersede', async () => {
  const wasm = await getWasm();
  const {
    cancelBubbleDetection,
    clearBubbleDetectionCache,
    detectForImage,
    getCachedBubbles,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;

  const originalDocument = globalThis.document;
  const restoreHardware = installMockHardwareGlobals();

  const sample = bubbleImage();
  const readCounts = new Map();
  let currentDrawnImg = null;
  const postedTasks = [];
  let workerCreatedCount = 0;
  let workerTerminatedCount = 0;
  let activeWorkerInstance = null;

  class MockWorker {
    constructor() {
      workerCreatedCount += 1;
      this.onmessage = null;
      this.onerror = null;
      this.terminated = false;
      activeWorkerInstance = this;
    }
    postMessage(message) {
      assert.equal(this.terminated, false, 'must not post to a terminated worker');
      if (message && (message.type === 'initWasm' || message.type === 'initModel' || message.type === 'releaseArena')) {
        return;
      }
      const entry = {
        worker: this,
        message,
        img: message.rgbaBuffer ? currentDrawnImg : null,
        resolve: (bubbles) => {
          if (this.terminated) return;
          this.onmessage?.({ data: { id: message.id, bubbles } });
        },
        fail: (errMsg) => {
          if (this.terminated) return;
          this.onerror?.({ message: errMsg });
        },
      };
      postedTasks.push(entry);
    }
    terminate() {
      this.terminated = true;
      workerTerminatedCount += 1;
    }
  }

  globalThis.Worker = MockWorker;
  setMainThreadWasmForTests(wasm);
  resetBubbleSessionCircuitBreakerForTests();
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      return {
        width: 0,
        height: 0,
        getContext() {
          return {
            fillStyle: '',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect() {},
            drawImage(img) {
              currentDrawnImg = img;
            },
            getImageData(_x, _y, w, h) {
              readCounts.set(currentDrawnImg, (readCounts.get(currentDrawnImg) ?? 0) + 1);
              // Return a fresh copy of the synthetic bubble page so if main-thread
              // fallback ever ran it would detect a real bubble (and bump readCounts).
              const data = new Uint8ClampedArray(w * h * 4);
              if (w === sample.width && h === sample.height) {
                data.set(sample.rgba);
              }
              return { data };
            },
          };
        },
      };
    },
  };

  function makeImg(label) {
    return {
      label,
      complete: true,
      naturalWidth: sample.width,
      naturalHeight: sample.height,
      src: `blob:${label}`,
      currentSrc: `blob:${label}`,
      getAttribute: (attr) => (attr === 'src' ? `blob:${label}` : null),
      dataset: { readerPageSrc: `/pages/${label}` },
    };
  }

  function makeBubble(x) {
    return { rect: { x, y: 20, w: 80, h: 60 }, kind: 'white', score: 0.9, textDensity: 0.1 };
  }

  try {
    clearBubbleDetectionCache();

    // 1. Multi-image concurrent low-priority scans must NOT cancel each other or fall back.
    const img1 = makeImg('p1');
    const img2 = makeImg('p2');
    const img3 = makeImg('p3');

    const p1 = detectForImage(img1, { priority: 'low', longSide: 1000 });
    const p2 = detectForImage(img2, { priority: 'low', longSide: 1000 });
    const p3 = detectForImage(img3, { priority: 'high', longSide: 1000 });

    // Serial queue: only img1 is active in the worker; img2 (low) and img3 (high) are queued.
    assert.equal(postedTasks.length, 1);
    assert.equal(workerTerminatedCount, 0);

    // Finish img1 -> high-priority img3 must jump ahead of queued low-priority img2.
    postedTasks[0].resolve([makeBubble(10)]);
    assert.equal(postedTasks.length, 2);
    // Distinguish by cache-free ordering: resolve task 2 with marker x=30, task 3 with x=20.
    postedTasks[1].resolve([makeBubble(30)]);
    assert.equal(postedTasks.length, 3);
    postedTasks[2].resolve([makeBubble(20)]);

    const [r1, r2, r3] = await Promise.all([p1, p2, p3]);
    assert.equal(r1.length, 1);
    assert.equal(r1[0].rect.x, 10);
    assert.equal(r3.length, 1);
    assert.equal(r3[0].rect.x, 30, 'high priority task must preempt queued low priority tasks');
    assert.equal(r2.length, 1);
    assert.equal(r2[0].rect.x, 20);
    assert.equal(workerTerminatedCount, 0, 'concurrent scans across different images must not terminate worker');
    assert.equal(readCounts.get(img1), 1, 'img1 must not fall back to main thread');
    assert.equal(readCounts.get(img2), 1, 'img2 must not fall back to main thread');
    assert.equal(readCounts.get(img3), 1, 'img3 must not fall back to main thread');

    // 2a. Same-image + same-token consecutive calls reuse the exact in-flight detection with zero worker restarts.
    const imgHover = makeImg('hover-reuse');
    const postedBeforeHover = postedTasks.length;
    const terminatedBeforeHover = workerTerminatedCount;
    const hoverP1 = detectForImage(imgHover, { priority: 'low', longSide: 1000 });
    const hoverP2 = detectForImage(imgHover, { priority: 'low', longSide: 1000 });
    const hoverP3 = detectForImage(imgHover, { priority: 'high', longSide: 1000 });
    assert.equal(hoverP2, hoverP1, 'consecutive same-token hover calls must reuse the same in-flight promise');
    assert.equal(hoverP3, hoverP1, 'upgrading active same-token call to high must reuse in-flight promise without killing worker');
    assert.equal(postedTasks.length, postedBeforeHover + 1, 'same-token calls must only post a single worker task');
    assert.equal(workerTerminatedCount, terminatedBeforeHover, 'same-token calls must never terminate the active worker');
    assert.equal(readCounts.get(imgHover), 1, 'same-token calls must only read image pixels once');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(55)]);
    const [hoverR1, hoverR2, hoverR3] = await Promise.all([hoverP1, hoverP2, hoverP3]);
    assert.equal(hoverR1.length, 1);
    assert.equal(hoverR1[0].rect.x, 55);
    assert.deepEqual(hoverR2, hoverR1);
    assert.deepEqual(hoverR3, hoverR1);

    // 2b. Queued low-priority same-token task promoted to high in-place jumps ahead of other queued low tasks without killing worker.
    const imgBusy = makeImg('promote-busy');
    const imgWaitLow = makeImg('promote-wait-low');
    const imgPromote = makeImg('promote-target');
    const terminatedBeforePromote = workerTerminatedCount;
    const busyP = detectForImage(imgBusy, { priority: 'low', longSide: 1000 });
    const waitLowP = detectForImage(imgWaitLow, { priority: 'low', longSide: 1000 });
    const promoteLowP = detectForImage(imgPromote, { priority: 'low', longSide: 1000 });
    const promoteHighP = detectForImage(imgPromote, { priority: 'high', longSide: 1000 });
    assert.equal(promoteHighP, promoteLowP, 'queued same-token promotion must reuse the same in-flight promise');
    assert.equal(workerTerminatedCount, terminatedBeforePromote, 'in-place priority promotion must not terminate worker');
    assert.equal(readCounts.get(imgPromote), 1, 'in-place priority promotion must not re-read pixels');

    const promoteBase = postedTasks.length - 1;
    postedTasks[promoteBase].resolve([makeBubble(11)]);
    assert.equal(postedTasks.length, promoteBase + 2);
    postedTasks[promoteBase + 1].resolve([makeBubble(99)]);
    assert.equal(postedTasks.length, promoteBase + 3);
    postedTasks[promoteBase + 2].resolve([makeBubble(22)]);
    const [busyR, waitLowR, promoteR] = await Promise.all([busyP, waitLowP, promoteHighP]);
    assert.equal(busyR[0].rect.x, 11);
    assert.equal(promoteR[0].rect.x, 99, 'promoted same-token task must jump ahead of queued low-priority tasks');
    assert.equal(waitLowR[0].rect.x, 22);
    assert.equal(workerTerminatedCount, terminatedBeforePromote, 'no worker termination during in-place promotion');

    // 2c. Changing src/token on the same image supersedes the stale call silently with zero main-thread fallback.
    const imgSame = makeImg('same');
    const stalePromise = detectForImage(imgSame, { priority: 'low', longSide: 1000 });
    const terminatedBeforeTokenChange = workerTerminatedCount;
    imgSame.src = 'blob:same-filtered';
    imgSame.currentSrc = 'blob:same-filtered';
    imgSame.getAttribute = (attr) => (attr === 'src' ? 'blob:same-filtered' : null);
    const freshPromise = detectForImage(imgSame, { priority: 'high', longSide: 1000 });
    const staleResult = await stalePromise;
    assert.deepEqual(staleResult, [], 'superseded call after token change must return [] silently');
    assert.ok(workerTerminatedCount > terminatedBeforeTokenChange, 'changing src/token must preempt the stale active worker');
    assert.equal(readCounts.get(imgSame), 2, 'superseded call must NOT re-read pixels for main-thread fallback');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(77)]);
    const freshResult = await freshPromise;
    assert.equal(freshResult.length, 1);
    assert.equal(freshResult[0].rect.x, 77);

    // 3. cancelBubbleDetection cancels active + queued tasks silently with zero main-thread fallback.
    const imgActive = makeImg('cancel-active');
    const imgQueued = makeImg('cancel-queued');
    const cancelP1 = detectForImage(imgActive, { priority: 'low', longSide: 1000 });
    const cancelP2 = detectForImage(imgQueued, { priority: 'low', longSide: 1000 });
    const terminatedBefore = workerTerminatedCount;
    cancelBubbleDetection();

    const [cancelled1, cancelled2] = await Promise.all([cancelP1, cancelP2]);
    assert.deepEqual(cancelled1, [], 'cancelled active task must return []');
    assert.deepEqual(cancelled2, [], 'cancelled queued task must return []');
    assert.ok(workerTerminatedCount > terminatedBefore, 'cancelBubbleDetection must terminate worker');
    assert.equal(readCounts.get(imgActive), 1, 'cancelled active task must NOT fall back to main thread');
    assert.equal(readCounts.get(imgQueued), 1, 'cancelled queued task must NOT fall back to main thread');
    assert.equal(getCachedBubbles(imgActive), null, 'cancelled detection must not poison cache');
    assert.equal(getCachedBubbles(imgQueued), null, 'cancelled queued detection must not poison cache');

    // 4. AbortSignal cancels silently without main-thread fallback; aborting one waiter of a shared in-flight scan does not kill the remaining waiter.
    const imgAbort = makeImg('abort-signal');
    const controller = new AbortController();
    const abortPromise = detectForImage(imgAbort, { priority: 'low', longSide: 1000, signal: controller.signal });
    controller.abort();
    const abortedResult = await abortPromise;
    assert.deepEqual(abortedResult, []);
    assert.equal(readCounts.get(imgAbort), 1, 'aborted task must NOT fall back to main thread');

    const imgSharedAbort = makeImg('shared-abort-signal');
    const sharedCtrl = new AbortController();
    const terminatedBeforeSharedAbort = workerTerminatedCount;
    const sharedP1 = detectForImage(imgSharedAbort, { priority: 'low', longSide: 1000, signal: sharedCtrl.signal });
    const sharedP2 = detectForImage(imgSharedAbort, { priority: 'low', longSide: 1000 });
    sharedCtrl.abort();
    assert.deepEqual(await sharedP1, [], 'aborted waiter must resolve []');
    assert.equal(workerTerminatedCount, terminatedBeforeSharedAbort, 'aborting one waiter must not terminate worker while another waiter remains');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(66)]);
    const sharedR2 = await sharedP2;
    assert.equal(sharedR2.length, 1);
    assert.equal(sharedR2[0].rect.x, 66);

    // 5. Genuine worker crash STILL falls back to synchronous detectInMainThread.
    const imgCrash = makeImg('worker-crash');
    const crashPromise = detectForImage(imgCrash, { priority: 'high', longSide: 1000 });
    postedTasks[postedTasks.length - 1].fail('simulated worker crash');
    const crashResult = await crashPromise;
    assert.equal(crashResult.length, 1, 'worker crash must fall back to detectInMainThread');
    assert.equal(readCounts.get(imgCrash), 2, 'genuine worker error should re-read for fallback');
    assert.ok(workerCreatedCount >= 2 && activeWorkerInstance !== null);
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    restoreHardware();
  }
});

async function loadResolveRefinedPopupState() {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  assert.match(
    magnifierSrc,
    /refineWithFullPage[\s\S]{0,600}?setPopup\(\(current\)\s*=>[\s\S]{0,120}?resolveRefinedPopupState\(current,\s*initial,\s*bubbles,\s*24\)/,
    'refineWithFullPage must delegate popup merge to resolveRefinedPopupState',
  );

  const fnStart = magnifierSrc.indexOf('export function resolveRefinedPopupState');
  assert.ok(fnStart >= 0, 'ReaderBubbleMagnifier.tsx must export resolveRefinedPopupState');
  const openBrace = magnifierSrc.indexOf('): OpenPopup | null {', fnStart);
  assert.ok(openBrace >= 0, 'resolveRefinedPopupState opening brace not found');
  const braceStart = magnifierSrc.indexOf('{', openBrace);
  let depth = 0;
  let fnEnd = -1;
  for (let i = braceStart; i < magnifierSrc.length; i += 1) {
    if (magnifierSrc[i] === '{') depth += 1;
    else if (magnifierSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        fnEnd = i + 1;
        break;
      }
    }
  }
  assert.ok(fnEnd > braceStart, 'resolveRefinedPopupState closing brace not found');

  const rawTsFn = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
  const jsFn =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(rawTsFn)
      : `function resolveRefinedPopupState(current, initial, fullBubbles, toleranceNatural = 24) ${magnifierSrc.slice(braceStart, fnEnd)}`;
  return new Function('findBubbleAt', `${jsFn}\nreturn resolveRefinedPopupState;`)(findBubbleAt);
}

test('refineWithFullPage preserves user-stepped bubble focus instead of snapping back to initial tap', async () => {
  const resolveRefinedPopupState = await loadResolveRefinedPopupState();

  const bubbleA = { rect: { x: 400, y: 80, w: 120, h: 90 }, kind: 'white', score: 0.9, textDensity: 0.12 };
  const bubbleB = { rect: { x: 100, y: 120, w: 130, h: 95 }, kind: 'white', score: 0.88, textDensity: 0.11 };
  const bubbleC = { rect: { x: 240, y: 360, w: 140, h: 100 }, kind: 'dark', score: 0.85, textDensity: 0.1 };

  const initial = {
    bubbles: [bubbleA, bubbleB],
    index: 0,
    token: 'classic-cv@1|page1|800x1200|/pages/1',
    point: { x: 450, y: 120 },
    localOnly: false,
  };

  // 1. User stepped to bubbleB (index 1) before full-page refine completes with a reordered list.
  const steppedCurrent = { ...initial, index: 1 };
  const fullBubbles = [
    bubbleC,
    { ...bubbleB, rect: { x: 102, y: 118, w: 128, h: 96 } },
    { ...bubbleA, rect: { x: 398, y: 82, w: 122, h: 88 } },
  ];
  const merged = resolveRefinedPopupState(steppedCurrent, initial, fullBubbles, 24);
  assert.equal(merged.bubbles, fullBubbles);
  assert.equal(merged.index, 1, 'must stay focused on user-stepped bubbleB instead of jumping back to bubbleA');
  assert.equal(merged.localOnly, false);

  // 2. If full-page pass misses the stepped bubbleB, preserve current list instead of jumping back to initial tap.
  const withoutB = [fullBubbles[0], fullBubbles[2]];
  const preserved = resolveRefinedPopupState(steppedCurrent, initial, withoutB, 24);
  assert.equal(preserved, steppedCurrent, 'must keep current popup state when stepped bubble is missing from full-page pass');

  // 3. When user did NOT step (current.index === initial.index), initial click point maps onto refined bubbleA.
  const unsteppedMerged = resolveRefinedPopupState(initial, initial, fullBubbles, 24);
  assert.equal(unsteppedMerged.bubbles, fullBubbles);
  assert.equal(unsteppedMerged.index, 2, 'unstepped popup must map initial tap point to refined bubbleA');

  // 4. Stale token must be ignored.
  const staleCurrent = { ...steppedCurrent, token: 'classic-cv@1|page2|800x1200|/pages/2' };
  assert.equal(resolveRefinedPopupState(staleCurrent, initial, fullBubbles, 24), staleCurrent);
});

test('resolveRefinedPopupState ignores late full-page refinement when same-page openLocalAt popup is active', async () => {
  const resolveRefinedPopupState = await loadResolveRefinedPopupState();

  const bubbleA = { rect: { x: 400, y: 80, w: 120, h: 90 }, kind: 'white', score: 0.9, textDensity: 0.12 };
  const bubbleB = { rect: { x: 100, y: 120, w: 130, h: 95 }, kind: 'white', score: 0.88, textDensity: 0.11 };
  const localSeed = { rect: { x: 420, y: 95, w: 80, h: 60 }, kind: 'local', score: 0.5, textDensity: 0.08 };
  const token = 'classic-cv@1|page1|800x1200|/pages/1';
  const fullBubbles = [bubbleB, bubbleA];

  const initialFull = {
    bubbles: [bubbleA],
    index: 0,
    token,
    point: { x: 450, y: 120 },
    localOnly: false,
  };

  // Same-page right-click openLocalAt at the exact same point must not be overwritten.
  const localSamePoint = {
    bubbles: [localSeed],
    index: 0,
    token,
    point: { x: 450, y: 120 },
    localOnly: true,
  };
  assert.equal(
    resolveRefinedPopupState(localSamePoint, initialFull, fullBubbles, 24),
    localSamePoint,
    'openLocalAt popup at same point must not be replaced by stale full-page refine',
  );

  // Same-page right-click openLocalAt at another point must also remain untouched.
  const localOtherPoint = {
    bubbles: [localSeed],
    index: 0,
    token,
    point: { x: 150, y: 160 },
    localOnly: true,
  };
  assert.equal(
    resolveRefinedPopupState(localOtherPoint, initialFull, fullBubbles, 24),
    localOtherPoint,
    'openLocalAt popup at another point must not be replaced by stale full-page refine',
  );
});

test('resolveRefinedPopupState ignores late pointA refinement after reopening same page at pointB', async () => {
  const resolveRefinedPopupState = await loadResolveRefinedPopupState();

  const bubbleA = { rect: { x: 400, y: 80, w: 120, h: 90 }, kind: 'white', score: 0.9, textDensity: 0.12 };
  const bubbleB = { rect: { x: 100, y: 120, w: 130, h: 95 }, kind: 'white', score: 0.88, textDensity: 0.11 };
  const token = 'classic-cv@1|page1|800x1200|/pages/1';
  const fullBubbles = [bubbleA, bubbleB];

  const initialPointA = {
    bubbles: [bubbleA],
    index: 0,
    token,
    point: { x: 450, y: 120 },
    localOnly: false,
  };
  const reopenedPointB = {
    bubbles: [bubbleB],
    index: 0,
    token,
    point: { x: 160, y: 160 },
    localOnly: false,
  };

  const result = resolveRefinedPopupState(reopenedPointB, initialPointA, fullBubbles, 24);
  assert.equal(
    result,
    reopenedPointB,
    'late full-page refine for pointA must not snap reopened pointB popup back to pointA',
  );
});

test('BubbleMicroUNet v2 (.mabm) via bubble_core.wasm matches golden 16x16 U-Net mask (<=1 LSB, IoU>=0.999) and 8x8 Fast Guided Filter (0 LSB)', async () => {
  const {
    MABM_HEADER_BYTES,
    MABM_VERSION,
    MABM_ARCH_V2_ID,
    MABM_V2_WEIGHT_COUNT,
    MABM_V2_BIAS_COUNT,
    MABM_V2_EXPECTED_BYTES,
    parseMabmHeader,
  } = await typesPromise;
  const { hasOnlyFiniteValues, instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const webGoldenPath = path.join(repo, 'tests/fixtures/manga-bubble-mask-golden-web.json');
  const goldenPath = fs.existsSync(webGoldenPath)
    ? webGoldenPath
    : path.join(repo, 'tests/fixtures/manga-bubble-mask-golden.json');
  const golden = JSON.parse(fs.readFileSync(goldenPath, 'utf8'));
  const raw = fs.readFileSync(MABM_PATH);
  assert.equal(golden.schemaVersion, 2);
  assert.equal(raw.byteLength, golden.modelBytes);

  const rawU8 = new Uint8Array(raw.buffer, raw.byteOffset, raw.byteLength);
  const header = parseMabmHeader(rawU8);
  assert.ok(header, 'valid .mabm header must parse cleanly');
  assert.equal(header.version, MABM_VERSION);
  assert.equal(header.archId, golden.arch ?? MABM_ARCH_V2_ID);
  assert.equal(header.inputSize, golden.inputSize ?? 256);
  assert.equal(header.outChannels, golden.headerSpec?.outChannels ?? 1);
  assert.equal(header.crc32.toString(16).padStart(8, '0'), golden.crc32Hex);
  assert.equal(header.weightCount, golden.weightCount);
  assert.equal(header.biasCount, golden.biasCount);

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  assert.equal(wasm.abiVersion() >= 1, true, 'bubble_core.wasm ABI version must be >= 1');
  assert.equal(
    wasm.crc32(rawU8.subarray(MABM_HEADER_BYTES)).toString(16).padStart(8, '0'),
    golden.crc32Hex,
    'WASM CRC32 must match golden crc32Hex',
  );
  const loaded = wasm.loadModel(rawU8);
  assert.deepEqual(loaded, {
    loaded: true,
    inputSize: header.inputSize,
    inChannels: header.inChannels,
    outChannels: header.outChannels,
    archId: header.archId,
  });

  // Reconstruct exact analytic 256x256 RGBA fixture and build v2.2 Channel-4 input via single-source WASM.
  const f = golden.fixture;
  const size = f.inputSize;
  const hw = size * size;
  const [cx, cy] = f.ellipseCenter;
  const [rx, ry] = f.ellipseAxes;
  const [dMin, dMax] = f.ringDist2Range;
  const [sy0, sy1] = f.strokeYRange;
  const [tx, ty] = f.tapSeed;
  const fixtureRgba = new Uint8ClampedArray(hw * 4);

  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const idx = y * size + x;
      const dist2 = ((x - cx) / rx) ** 2 + ((y - cy) / ry) ** 2;
      let rgb = 255;
      if (dist2 >= dMin && dist2 <= dMax) {
        rgb = 0;
      } else {
        const inCol = f.strokeColumns.some(([x0, x1]) => x >= x0 && x <= x1);
        if (inCol && y >= sy0 && y <= sy1 && ((y - sy0) % f.strokeDashPeriod) < f.strokeDashOn) {
          rgb = f.strokeValue;
        }
      }
      const p = idx * 4;
      fixtureRgba[p] = rgb;
      fixtureRgba[p + 1] = rgb;
      fixtureRgba[p + 2] = rgb;
      fixtureRgba[p + 3] = 255;
    }
  }

  let prob;
  let ownRim = null;
  let neckWall = null;
  if (header.archId === 4 || header.inChannels === 5) {
    const inp5 = wasm.buildMicroUNetInputRgbaV4(fixtureRgba, size, header.inChannels, tx, ty, false);
    const outV4 = wasm.forwardV4(inp5);
    prob = outV4.sticker;
    ownRim = outV4.ownRim;
    neckWall = outV4.neckWall;
  } else {
    const inp = wasm.buildMicroUNetInputRgba(fixtureRgba, size, tx, ty, false);
    const outDual = wasm.forwardDual(inp);
    prob = outDual.sticker;
    ownRim = outDual.ownRim;
  }
  assert.equal(prob.length, hw);
  if (header.outChannels >= 2) {
    assert.ok(ownRim instanceof Float32Array && ownRim.length === hw, 'multi-head model must return ownRim Float32Array');
    assert.equal(hasOnlyFiniteValues(ownRim), true, 'ownRim output must be strictly finite');
  } else {
    assert.equal(ownRim, null, 'single-head model must return ownRim=null');
  }
  if (header.outChannels >= 3) {
    assert.ok(neckWall instanceof Float32Array && neckWall.length === hw, '3-head arch=4 model must return neckWall Float32Array');
    assert.equal(hasOnlyFiniteValues(neckWall), true, 'neckWall output must be strictly finite');
  }
  assert.equal(hasOnlyFiniteValues(prob), true, 'forward pass must output strictly finite probabilities');
  for (let i = 0; i < hw; i += 1) {
    assert.ok(prob[i] >= 0 && prob[i] <= 1, `probability out of [0, 1] at ${i}: ${prob[i]}`);
    if (ownRim) {
      assert.ok(ownRim[i] >= 0 && ownRim[i] <= 1, `ownRim probability out of [0, 1] at ${i}: ${ownRim[i]}`);
    }
    if (neckWall) {
      assert.ok(neckWall[i] >= 0 && neckWall[i] <= 1, `neckWall probability out of [0, 1] at ${i}: ${neckWall[i]}`);
    }
  }

  assert.ok(
    f.kind === 'analytic_oval_strokes_v4' || f.kind === 'analytic_oval_strokes_v3' || f.kind === 'analytic_oval_strokes_v2_2',
    `expected v4/v3/v2.2 golden fixture kind, got: ${f.kind}`,
  );
  let maxAbsErr = 0;
  let inter = 0;
  let union = 0;
  let fgArea = 0;
  for (let i = 0; i < hw; i += 1) {
    if (prob[i] >= 0.5) fgArea += 1;
  }
  const stride16 = size / 16;
  const off16 = Math.floor(stride16 / 2);
  for (let gy = 0; gy < 16; gy += 1) {
    for (let gx = 0; gx < 16; gx += 1) {
      const y = off16 + gy * stride16;
      const x = off16 + gx * stride16;
      const got = Math.floor(prob[y * size + x] * 255.0 + 0.5);
      const exp = f.expectedGrid16x16U8[gy][gx];
      const diff = Math.abs(got - exp);
      if (diff > maxAbsErr) maxAbsErr = diff;
      const gb = got >= 128 ? 1 : 0;
      const eb = exp >= 128 ? 1 : 0;
      if (gb && eb) inter += 1;
      if (gb || eb) union += 1;
    }
  }
  const binaryIoU = union > 0 ? inter / union : 0;
  assert.ok(maxAbsErr <= 1, `16x16 grid max abs error ${maxAbsErr} LSB > 1 LSB`);
  assert.ok(binaryIoU >= 0.999, `16x16 binary IoU ${binaryIoU} < 0.999`);
  assert.ok(
    Math.abs(fgArea - f.expectedForegroundArea) <= 4,
    `foreground area drift: got ${fgArea}, expected ${f.expectedForegroundArea}`,
  );
  if (ownRim && f.expectedRimGrid16x16U8) {
    let rimMaxAbsErr = 0;
    let rimArea = 0;
    for (let i = 0; i < hw; i += 1) {
      if (ownRim[i] >= 0.5) rimArea += 1;
    }
    for (let gy = 0; gy < 16; gy += 1) {
      for (let gx = 0; gx < 16; gx += 1) {
        const y = off16 + gy * stride16;
        const x = off16 + gx * stride16;
        const got = Math.floor(ownRim[y * size + x] * 255.0 + 0.5);
        const exp = f.expectedRimGrid16x16U8[gy][gx];
        const diff = Math.abs(got - exp);
        if (diff > rimMaxAbsErr) rimMaxAbsErr = diff;
      }
    }
    assert.ok(rimMaxAbsErr <= 1, `ownRim 16x16 grid max abs error ${rimMaxAbsErr} LSB > 1 LSB`);
    assert.ok(
      Math.abs(rimArea - f.expectedRimArea) <= 4,
      `ownRim area drift: got ${rimArea}, expected ${f.expectedRimArea}`,
    );
  }
  if (neckWall && f.expectedNeckGrid16x16U8) {
    let neckMaxAbsErr = 0;
    let neckArea = 0;
    for (let i = 0; i < hw; i += 1) {
      if (neckWall[i] >= 0.5) neckArea += 1;
    }
    for (let gy = 0; gy < 16; gy += 1) {
      for (let gx = 0; gx < 16; gx += 1) {
        const y = off16 + gy * stride16;
        const x = off16 + gx * stride16;
        const got = Math.floor(neckWall[y * size + x] * 255.0 + 0.5);
        const exp = f.expectedNeckGrid16x16U8[gy][gx];
        const diff = Math.abs(got - exp);
        if (diff > neckMaxAbsErr) neckMaxAbsErr = diff;
      }
    }
    assert.ok(neckMaxAbsErr <= 1, `neckWall 16x16 grid max abs error ${neckMaxAbsErr} LSB > 1 LSB`);
    assert.ok(
      Math.abs(neckArea - f.expectedNeckArea) <= 4,
      `neckWall area drift: got ${neckArea}, expected ${f.expectedNeckArea}`,
    );
  }

  // Fast Guided Filter 64x64 golden check (single-source C++17 WASM -> strictly 0 LSB!).
  const gf = golden.guidedFilterFixture;
  const gs = gf.size;
  const gLuma = new Float32Array(gs * gs);
  const gProb = new Float32Array(gs * gs);
  for (let y = 0; y < gs; y += 1) {
    for (let x = 0; x < gs; x += 1) {
      const d2 = ((x - 32.0) / 18.0) ** 2 + ((y - 32.0) / 22.0) ** 2;
      gLuma[y * gs + x] = d2 >= 0.85 && d2 <= 1.15 ? 0.05 : 0.96;
      gProb[y * gs + x] = Math.max(0, Math.min(1, 1.0 - (d2 - 0.75) * 1.1));
    }
  }
  const gfOut = wasm.guidedFilterSnap(gLuma, gProb, gs, gs, gf.r, gf.eps);
  let gfMaxAbsErr = 0;
  for (let gy = 0; gy < 8; gy += 1) {
    for (let gx = 0; gx < 8; gx += 1) {
      const got = gfOut[(4 + gy * 8) * gs + (4 + gx * 8)];
      const exp = gf.expectedGrid8x8U8[gy][gx];
      const diff = Math.abs(got - exp);
      if (diff > gfMaxAbsErr) gfMaxAbsErr = diff;
    }
  }
  assert.equal(gfMaxAbsErr, 0, `WASM guidedFilter 8x8 max abs error ${gfMaxAbsErr} LSB != 0 LSB`);

  // Verify arena & model teardown reclaims WASM heap cleanly (0 leaks).
  wasm.freeArena();
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), 0, `expected 0 leaked WASM heap bytes, got ${wasm.heapUsedBytes()}`);
});

test('malformed .mabm payloads safely reject without throwing and fall back cleanly to classic kernel', async () => {
  const { MABM_V2_EXPECTED_BYTES, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  const raw = fs.readFileSync(MABM_PATH);
  const validCopy = new Uint8Array(raw.byteLength);
  validCopy.set(raw);
  const wasmNoModel = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));

  // 1. Truncated buffer
  assert.equal(parseMabmHeader(validCopy.subarray(0, 128)), null);
  assert.equal(wasmNoModel.loadModel(validCopy.subarray(0, validCopy.byteLength - 1)).loaded, false);

  // 2. Bad magic
  const badMagic = new Uint8Array(validCopy);
  badMagic[0] = 0x00;
  assert.equal(parseMabmHeader(badMagic), null);
  assert.equal(wasmNoModel.loadModel(badMagic).loaded, false);

  // 3. Corrupted payload CRC32
  const badCrc = new Uint8Array(validCopy);
  badCrc[1000] ^= 0xff;
  assert.equal(wasmNoModel.loadModel(badCrc).loaded, false);

  // 4. Invalid version header
  const badVer = new Uint8Array(validCopy);
  new DataView(badVer.buffer).setUint32(4, 99, true);
  assert.equal(parseMabmHeader(badVer), null);
  assert.equal(wasmNoModel.loadModel(badVer).loaded, false);

  // 5. Sticker engine with unloaded model safely uses WASM classic fallback kernel.
  const img = bubbleImage();
  const roi = computeNaturalStickerRoi({ x: 100, y: 85, w: 200, h: 150 }, img.width, img.height, {
    x: 200,
    y: 160,
  });
  const modelRgba = buildModelRgbaFromPage(img, roi, 256);
  const hdCrop = cropImage(img, { sx: roi.hdX, sy: roi.hdY, sw: roi.hdW, sh: roi.hdH });
  const fallbackOut = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      shadowEnabled: true,
    },
    wasmNoModel,
  );
  assert.ok(fallbackOut, 'classic fallback via WASM must render valid bubble');
  assert.equal(fallbackOut.usedNeuralModel, false);
  const outRgba = new Uint8ClampedArray(fallbackOut.rgbaBuffer);
  const { width: w, height: h } = fallbackOut;
  const alphaAt = (x, y) => outRgba[(y * w + x) * 4 + 3];
  assert.equal(alphaAt(0, 0), 0, 'top-left corner must be transparent');
  assert.equal(alphaAt(w - 1, 0), 0, 'top-right corner must be transparent');
  assert.equal(alphaAt(0, h - 1), 0, 'bottom-left corner must be transparent');
  assert.equal(alphaAt(w - 1, h - 1), 0, 'bottom-right corner must be transparent');
  assert.ok(alphaAt(Math.floor(w / 2), Math.floor(h / 2)) > 200, 'bubble center must be opaque');
});

test('WASM 3-pass O(1) box-blur shadow pre-compositing preserves 4 transparent corners, opaque core, tint, and no-shadow toggle', async () => {
  const wasm = await getWasm();
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;
  const img = bubbleImage();
  const roi = computeNaturalStickerRoi({ x: 100, y: 85, w: 200, h: 150 }, img.width, img.height, {
    x: 200,
    y: 160,
  });
  const modelRgba = buildModelRgbaFromPage(img, roi, 256);
  const hdCrop = cropImage(img, { sx: roi.hdX, sy: roi.hdY, sw: roi.hdW, sh: roi.hdH });

  const withShadow = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      shadowEnabled: true,
      rgbaTint: { enabled: true, red: 240, green: 200, blue: 140, alpha: 30, blendMode: 'multiply' },
    },
    wasm,
  );
  assert.ok(withShadow);
  const sData = new Uint8ClampedArray(withShadow.rgbaBuffer);
  const sAlpha = (x, y) => sData[(y * withShadow.width + x) * 4 + 3];
  assert.equal(sAlpha(0, 0), 0);
  assert.equal(sAlpha(withShadow.width - 1, 0), 0);
  assert.equal(sAlpha(0, withShadow.height - 1), 0);
  assert.equal(sAlpha(withShadow.width - 1, withShadow.height - 1), 0);

  // Sample a bright paper pixel inside the upper bubble core (avoiding center text ink).
  const paperX = withShadow.padLeft + Math.floor(withShadow.tightWidth * 0.5);
  const paperY = withShadow.padTop + Math.floor(withShadow.tightHeight * 0.2);
  assert.equal(sAlpha(paperX, paperY), 255, 'bubble paper interior must stay fully opaque');
  const paperP = (paperY * withShadow.width + paperX) * 4;
  assert.ok(sData[paperP] > sData[paperP + 2] + 10, 'rgbaTint must tint foreground pixels');

  // Verify pure-black soft shadow halo exists below the bubble bottom edge.
  let shadowPixels = 0;
  for (let y = withShadow.padTop + withShadow.tightHeight; y < withShadow.height; y += 1) {
    for (let x = 0; x < withShadow.width; x += 1) {
      const p = (y * withShadow.width + x) * 4;
      if (sData[p + 3] > 0) {
        assert.equal(sData[p], 0, 'pure shadow pixel R must stay 0 under rgbaTint');
        assert.equal(sData[p + 1], 0, 'pure shadow pixel G must stay 0 under rgbaTint');
        assert.equal(sData[p + 2], 0, 'pure shadow pixel B must stay 0 under rgbaTint');
        shadowPixels += 1;
      }
    }
  }
  assert.ok(shadowPixels > 20, `expected soft shadow pixels below bubble, got ${shadowPixels}`);

  // No-shadow mode (e.g. reduced-motion / e-ink) must produce zero shadow halo outside foreground.
  const noShadow = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      shadowEnabled: false,
    },
    wasm,
  );
  assert.ok(noShadow);
  const nData = new Uint8ClampedArray(noShadow.rgbaBuffer);
  const nAlpha = (x, y) => nData[(y * noShadow.width + x) * 4 + 3];
  assert.equal(nAlpha(0, 0), 0);
  assert.equal(nAlpha(noShadow.width - 1, 0), 0);
  assert.equal(nAlpha(0, noShadow.height - 1), 0);
  assert.equal(nAlpha(noShadow.width - 1, noShadow.height - 1), 0);
  let noShadowBottomMarginAlpha = 0;
  for (let y = noShadow.padTop + noShadow.tightHeight; y < noShadow.height; y += 1) {
    for (let x = 0; x < noShadow.width; x += 1) {
      if (nAlpha(x, y) > 0) noShadowBottomMarginAlpha += 1;
    }
  }
  assert.equal(noShadowBottomMarginAlpha, 0, 'no-shadow mode must not paint shadow pixels');
  assert.equal(nAlpha(noShadow.padLeft + Math.floor(noShadow.tightWidth * 0.5), noShadow.padTop + Math.floor(noShadow.tightHeight * 0.2)), 255);
});

test('Rev-P2-5: openLocalAt stale sequence and state changes reject ghost popups unconditionally', async () => {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  // Static structure verification: localReqSeqRef must exist and increment unconditionally
  // in close(), openFromClick(), and the navigation/filter/overlay effect BEFORE `if (!openRef.current)`.
  assert.match(magnifierSrc, /const\s+localReqSeqRef\s*=\s*useRef\(\s*0\s*\)/);
  assert.match(magnifierSrc, /const\s+close\s*=\s*useCallback\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;/);
  assert.match(
    magnifierSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;[\s\S]{0,80}?if\s*\(!openRef\.current\)\s*return;\s*close\(\);/,
    'navigation/filter/overlay effect must increment localReqSeqRef unconditionally before openRef check',
  );
  assert.match(
    magnifierSrc,
    /const\s+reqId\s*=\s*\+\+localReqSeqRef\.current;\s*const\s+startToken\s*=\s*getBubbleDetectorSourceToken\(img\);/,
  );

  const fnStart = magnifierSrc.indexOf('export function shouldCommitLocalPopup');
  assert.ok(fnStart >= 0, 'ReaderBubbleMagnifier.tsx must export shouldCommitLocalPopup');
  const openBrace = magnifierSrc.indexOf('): boolean {', fnStart);
  assert.ok(openBrace >= 0);
  const braceStart = magnifierSrc.indexOf('{', openBrace);
  let depth = 0;
  let fnEnd = -1;
  for (let i = braceStart; i < magnifierSrc.length; i += 1) {
    if (magnifierSrc[i] === '{') depth += 1;
    else if (magnifierSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        fnEnd = i + 1;
        break;
      }
    }
  }
  const rawTsFn = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
  const jsFn =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(rawTsFn)
      : `function shouldCommitLocalPopup(check) ${magnifierSrc.slice(braceStart, fnEnd)}`;
  const shouldCommitLocalPopup = new Function(`${jsFn}\nreturn shouldCommitLocalPopup;`)();

  const valid = {
    reqId: 3,
    currentReqSeq: 3,
    enabled: true,
    overlayVisible: false,
    blockingModal: false,
    imgConnected: true,
    startToken: 'classic-cv@1|p1|800x1200|/p1',
    currentToken: 'classic-cv@1|p1|800x1200|/p1',
  };
  assert.equal(shouldCommitLocalPopup(valid), true);
  assert.equal(shouldCommitLocalPopup({ ...valid, currentReqSeq: 4 }), false, 'stale reqId must be rejected');
  assert.equal(shouldCommitLocalPopup({ ...valid, enabled: false }), false, 'disabled magnifier must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, overlayVisible: true }), false, 'visible overlay must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, blockingModal: true }), false, 'blocking modal must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, imgConnected: false }), false, 'disconnected img must reject');
  assert.equal(
    shouldCommitLocalPopup({ ...valid, currentToken: 'classic-cv@1|p2|800x1200|/p2' }),
    false,
    'changed source token must reject',
  );
});

test('BubbleModelAssetLoader loads static ./models/bubble_micro_unet_v2.mabm & bubble_core.wasm once, validates dynamically, and fetches 0 bytes on unsupported hardware', async () => {
  const {
    BUBBLE_MODEL_ASSET_URL,
    BUBBLE_WASM_ASSET_URL,
    getLoadedBubbleModelBytes,
    getLoadedBubbleModelHeader,
    getLoadedBubbleWasmBytes,
    loadBubbleModelAsset,
    loadBubbleWasmAsset,
    preloadBubbleModelAsset,
    resetBubbleModelAssetLoaderForTests,
  } = await loaderPromise;
  assert.equal(BUBBLE_MODEL_ASSET_URL, './models/bubble_micro_unet_v2.mabm');
  assert.equal(BUBBLE_WASM_ASSET_URL, './models/bubble_core.wasm');

  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const validBuf = fs.readFileSync(MABM_PATH);
  const wasmBuf = fs.readFileSync(WASM_PATH);

  try {
    // 1. Unsupported hardware (no Worker / OffscreenCanvas / createImageBitmap in Node): strictly 0 fetches!
    resetBubbleModelAssetLoaderForTests();
    let unsupportedFetches = 0;
    globalThis.window = {
      location: { origin: 'https://reader.example', pathname: '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0002' },
    };
    globalThis.fetch = async () => {
      unsupportedFetches += 1;
      throw new Error('must not fetch on unsupported hardware');
    };
    preloadBubbleModelAsset();
    assert.equal(await loadBubbleModelAsset(), null);
    assert.equal(await loadBubbleWasmAsset(), null);
    assert.equal(unsupportedFetches, 0, 'unsupported hardware must issue 0 network fetches');

    // 2. Supported hardware: singleton fetch for .mabm (dynamic header) + .wasm (\0asm).
    const restoreHardware = installMockHardwareGlobals();
    try {
      resetBubbleModelAssetLoaderForTests();
      const fetchedUrls = [];
      const fetchedCaches = [];
      globalThis.fetch = async (url, init) => {
        const s = String(url);
        fetchedUrls.push(s);
        fetchedCaches.push(init?.cache);
        const src = s.endsWith('.wasm') ? wasmBuf : validBuf;
        return {
          ok: true,
          arrayBuffer: async () => src.buffer.slice(src.byteOffset, src.byteOffset + src.byteLength),
        };
      };

      const [a, b] = await Promise.all([loadBubbleModelAsset(), loadBubbleModelAsset()]);
      const c = await loadBubbleModelAsset();
      const [wa, wb] = await Promise.all([loadBubbleWasmAsset(), loadBubbleWasmAsset()]);
      assert.equal(fetchedUrls.length, 2, 'singleton loader must fetch static model & wasm at most once each');
      assert.equal(fetchedUrls[0], 'https://reader.example/reader/models/bubble_micro_unet_v2.mabm');
      assert.equal(fetchedUrls[1], 'https://reader.example/reader/models/bubble_core.wasm');
      assert.deepEqual(
        fetchedCaches,
        ['default', 'default'],
        'P1-2: /reader/models/* fetches must use cache: "default" so ETag conditional revalidation works on upgrade',
      );
      const { loadBubbleCoreWasmFromUrl } = await wasmPromise;
      const streamedWasm = await loadBubbleCoreWasmFromUrl('https://reader.example/reader/models/bubble_core.wasm');
      assert.equal(streamedWasm.abiVersion() >= 1, true);
      assert.equal(
        fetchedCaches[2],
        'default',
        'P1-2: loadBubbleCoreWasmFromUrl must use cache: "default" instead of force-cache',
      );
      assert.ok(a && a === b && b === c && getLoadedBubbleModelBytes() === a);
      assert.equal(getLoadedBubbleModelHeader()?.archId, 5);
      assert.equal(getLoadedBubbleModelHeader()?.inputSize, 320);
      assert.equal(getLoadedBubbleModelHeader()?.inChannels, 5);
      assert.equal(getLoadedBubbleModelHeader()?.outChannels, 3);
      assert.equal(getLoadedBubbleModelHeader()?.quantMode, 2);
      assert.ok(wa && wa === wb && getLoadedBubbleWasmBytes() === wa);
      assert.equal(a.byteLength, validBuf.byteLength);

      // Corrupt payloads fail safely to null without throwing.
      resetBubbleModelAssetLoaderForTests();
      globalThis.fetch = async () => ({
        ok: true,
        arrayBuffer: async () => new ArrayBuffer(128),
      });
      assert.equal(await loadBubbleModelAsset(), null);
      assert.equal(await loadBubbleWasmAsset(), null);
      assert.equal(getLoadedBubbleModelBytes(), null);
      assert.equal(getLoadedBubbleWasmBytes(), null);
    } finally {
      restoreHardware();
    }
  } finally {
    resetBubbleModelAssetLoaderForTests();
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
  }
});

test('chooseStickerPlacement centers over R_tight with minimal clamping and cycleStickerZoom rotates cleanly', async () => {
  const { chooseStickerPlacement, cycleStickerZoom } = await geometryPromise;
  const centered = chooseStickerPlacement({
    source: { x: 400, y: 300, w: 120, h: 100 },
    stickerWidth: 260,
    stickerHeight: 220,
    contentWidth: 260,
    viewportWidth: 1100,
    viewportHeight: 800,
    margin: 8,
  });
  assert.equal(centered.x, 330);
  assert.equal(centered.y, 240);
  assert.equal(centered.originDx, 0);
  assert.equal(centered.originDy, 0);
  assert.ok(centered.initialScale > 0.35 && centered.initialScale < 0.6);

  const clampedEdge = chooseStickerPlacement({
    source: { x: 4, y: 4, w: 80, h: 60 },
    stickerWidth: 260,
    stickerHeight: 220,
    contentWidth: 260,
    viewportWidth: 360,
    viewportHeight: 640,
    margin: 8,
  });
  assert.equal(clampedEdge.x, 8);
  assert.equal(clampedEdge.y, 8);
  assert.ok(clampedEdge.originDx < 0 && clampedEdge.originDy < 0);

  assert.equal(cycleStickerZoom('auto'), '2');
  assert.equal(cycleStickerZoom('2'), '2.5');
  assert.equal(cycleStickerZoom('2.5'), '3');
  assert.equal(cycleStickerZoom('3'), '1.5');
  assert.equal(cycleStickerZoom('1.5'), 'auto');
});

function loadCreateHoverToZoomController() {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  assert.match(
    magnifierSrc,
    /if\s*\(\s*settings\.hoverToZoom\s*\)\s*\{[\s\S]{0,200}?createHoverToZoomController\s*\(/,
    'ReaderBubbleMagnifier must delegate hoverToZoom handling to createHoverToZoomController',
  );

  const fnStart = magnifierSrc.indexOf('export function createHoverToZoomController');
  assert.ok(fnStart >= 0, 'ReaderBubbleMagnifier.tsx must export createHoverToZoomController');
  const openBrace = magnifierSrc.indexOf('{', fnStart);
  assert.ok(openBrace >= 0, 'createHoverToZoomController opening brace not found');
  let depth = 0;
  let fnEnd = -1;
  for (let i = openBrace; i < magnifierSrc.length; i += 1) {
    if (magnifierSrc[i] === '{') depth += 1;
    else if (magnifierSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        fnEnd = i + 1;
        break;
      }
    }
  }
  assert.ok(fnEnd > openBrace, 'createHoverToZoomController closing brace not found');

  const rawTsFn = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
  const jsFn =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(rawTsFn)
      : rawTsFn;
  return new Function(`${jsFn}\nreturn createHoverToZoomController;`)();
}

function createFakeHoverHarness(createHoverToZoomController) {
  let now = 0;
  let nextId = 1;
  const timers = new Map();

  const scheduleTimeout = (fn, ms) => {
    const id = nextId;
    nextId += 1;
    timers.set(id, { due: now + ms, fn });
    return id;
  };
  const cancelTimeout = (id) => {
    timers.delete(id);
  };
  const advance = (ms) => {
    const target = now + ms;
    while (true) {
      let earliestId = null;
      let earliestDue = Infinity;
      for (const [id, entry] of timers.entries()) {
        if (entry.due <= target && entry.due < earliestDue) {
          earliestDue = entry.due;
          earliestId = id;
        }
      }
      if (earliestId === null) break;
      const entry = timers.get(earliestId);
      timers.delete(earliestId);
      now = entry.due;
      entry.fn();
    }
    now = target;
  };

  const bubbleA = { rect: { x: 100, y: 100, w: 120, h: 100 }, kind: 'white', score: 0.9, textDensity: 0.1 };
  const bubbleB = { rect: { x: 400, y: 100, w: 120, h: 100 }, kind: 'white', score: 0.88, textDensity: 0.1 };
  const bubbles = [bubbleA, bubbleB];
  const img = { id: 'page-1' };

  let popup = null;
  let closeCount = 0;
  let refineCount = 0;
  let preloadCount = 0;
  const settings = { enabled: true, hoverToZoom: true };

  const inRect = (x, y, rect) => x >= rect.x && x <= rect.x + rect.w && y >= rect.y && y <= rect.y + rect.h;

  const controller = createHoverToZoomController({
    getSettings: () => settings,
    isOverlayVisible: () => false,
    hasBlockingModal: () => false,
    getPopup: () => popup,
    setPopup: (next) => {
      popup = next;
    },
    close: () => {
      closeCount += 1;
      popup = null;
    },
    refineWithFullPage: () => {
      refineCount += 1;
    },
    getActiveSourceRect: (current) => current.bubbles[current.index]?.rect ?? null,
    getCardRect: () => {
      if (!popup) return null;
      const r = popup.bubbles[popup.index].rect;
      return { x: r.x - 20, y: r.y - 20, w: r.w + 40, h: r.h + 40 };
    },
    findPageImageAt: () => img,
    clientToNatural: (_img, x, y) => ({ x, y }),
    detectClickCandidateSync: (_img, x, y) => {
      if (inRect(x, y, bubbleA.rect)) return { bubbles, index: 0 };
      if (inRect(x, y, bubbleB.rect)) return { bubbles, index: 1 };
      return null;
    },
    getSourceToken: () => 'classic-cv@1|page-1|800x1200|/p1',
    preloadDetection: () => {
      preloadCount += 1;
    },
    scheduleTimeout,
    cancelTimeout,
  });

  return {
    controller,
    advance,
    getPopup: () => popup,
    getCloseCount: () => closeCount,
    getRefineCount: () => refineCount,
    getPreloadCount: () => preloadCount,
  };
}

test('hoverToZoom: Portal backdrop/popup pointerleave and null-relatedTarget reflow do not self-close newly opened sticker', () => {
  const createHoverToZoomController = loadCreateHoverToZoomController();
  const originalElement = globalThis.Element;
  const originalWindow = globalThis.window;

  class MockElement {
    constructor(attrs = {}) {
      this.attrs = attrs;
    }
    closest(selector) {
      if (
        selector.includes('data-reader-bubble-backdrop="true"') &&
        this.attrs['data-reader-bubble-backdrop'] === 'true'
      ) {
        return this;
      }
      if (
        selector.includes('data-reader-bubble-popup="true"') &&
        this.attrs['data-reader-bubble-popup'] === 'true'
      ) {
        return this;
      }
      return null;
    }
  }

  globalThis.Element = MockElement;
  globalThis.window = { innerWidth: 1200, innerHeight: 800, visualViewport: { scale: 1 } };

  try {
    const h = createFakeHoverHarness(createHoverToZoomController);

    // Hover over bubble A for 80ms -> opens hover popup.
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    h.advance(80);
    assert.ok(h.getPopup()?.openedByHover);
    assert.equal(h.getPopup().index, 0);

    // 1. Body-level Portal backdrop mounts under the stationary cursor -> scrollElement fires pointerleave.
    const backdropEl = new MockElement({ 'data-reader-bubble-backdrop': 'true' });
    h.controller.handleHoverLeave({ relatedTarget: backdropEl, clientX: 150, clientY: 150 });
    h.advance(200);
    assert.ok(h.getPopup(), 'pointerleave onto Portal backdrop must not self-close sticker');
    assert.equal(h.getCloseCount(), 0);

    // 2. pointerleave onto popup dialog itself must also stay open.
    const popupEl = new MockElement({ 'data-reader-bubble-popup': 'true' });
    h.controller.handleHoverLeave({ relatedTarget: popupEl, clientX: 150, clientY: 150 });
    h.advance(200);
    assert.ok(h.getPopup(), 'pointerleave onto Portal popup must not self-close sticker');
    assert.equal(h.getCloseCount(), 0);

    // 3. Layout/reflow hit-test recomputation emitting relatedTarget === null while pointer stays inside source/card.
    h.controller.handleHoverLeave({ relatedTarget: null, clientX: 150, clientY: 150 });
    h.advance(200);
    assert.ok(h.getPopup(), 'null relatedTarget while last pointer is inside active bubble must not close');
    assert.equal(h.getCloseCount(), 0);

    // Synthetic null relatedTarget with default (0,0) coordinates still falls back to lastPointer inside bubble.
    h.controller.handleHoverLeave({ relatedTarget: null, clientX: 0, clientY: 0 });
    h.advance(200);
    assert.ok(h.getPopup(), 'synthetic null relatedTarget reflow must stay open via lastPointer');
    assert.equal(h.getCloseCount(), 0);

    // 4. Genuine leave to an unrelated element outside the reader DOES close after 120ms.
    const sidebarEl = new MockElement({});
    h.controller.handleHoverLeave({ relatedTarget: sidebarEl, clientX: 10, clientY: 10 });
    h.advance(120);
    assert.equal(h.getPopup(), null, 'leaving to unrelated non-portal element must close after 120ms');
    assert.equal(h.getCloseCount(), 1);

    // 5. Genuine viewport exit (relatedTarget === null and clientY < 0) DOES close after 120ms.
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    h.advance(80);
    assert.ok(h.getPopup());
    h.controller.handleHoverLeave({ relatedTarget: null, clientX: 150, clientY: -4 });
    h.advance(120);
    assert.equal(h.getPopup(), null, 'leaving browser viewport must close hover popup after 120ms');
    assert.equal(h.getCloseCount(), 2);
  } finally {
    globalThis.Element = originalElement;
    globalThis.window = originalWindow;
  }
});

test('hoverToZoom: switching from bubble A to sibling bubble B cancels stale closeTimer and never kills B', () => {
  const createHoverToZoomController = loadCreateHoverToZoomController();
  const originalWindow = globalThis.window;
  globalThis.window = { innerWidth: 1200, innerHeight: 800, visualViewport: { scale: 1 } };

  try {
    const h = createFakeHoverHarness(createHoverToZoomController);

    // Open bubble A (index 0).
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    h.advance(80);
    assert.equal(h.getPopup()?.index, 0);

    // Move directly onto bubble B: starts A's 120ms closeTimer AND B's 80ms openTimer.
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 450, clientY: 150 });
    // At 80ms, openTimer switches to bubble B and MUST clear A's pending 120ms closeTimer.
    h.advance(80);
    assert.equal(h.getPopup()?.index, 1, 'bubble B must open at 80ms');

    // Advance past the original 120ms mark (+80ms more = 160ms total): bubble B must remain open.
    h.advance(80);
    assert.equal(h.getPopup()?.index, 1, 'stale closeTimer from bubble A must not kill bubble B at 120ms');
    assert.equal(h.getCloseCount(), 0);

    // Moving briefly off bubble B then back inside bubble B within 120ms cancels closeTimer & stays open.
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 300, clientY: 300 });
    h.advance(60);
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 450, clientY: 150 });
    h.advance(200);
    assert.equal(h.getPopup()?.index, 1, 'returning inside bubble B must cancel closeTimer');
    assert.equal(h.getCloseCount(), 0);

    // Moving off bubble B into blank area and staying there closes after 120ms (openTimer at 80ms does not cancel closeTimer).
    h.controller.handleHoverMove({ pointerType: 'mouse', clientX: 300, clientY: 300 });
    h.advance(80);
    assert.equal(h.getPreloadCount(), 1);
    assert.equal(h.getPopup()?.index, 1, 'popup should wait full 120ms before closing');
    h.advance(40);
    assert.equal(h.getPopup(), null, 'popup must close at 120ms when hovering blank space');
    assert.equal(h.getCloseCount(), 1);
  } finally {
    globalThis.window = originalWindow;
  }
});

test('hoverToZoom: visualViewport.scale > 1.01 suppresses both handleHoverMove and pending openTimer', () => {
  const createHoverToZoomController = loadCreateHoverToZoomController();
  const originalWindow = globalThis.window;

  try {
    // 1. Already zoomed (> 1.01): handleHoverMove must not schedule/open a popup.
    globalThis.window = { innerWidth: 1200, innerHeight: 800, visualViewport: { scale: 1.25 } };
    const hZoomed = createFakeHoverHarness(createHoverToZoomController);
    hZoomed.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    hZoomed.advance(200);
    assert.equal(hZoomed.getPopup(), null, 'hover move under visualViewport.scale > 1.01 must not open popup');

    // 2. Pinch-zoom starts after hover begins (scale crosses 1.01 before 80ms openTimer fires): openTimer must abort.
    globalThis.window = { innerWidth: 1200, innerHeight: 800, visualViewport: { scale: 1.0 } };
    const hRace = createFakeHoverHarness(createHoverToZoomController);
    hRace.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    hRace.advance(40);
    globalThis.window.visualViewport.scale = 1.15;
    hRace.advance(100);
    assert.equal(hRace.getPopup(), null, 'pending openTimer must abort when visualViewport.scale > 1.01');

    // 3. Moving while zoomed cancels any pending openTimer even if scale returns to 1.0 before 80ms.
    globalThis.window.visualViewport.scale = 1.0;
    hRace.controller.handleHoverMove({ pointerType: 'mouse', clientX: 150, clientY: 150 });
    hRace.advance(30);
    globalThis.window.visualViewport.scale = 1.2;
    hRace.controller.handleHoverMove({ pointerType: 'mouse', clientX: 152, clientY: 152 });
    globalThis.window.visualViewport.scale = 1.0;
    hRace.advance(100);
    assert.equal(hRace.getPopup(), null, 'pointermove during zoom must clear already-scheduled openTimer');
  } finally {
    globalThis.window = originalWindow;
  }
});

test('Rev44-P2-5: WASM rejects NaN/Infinity weights & biases, pre-composites alpha over white, and uses BT.709', async () => {
  const { MABM_HEADER_BYTES, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  const raw = fs.readFileSync(MABM_PATH);
  const rawHeader = parseMabmHeader(new Uint8Array(raw.buffer, raw.byteOffset, raw.byteLength));
  assert.ok(rawHeader, 'shipped .mabm header must parse cleanly');

  const patchAndReSign = (mutate) => {
    const buf = new Uint8Array(raw.byteLength);
    buf.set(raw);
    const view = new DataView(buf.buffer);
    mutate(view);
    const newCrc = wasm.crc32(buf.subarray(MABM_HEADER_BYTES));
    view.setUint32(24, newCrc, true);
    return buf;
  };

  // 1. FP16 NaN (0x7e00) & +Infinity (0x7c00) in FP16 scales/weight section must fail even with valid CRC32.
  const nanWeight = patchAndReSign((v) => v.setUint16(MABM_HEADER_BYTES + 20, 0x7e00, true));
  const infWeight = patchAndReSign((v) => v.setUint16(MABM_HEADER_BYTES + 40, 0x7c00, true));
  assert.equal(wasm.loadModel(nanWeight).loaded, false, 'WASM must reject FP16 NaN weight/scale');
  assert.equal(wasm.loadModel(infWeight).loaded, false, 'WASM must reject FP16 Infinity weight/scale');

  // 2. FP32 NaN & -Infinity in bias section must fail even with valid CRC32 (works for FP16, W8A32, and W8A8 layouts).
  const biasOffset =
    rawHeader.quantMode === 1 || rawHeader.quantMode === 2
      ? MABM_HEADER_BYTES + rawHeader.scaleCount * 2 + rawHeader.weightCount
      : MABM_HEADER_BYTES + rawHeader.weightCount * 2;
  const nanBias = patchAndReSign((v) => v.setFloat32(biasOffset + 8, Number.NaN, true));
  const infBias = patchAndReSign((v) => v.setFloat32(biasOffset + 12, Number.NEGATIVE_INFINITY, true));
  assert.equal(wasm.loadModel(nanBias).loaded, false, 'WASM must reject FP32 NaN bias');
  assert.equal(wasm.loadModel(infBias).loaded, false, 'WASM must reject FP32 -Infinity bias');

  // 3. Alpha white-paper pre-compositing & v2.2 hybrid tap heatmap in single-source WASM buildMicroUNetInputRgba.
  const semiRgba = new Uint8ClampedArray(256 * 256 * 4);
  semiRgba.fill(255);
  // Pixel (0,0): black with alpha=0 -> fully white (1.0)
  semiRgba[0] = 0;
  semiRgba[1] = 0;
  semiRgba[2] = 0;
  semiRgba[3] = 0;
  // Pixel (1,0): pure black with alpha=128 -> ~0.498 over white paper
  semiRgba[4] = 0;
  semiRgba[5] = 0;
  semiRgba[6] = 0;
  semiRgba[7] = 128;
  const tensor = wasm.buildMicroUNetInputRgba(semiRgba, 256, 128, 128, false);
  const hw = 256 * 256;
  assert.ok(Math.abs(tensor[0] - 1.0) < 1e-4, `alpha=0 pixel must composite to white 1.0, got ${tensor[0]}`);
  assert.ok(Math.abs(tensor[1] - 127 / 255) < 0.01, `alpha=128 black pixel must composite to ~0.498, got ${tensor[1]}`);
  // Full-canvas white cavity fails leak guard (spansLR && spansTB && area > 44000) -> pure v2.2 dual Gaussian:
  // 0.28*exp(-400/392) + 0.42*exp(-400/6272) at d=20.
  const expectedTap20 = Math.fround(
    Math.fround(Math.fround(0.28) * Math.fround(Math.exp(Math.fround(-400 / 392.0)))) +
      Math.fround(Math.fround(0.42) * Math.fround(Math.exp(Math.fround(-400 / 6272.0)))),
  );
  const actualTap20 = tensor[3 * hw + 128 * 256 + 148];
  assert.ok(
    Math.abs(actualTap20 - expectedTap20) < 1e-5,
    `v2.2 tap at d=20 mismatch: got ${actualTap20}, expected ${expectedTap20}`,
  );

  // 4. BT.709 coefficients in NaturalBubbleStickerEngine foreground color pipeline.
  const engineSrc = fs.readFileSync(path.join(hostDir, 'NaturalBubbleStickerEngine.ts'), 'utf8');
  assert.match(engineSrc, /0\.2126\s*\*\s*r\s*\+\s*0\.7152\s*\*\s*g\s*\+\s*0\.0722\s*\*\s*b/);
});

test('2A & Rev44-P1-3: black-line barrier cuts and hard-zeros touching neighbor bubble while preserving open-white conjoined bubbles and expanding inner-wall ROI', async () => {
  const wasm = await getWasm();
  const {
    computeNaturalStickerRoi,
    detectInnerWallHit,
    computeExpandedNaturalStickerRoi,
  } = await stickerPromise;

  const size = 256;
  const buildDoubleBubbleRgba = (openWhitePassage) => {
    const rgba = createImage(size, size, 248);
    // Left bubble centered at (86, 128) rx=42, ry=46; right bubble centered at (170, 128) rx=42, ry=46.
    ellipse(rgba, size, size, 86, 128, 42, 46, 15, 4);
    ellipse(rgba, size, size, 170, 128, 42, 46, 15, 4);
    if (openWhitePassage) {
      // Open white neck connecting both chambers with zero dark barrier.
      fillRect(rgba, size, size, 120, 114, 16, 28, 250);
    } else {
      // Explicit black dividing ink wall between the two touching bubbles.
      fillRect(rgba, size, size, 126, 90, 5, 76, 15);
    }
    return rgba;
  };

  const buildDoubleProb = (includeBridge) => {
    const prob = new Float32Array(size * size);
    for (let y = 0; y < size; y += 1) {
      for (let x = 0; x < size; x += 1) {
        const dL = ((x - 86) / 42) ** 2 + ((y - 128) / 46) ** 2;
        const dR = ((x - 170) / 42) ** 2 + ((y - 128) / 46) ** 2;
        const inBridge = includeBridge && x >= 118 && x <= 138 && y >= 114 && y <= 142;
        if (dL <= 1 || dR <= 1 || inBridge) {
          prob[y * size + x] = 0.94;
        }
      }
    }
    return prob;
  };

  // Case 1: Touching double bubbles separated by dark ink barrier -> neighbor strictly zeroed (Rev44-P1-3).
  const separatedRgba = buildDoubleBubbleRgba(false);
  const separatedRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: buildDoubleProb(true),
    guideRgba: separatedRgba,
    size,
    isDarkBubble: 0,
    tapX: 86,
    tapY: 128,
  });
  assert.ok(separatedRes && separatedRes.area >= 24, 'target left bubble must pass Stage-3 gate');
  assert.ok(separatedRes.cleanedSticker[128 * size + 86] > 0.9, 'target left chamber must remain high');
  assert.equal(
    separatedRes.cleanedSticker[128 * size + 170],
    0,
    'neighbor bubble >4px across black line must be hard-zeroed to 0 (Rev44-P1-3)',
  );
  assert.equal(
    separatedRes.cleanedSticker[128 * size + 150],
    0,
    'neighbor inner side >4px beyond black barrier must be hard-zeroed',
  );

  // Case 2: Open-white conjoined double bubble -> both chambers preserved cleanly.
  const conjoinedRgba = buildDoubleBubbleRgba(true);
  const conjoinedRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: buildDoubleProb(true),
    guideRgba: conjoinedRgba,
    size,
    isDarkBubble: 0,
    tapX: 86,
    tapY: 128,
  });
  assert.ok(conjoinedRes && conjoinedRes.area >= 24, 'conjoined white bubble must pass Stage-3 gate');
  assert.ok(conjoinedRes.cleanedSticker[128 * size + 86] > 0.9, 'left conjoined chamber must remain high');
  assert.ok(conjoinedRes.cleanedSticker[128 * size + 170] > 0.9, 'right conjoined chamber must be preserved');

  // Case 3: Wave A2 bloated Stage-1 tap clamping (unified with tap-centered long-press) & R6 inner-wall 1.42x anchored auto-expand (wallMargin=3@256).
  const giantRoi = computeNaturalStickerRoi(
    { x: 100, y: 100, w: 600, h: 700 },
    1000,
    1400,
    { x: 250, y: 300 },
  );
  assert.equal(giantRoi.roiSpan, Math.round(280 * 1.48), `bloated candidate roiSpan must frame 280*1.48 local window, got ${giantRoi.roiSpan}`);
  const giantCenterX = giantRoi.roiX + giantRoi.roiSpan / 2;
  assert.ok(Math.abs(giantCenterX - 250) <= 2, `bloated candidate ROI center must anchor on tapX=250, got ${giantCenterX}`);

  const smallRoi = computeNaturalStickerRoi({ x: 300, y: 400, w: 120, h: 120 }, 1000, 1400, { x: 360, y: 460 });
  assert.equal(detectInnerWallHit({ minX: 40, minY: 40, maxX: 250, maxY: 200 }, smallRoi, 1000, 1400).hit, false);
  const hitRightBounds = { minX: 40, minY: 40, maxX: 253, maxY: 200 };
  const hitRight = detectInnerWallHit(hitRightBounds, smallRoi, 1000, 1400);
  assert.equal(hitRight.hit, true);
  assert.equal(hitRight.right, true);
  const expanded = computeExpandedNaturalStickerRoi(smallRoi, hitRightBounds, 1000, 1400);
  assert.ok(expanded && expanded.roiSpan === Math.round(smallRoi.roiSpan * 1.42), 'expanded ROI must grow 1.42x on single wall hit');
  assert.ok(
    expanded.roiX + expanded.roiSpan / 2 > smallRoi.roiX + smallRoi.roiSpan / 2,
    'expanded ROI center must shift toward hit right wall',
  );

  // Touching the true physical page border must NOT trigger inner-wall expand.
  const borderRoi = computeNaturalStickerRoi({ x: 0, y: 400, w: 120, h: 120 }, 1000, 1400, { x: 40, y: 460 });
  const physicalLeftHit = detectInnerWallHit({ minX: 1, minY: 40, maxX: 180, maxY: 200 }, borderRoi, 1000, 1400);
  assert.equal(physicalLeftHit.left, false, 'physical left page border must not count as inner wall');
});

test('Stage-1 & Stage-3 anti-sieve gating rejects fake artwork bubbles and returns null without rectangular fallback', async () => {
  const wasm = await getWasm();
  const { renderNaturalBubbleSticker, computeNaturalStickerRoi } = await stickerPromise;

  // Stage-1a: Gray shaded panel interior (mean < 196) enclosed in black border must be rejected.
  const grayArtwork = createImage(400, 320, 140);
  ellipse(grayArtwork, 400, 320, 200, 160, 100, 75, 10, 6);
  drawText(grayArtwork, 400, 320, 200, 160, 4, 3, 15);
  assert.deepEqual(wasmDetectBubbles(wasm, { width: 400, height: 320, rgba: grayArtwork }), []);

  // Stage-1b: Tiny dark smudge (< 0.45% area / < 3 holes) must be rejected.
  const tinyDark = createImage(400, 320, 245);
  ellipse(tinyDark, 400, 320, 200, 160, 10, 10, 10);
  fillRect(tinyDark, 400, 320, 198, 158, 4, 4, 245);
  assert.deepEqual(wasmDetectBubbles(wasm, { width: 400, height: 320, rgba: tinyDark }), []);

  // Stage-1c: Local Tier-2 on dense dark artwork without allowFallback must return null.
  const denseDark = createImage(400, 320, 120);
  fillRect(denseDark, 400, 320, 180, 140, 10, 10, 10);
  assert.equal(wasmDetectLocalSeed(wasm, { width: 400, height: 320, rgba: denseDark }, 200, 160), null);

  // Stage-3: Sieve-like / hollow prob256 (low preFillSolidity < 0.68 & thin hollow ring fillToBox < 0.24) must be rejected and render null.
  const size = 256;
  const whiteRgba = createImage(size, size, 248);
  const sieveProb = new Float32Array(size * size);
  const thinRingProb = new Float32Array(size * size);
  for (let y = 60; y < 196; y += 1) {
    for (let x = 60; x < 196; x += 1) {
      const d = Math.hypot(x - 128, y - 128);
      // Multi-hole sieve (each hole <= 1800px bounded fill limit -> preFillSolidity << 0.68)
      if (d <= 56 && (x % 12 < 3 || y % 12 < 3)) {
        sieveProb[y * size + x] = 0.92;
      }
      // Thin hollow ring (fillToBox < 0.24 even when Surgery C skips >1800px low-prob hole fill)
      if (d >= 49 && d <= 56) {
        thinRingProb[y * size + x] = 0.92;
      }
    }
  }
  const sieveGate = wasm.extractTightBubbleBoundsClipped({
    probSticker: sieveProb,
    guideRgba: whiteRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 76,
  });
  assert.equal(sieveGate === null, true, 'sieve-like perforated mask must fail Stage-3 gate in WASM');
  const thinRingGate = wasm.extractTightBubbleBoundsClipped({
    probSticker: thinRingProb,
    guideRgba: whiteRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 76,
  });
  assert.equal(thinRingGate === null, true, 'thin hollow ring mask must fail Stage-3 gate in WASM');

  const roi = computeNaturalStickerRoi({ x: 60, y: 60, w: 136, h: 136 }, size, size, { x: 128, y: 76 });
  const rejectedSticker = renderNaturalBubbleSticker(
    {
      modelRgba: whiteRgba,
      hdRgba: whiteRgba,
      hdPixelWidth: size,
      hdPixelHeight: size,
      roi,
      bubbleKind: 'white',
      cachedProbSticker: sieveProb,
      cachedGridSize: 256,
      cachedUsedNeural: true,
      shadowEnabled: false,
    },
    wasm,
  );
  assert.equal(rejectedSticker === null, true, 'Stage-3 rejection must return null (never fallback to rectangle)');
});

test('Stage-4: white-core distance shaves external dark spikes and closes interior holes while preserving outer 180..254 AA edge', async () => {
  const wasm = await getWasm();

  // 1. White-core external dark-spike shaving via WASM ma_unet_refine_alpha_dual.
  const w = 120;
  const h = 120;
  const alpha = new Uint8Array(w * h);
  const guide = new Float32Array(w * h);
  guide.fill(0.95);
  for (let y = 0; y < h; y += 1) {
    for (let x = 0; x < w; x += 1) {
      const idx = y * w + x;
      const d = Math.hypot(x - 60, y - 60);
      if (d <= 22) {
        alpha[idx] = 255;
        guide[idx] = 0.95; // white bubble core
      } else if (d <= 25) {
        alpha[idx] = 240;
        guide[idx] = 0.1; // real 3px black ink rim (within maxRimPx ~4.5px)
      }
    }
  }
  // Attach an external dark hair spike extending 24px to the right of the white core (x=82..106).
  for (let y = 57; y <= 63; y += 1) {
    for (let x = 82; x <= 106; x += 1) {
      alpha[y * w + x] = 235;
      guide[y * w + x] = 0.12;
    }
  }
  const refined = wasm.refineAlphaStage4Dual(guide, null, null, alpha, w, h, false);
  assert.ok(refined[60 * w + 84] >= 200, 'real ink border within maxRimPx must stay intact');
  assert.equal(refined[60 * w + 102], 0, 'far external dark hair spike beyond maxRimPx+2px must be shaved to 0');

  // 2. Outer-AA-preserving interior hole closing via WASM ma_unet_refine_alpha_dual.
  const cw = 40;
  const ch = 40;
  const holeAlpha = new Uint8Array(cw * ch);
  const holeGuide = new Float32Array(cw * ch);
  holeGuide.fill(0.95);
  for (let y = 8; y <= 31; y += 1) {
    for (let x = 8; x <= 31; x += 1) {
      const isOuterRing = x === 8 || x === 31 || y === 8 || y === 31;
      const isInnerHole = x >= 17 && x <= 22 && y >= 17 && y <= 22;
      holeAlpha[y * cw + x] = isOuterRing ? 205 : isInnerHole ? 40 : 255;
    }
  }
  const closed = wasm.refineAlphaStage4Dual(holeGuide, null, null, holeAlpha, cw, ch, false);
  assert.equal(closed[20 * cw + 20], 255, 'interior dark-text burn-through hole must close to 255');
  assert.equal(closed[8 * cw + 20], 205, 'outer 180..254 anti-aliased edge touching exterior must remain untouched');
  assert.equal(closed[20 * cw + 8], 205, 'left outer anti-aliased edge must remain untouched');
  assert.equal(closed[0], 0, 'exterior must remain 0');
});

test('1A deterministic single-click close removes trySwitchToBubbleAt and disables default full-page scan on sticker open', () => {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  assert.equal(
    magnifierSrc.includes('trySwitchToBubbleAt'),
    false,
    'ReaderBubbleMagnifier.tsx must remove trySwitchToBubbleAt for 1A deterministic close',
  );
  assert.match(
    magnifierSrc,
    /const\s+handleBackdropClick\s*=\s*\(\s*\)\s*=>\s*\{\s*if\s*\(!popup\)\s*return;\s*close\(\);\s*\};/,
    'handleBackdropClick must unconditionally call close()',
  );
  assert.match(
    magnifierSrc,
    /if\s*\(\s*settingsRef\.current\.displayStyle\s*!==\s*'natural_sticker'\s*\)\s*\{\s*refineWithFullPage\(next\);\s*\}/,
    'openFromClick must skip default background full-page scan in natural_sticker mode',
  );
  assert.match(
    magnifierSrc,
    /if\s*\(!result\)\s*\{[\s\S]{0,160}?close\(\);\s*return;\s*\}/,
    'Stage-3 null rejection in NATURAL_STICKER mode must silently close without rectangular fallback',
  );
});

test('Rev44-P1-2: overrideSrc unfiltered page registry decouples source token and applies foreground-only filter without white shadow halo', async () => {
  const wasm = await getWasm();
  const {
    registerUnfilteredPageSource,
    getUnfilteredPageSource,
    clearUnfilteredPageSource,
    getBubbleDetectorSourceToken,
  } = await servicePromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  const mockImg = {
    src: 'blob:baked-levels-invert-1',
    currentSrc: 'blob:baked-levels-invert-1',
    naturalWidth: 800,
    naturalHeight: 1200,
    dataset: { readerPageSrc: '/pages/1', readerHasInvert: 'true' },
    getAttribute(name) {
      return name === 'src' ? this.src : null;
    },
  };

  registerUnfilteredPageSource(mockImg, {
    unfilteredSrc: 'blob:unfiltered-orig-1',
    naturalWidth: 1600,
    naturalHeight: 2400,
    hasBakedOverride: true,
    hasInvert: true,
  });
  const meta = getUnfilteredPageSource(mockImg);
  assert.ok(meta && meta.unfilteredSrc === 'blob:unfiltered-orig-1' && meta.hasBakedOverride === true);
  const tokenA = getBubbleDetectorSourceToken(mockImg);
  assert.match(tokenA, /\|unfiltered:blob:unfiltered-orig-1$/);

  mockImg.src = 'blob:baked-levels-invert-2';
  const tokenB = getBubbleDetectorSourceToken(mockImg);
  assert.notEqual(tokenA, tokenB, 'source token must invalidate when baked overrideSrc changes');
  clearUnfilteredPageSource(mockImg);
  assert.equal(getUnfilteredPageSource(mockImg), null);

  // Foreground-only Levels + Invert on unfiltered bubble with shadowEnabled=false:
  // white paper -> dark (< 25), black text -> bright (> 230), 4 corners transparent, zero white halo outside foreground.
  const img = bubbleImage();
  const roi = computeNaturalStickerRoi({ x: 100, y: 85, w: 200, h: 150 }, img.width, img.height, {
    x: 200,
    y: 160,
  });
  const modelRgba = new Uint8ClampedArray(256 * 256 * 4);
  for (let y = 0; y < 256; y += 1) {
    for (let x = 0; x < 256; x += 1) {
      const sx = Math.floor(roi.roiX + (x / 256) * roi.roiSpan);
      const sy = Math.floor(roi.roiY + (y / 256) * roi.roiSpan);
      const dstP = (y * 256 + x) * 4;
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
  const hdCrop = cropImage(img, { sx: roi.hdX, sy: roi.hdY, sw: roi.hdW, sh: roi.hdH });
  const invertedOut = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      colorFilter: {
        invert: true,
        mangaFilter: { level: { enabled: true, blackPoint: 15, whitePoint: 240, gamma: 1.0 } },
      },
      shadowEnabled: false,
    },
    wasm,
  );
  assert.ok(invertedOut, 'inverted foreground-only sticker must render');
  const outPx = new Uint8ClampedArray(invertedOut.rgbaBuffer);
  const { width: iw, height: ih } = invertedOut;
  // 4 corners transparent
  assert.equal(outPx[3], 0);
  assert.equal(outPx[(iw - 1) * 4 + 3], 0);
  assert.equal(outPx[((ih - 1) * iw) * 4 + 3], 0);
  assert.equal(outPx[(iw * ih - 1) * 4 + 3], 0);

  let darkPaperCount = 0;
  let brightTextCount = 0;
  let exteriorMarginAlphaCount = 0;
  for (let y = 0; y < ih; y += 1) {
    for (let x = 0; x < iw; x += 1) {
      const i = y * iw + x;
      const r = outPx[i * 4];
      const g = outPx[i * 4 + 1];
      const b = outPx[i * 4 + 2];
      const a = outPx[i * 4 + 3];
      const inMargin =
        x < invertedOut.padLeft ||
        x >= invertedOut.padLeft + invertedOut.tightWidth ||
        y < invertedOut.padTop ||
        y >= invertedOut.padTop + invertedOut.tightHeight;
      if (inMargin && a > 0) {
        exteriorMarginAlphaCount += 1;
      }
      if (a === 255) {
        if (r < 25 && g < 25 && b < 25) darkPaperCount += 1;
        if (r > 220 && g > 220 && b > 220) brightTextCount += 1;
      }
    }
  }
  assert.ok(darkPaperCount > 500, `inverted white bubble paper must turn dark, got ${darkPaperCount}`);
  assert.ok(brightTextCount > 100, `inverted dark bubble text must turn bright, got ${brightTextCount}`);
  assert.equal(exteriorMarginAlphaCount, 0, 'inverted sticker with shadowEnabled=false must have zero exterior halo pixels');

  // Non-inverted foreground-only sepia filter with shadowEnabled=true: shadow pixels stay pure black (0,0,0), never tinted.
  const sepiaWithShadow = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      colorFilter: { sepia: true },
      shadowEnabled: true,
    },
    wasm,
  );
  assert.ok(sepiaWithShadow);
  const sPx = new Uint8ClampedArray(sepiaWithShadow.rgbaBuffer);
  let pureBlackShadowPixels = 0;
  let tintedShadowPixels = 0;
  for (let y = sepiaWithShadow.padTop + sepiaWithShadow.tightHeight; y < sepiaWithShadow.height; y += 1) {
    for (let x = 0; x < sepiaWithShadow.width; x += 1) {
      const p = (y * sepiaWithShadow.width + x) * 4;
      if (sPx[p + 3] > 0) {
        if (sPx[p] === 0 && sPx[p + 1] === 0 && sPx[p + 2] === 0) pureBlackShadowPixels += 1;
        else tintedShadowPixels += 1;
      }
    }
  }
  assert.ok(pureBlackShadowPixels > 20, 'non-inverted sticker must still render soft black contour shadow');
  assert.equal(tintedShadowPixels, 0, 'foreground-only sepia filter must never tint the independent shadow layer');
});

test('3B-P1-1: bubbleSettings.enabled gates SpinnerImage ImageBitmap capture, clears LRU decode cache on disable, and caps LRU at MAX_UNFILTERED_DECODE_CACHE', async () => {
  const {
    MAX_UNFILTERED_DECODE_CACHE,
    isBubbleMagnifierEnabled,
    setBubbleMagnifierEnabled,
    subscribeBubbleMagnifierEnabled,
    registerUnfilteredPageSource,
    getUnfilteredPageSource,
    clearUnfilteredPageSource,
    warmUnfilteredImage,
    getUnfilteredDecodeCacheSizeForTests,
    clearBubbleDetectionCache,
  } = await servicePromise;

  assert.equal(MAX_UNFILTERED_DECODE_CACHE, 8, 'MAX_UNFILTERED_DECODE_CACHE must be pinned to 8');
  assert.equal(isBubbleMagnifierEnabled(), false, 'bubble magnifier must default to disabled');

  const originalImage = globalThis.Image;
  const originalCreateImageBitmap = globalThis.createImageBitmap;
  const restoreHardware = installMockHardwareGlobals();
  const events = [];
  let createdBitmaps = 0;
  let closedBitmaps = 0;
  let pendingResolve = null;

  class MockOffscreenImage {
    constructor() {
      this.complete = false;
      this.naturalWidth = 0;
      this.naturalHeight = 0;
      this.onload = null;
      this.onerror = null;
    }
    set src(val) {
      this._src = val;
      this.complete = true;
      this.naturalWidth = 800;
      this.naturalHeight = 1200;
      if (typeof this.onload === 'function') this.onload();
    }
    get src() {
      return this._src;
    }
  }

  try {
    globalThis.Image = MockOffscreenImage;
    globalThis.createImageBitmap = () => {
      createdBitmaps += 1;
      const bmp = {
        width: 800,
        height: 1200,
        closed: false,
        close() {
          if (!this.closed) {
            this.closed = true;
            closedBitmaps += 1;
          }
        },
      };
      return new Promise((resolve) => {
        pendingResolve = () => resolve(bmp);
      });
    };

    // Simulate SpinnerImage's gated capture/release lifecycle driven by bubbleSettings.enabled.
    const imgNode = {
      src: 'blob:orig-page-1',
      currentSrc: 'blob:orig-page-1',
      complete: true,
      naturalWidth: 800,
      naturalHeight: 1200,
      getAttribute: (name) => (name === 'src' ? imgNode.src : null),
    };
    let heldBitmap = null;
    let enabledRef = isBubbleMagnifierEnabled();
    const release = () => {
      const current = heldBitmap;
      heldBitmap = null;
      if (current) current.close();
    };
    const capture = (hasAdvancedFilter, overrideSrc) => {
      if (!enabledRef || !hasAdvancedFilter || overrideSrc) return;
      void globalThis.createImageBitmap(imgNode).then((bmp) => {
        if (!enabledRef) {
          bmp.close();
          return;
        }
        release();
        heldBitmap = bmp;
        registerUnfilteredPageSource(imgNode, {
          unfilteredSrc: imgNode.src,
          unfilteredBitmap: bmp,
          naturalWidth: imgNode.naturalWidth,
          naturalHeight: imgNode.naturalHeight,
          hasBakedOverride: false,
          hasInvert: false,
        });
      });
    };

    const unsub = subscribeBubbleMagnifierEnabled((enabled) => {
      events.push(enabled);
      enabledRef = enabled;
      if (!enabled) {
        release();
        clearUnfilteredPageSource(imgNode);
      }
    });

    try {
      // 1. Default disabled state (even with advanced baked filter active): ZERO ImageBitmap capture!
      capture(true, undefined);
      assert.equal(createdBitmaps, 0, 'disabled state must never call createImageBitmap');
      assert.equal(getUnfilteredPageSource(imgNode), null, 'disabled state must not register unfiltered entry');

      // 2. Enable -> capture succeeds and registers ImageBitmap.
      setBubbleMagnifierEnabled(true);
      assert.equal(isBubbleMagnifierEnabled(), true);
      capture(true, undefined);
      assert.equal(createdBitmaps, 1);
      pendingResolve();
      await Promise.resolve();
      assert.ok(getUnfilteredPageSource(imgNode)?.unfilteredBitmap, 'enabled state should capture ImageBitmap');

      // 3. Populate > MAX_UNFILTERED_DECODE_CACHE blob URLs and verify LRU eviction cap (= 8).
      for (let i = 0; i < 12; i += 1) {
        const pageImg = {
          src: `blob:baked-${i}`,
          currentSrc: `blob:baked-${i}`,
          naturalWidth: 400,
          naturalHeight: 600,
          getAttribute: (name) => (name === 'src' ? `blob:baked-${i}` : null),
        };
        registerUnfilteredPageSource(pageImg, {
          unfilteredSrc: `blob:orig-${i}`,
          unfilteredBitmap: null,
          naturalWidth: 800,
          naturalHeight: 1200,
          hasBakedOverride: true,
          hasInvert: true,
        });
        warmUnfilteredImage(pageImg);
      }
      assert.equal(
        getUnfilteredDecodeCacheSizeForTests(),
        MAX_UNFILTERED_DECODE_CACHE,
        'offscreen unfiltered decode cache must enforce MAX_UNFILTERED_DECODE_CACHE = 8 LRU bound',
      );

      // 4. Disable -> immediately closes held ImageBitmap, clears WeakMap entry, and empties decode LRU.
      setBubbleMagnifierEnabled(false);
      assert.equal(isBubbleMagnifierEnabled(), false);
      assert.equal(closedBitmaps, 1, 'disabling bubble magnifier must immediately .close() captured ImageBitmap');
      assert.equal(getUnfilteredPageSource(imgNode), null, 'disabling must clear unfiltered WeakMap entry');
      assert.equal(getUnfilteredDecodeCacheSizeForTests(), 0, 'disabling must clear unfilteredDecodeCache');
      assert.deepEqual(events, [true, false]);

      // 5. In-flight createImageBitmap resolving AFTER disable must immediately .close() without registering.
      setBubbleMagnifierEnabled(true);
      capture(true, undefined);
      assert.equal(createdBitmaps, 2);
      setBubbleMagnifierEnabled(false);
      pendingResolve();
      await Promise.resolve();
      assert.equal(closedBitmaps, 2, 'late createImageBitmap resolving after disable must be immediately .close()d');
      assert.equal(getUnfilteredPageSource(imgNode), null);
    } finally {
      unsub();
    }
  } finally {
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    globalThis.Image = originalImage;
    restoreHardware();
    globalThis.createImageBitmap = originalCreateImageBitmap;
  }
});

test('3B-P2-1: stepBubble lazy scan never clears 1A single-click close timer or commits after close/session mismatch', async () => {
  const { findBubbleAt, moveBubbleSelection } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  const extractExportedFn = (name) => {
    const fnStart = magnifierSrc.indexOf(`export function ${name}`);
    assert.ok(fnStart >= 0, `ReaderBubbleMagnifier.tsx must export ${name}`);
    const sigEnd = magnifierSrc.indexOf('): OpenPopup | null {', fnStart);
    assert.ok(sigEnd >= 0, `${name} return signature not found`);
    const braceStart = magnifierSrc.indexOf('{', sigEnd);
    let depth = 0;
    let fnEnd = -1;
    for (let i = braceStart; i < magnifierSrc.length; i += 1) {
      if (magnifierSrc[i] === '{') depth += 1;
      else if (magnifierSrc[i] === '}') {
        depth -= 1;
        if (depth === 0) {
          fnEnd = i + 1;
          break;
        }
      }
    }
    assert.ok(fnEnd > braceStart, `${name} closing brace not found`);
    const rawTs = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
    return typeof moduleApi.stripTypeScriptTypes === 'function' ? moduleApi.stripTypeScriptTypes(rawTs) : rawTs;
  };

  const bubbleCenterJs = extractExportedTsFunction(magnifierSrc, 'bubbleCenterPoint');
  const resolveRefinedJs = extractExportedTsFunction(magnifierSrc, 'resolveRefinedPopupState');
  const resolveLazyStepJs = extractExportedTsFunction(magnifierSrc, 'resolveLazyStepPopupState');
  const resolveLazyStepPopupState = new Function(
    'findBubbleAt',
    'moveBubbleSelection',
    `${bubbleCenterJs}\n${resolveRefinedJs}\n${resolveLazyStepJs}\nreturn resolveLazyStepPopupState;`,
  )(findBubbleAt, moveBubbleSelection);

  const bubbleA = { rect: { x: 400, y: 80, w: 120, h: 90 }, kind: 'white', score: 0.9, textDensity: 0.12 };
  const bubbleB = { rect: { x: 100, y: 120, w: 130, h: 95 }, kind: 'white', score: 0.88, textDensity: 0.11 };
  const token = 'classic-cv@1|page1|800x1200|/pages/1';
  const snapshot = {
    img: {},
    bubbles: [bubbleA],
    index: 0,
    token,
    point: { x: 450, y: 120 },
    localOnly: false,
    openedByHover: false,
    fullPageRefined: false,
  };
  const fullBubbles = [bubbleA, bubbleB];

  // 1. User single-clicked sticker within 220ms after pressing ArrowRight -> pending close timer MUST NOT be cancelled.
  assert.equal(
    resolveLazyStepPopupState(
      {
        isOpen: true,
        stepSessionSeq: 5,
        currentSessionSeq: 5,
        hasPendingSingleClickClose: true,
        latestPopup: snapshot,
        snapshot,
        fullBubbles,
      },
      1,
    ),
    null,
    'pending 1A single-click close timer must block late lazy stepBubble commit',
  );

  // 2. Popup closed before lazy scan resolved -> rejected.
  assert.equal(
    resolveLazyStepPopupState(
      {
        isOpen: false,
        stepSessionSeq: 5,
        currentSessionSeq: 5,
        hasPendingSingleClickClose: false,
        latestPopup: null,
        snapshot,
        fullBubbles,
      },
      1,
    ),
    null,
    'closed popup must reject late lazy stepBubble commit',
  );

  // 3. Popup closed and re-opened on the exact same bubble (session seq advanced) -> rejected.
  assert.equal(
    resolveLazyStepPopupState(
      {
        isOpen: true,
        stepSessionSeq: 5,
        currentSessionSeq: 7,
        hasPendingSingleClickClose: false,
        latestPopup: snapshot,
        snapshot,
        fullBubbles,
      },
      1,
    ),
    null,
    'mismatched session seq must reject late lazy stepBubble commit',
  );

  // 4. Live matching open session with no pending close -> advances to sibling bubble cleanly.
  const stepped = resolveLazyStepPopupState(
    {
      isOpen: true,
      stepSessionSeq: 5,
      currentSessionSeq: 5,
      hasPendingSingleClickClose: false,
      latestPopup: snapshot,
      snapshot,
      fullBubbles,
    },
    1,
  );
  assert.ok(stepped, 'active matching session should step cleanly');
  assert.equal(stepped.index, 1);
  assert.equal(stepped.fullPageRefined, true);
  assert.deepEqual(
    stepped.point,
    { x: bubbleB.rect.x + bubbleB.rect.w * 0.5, y: bubbleB.rect.y + bubbleB.rect.h * 0.5 },
    'Rev441-P1-3: lazy step must reset popup.point to target bubble center',
  );
});

test('3B-P2-2 & 3B-P2-3: Web Stage-1 / Stage-3 / Stage-4 share single-source C++17 via bubble_core.wasm', async () => {
  const wasm = await getWasm();
  const { renderNaturalBubbleSticker, computeNaturalStickerRoi } = await stickerPromise;

  const size = 256;

  // 1. Stage-3 1px shared black line divider: neighbor's very first white pixel (x=128) must be hard-zeroed to 0!
  const sharedLineRgba = createImage(size, size, 248);
  // Left bubble [64..126] x [80..176], shared 1px black line at x=127, right bubble [128..190] x [80..176].
  fillRect(sharedLineRgba, size, size, 63, 79, 129, 2, 15);
  fillRect(sharedLineRgba, size, size, 63, 176, 129, 2, 15);
  fillRect(sharedLineRgba, size, size, 62, 79, 2, 99, 15);
  fillRect(sharedLineRgba, size, size, 191, 79, 2, 99, 15);
  // Strictly 1px black dividing wall at x=127!
  fillRect(sharedLineRgba, size, size, 127, 80, 1, 96, 15);

  const sharedProb = new Float32Array(size * size);
  for (let y = 79; y <= 177; y += 1) {
    for (let x = 62; x <= 192; x += 1) {
      sharedProb[y * size + x] = 0.94;
    }
  }
  const sharedRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: sharedProb,
    guideRgba: sharedLineRgba,
    size,
    isDarkBubble: 0,
    tapX: 96,
    tapY: 128,
  });
  assert.ok(sharedRes && sharedRes.area >= 24, 'left bubble with 1px shared divider must pass Stage-3');
  assert.ok(sharedRes.cleanedSticker[128 * size + 126] > 0.9, 'own eroded white rim (x=126) must be preserved');
  assert.ok(sharedRes.cleanedSticker[128 * size + 127] > 0.9, 'shared 1px black border (x=127) must be preserved');
  assert.equal(
    sharedRes.cleanedSticker[128 * size + 128],
    0,
    '1px neighbor white pixel (x=128) immediately across a 1px black line must be hard-zeroed to 0 (3B-P2-2)',
  );
  assert.equal(sharedRes.cleanedSticker[128 * size + 160], 0, 'neighbor interior must be hard-zeroed');

  // 2. Stage-3 dark / gray-screentone classification on tap-connected component (>=55% luma<142 OR meanLuma<120)
  //    and explicit Stage-4 isDarkBubble skip + light-bubble whiteCore >= 32 && >= 0.28 * fg guard.
  const grayToneRgba = createImage(size, size, 248); // bright background outside bubble
  fillRect(grayToneRgba, size, size, 78, 78, 100, 100, 128); // gray-tone interior: luma=128 < 142 (100% darkRatio >= 55%)
  const grayToneProb = new Float32Array(size * size);
  for (let y = 78; y < 178; y += 1) {
    for (let x = 78; x < 178; x += 1) {
      grayToneProb[y * size + x] = 0.92;
    }
  }
  const grayToneRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: grayToneProb,
    guideRgba: grayToneRgba,
    size,
    isDarkBubble: 2,
    tapX: 128,
    tapY: 128,
  });
  assert.ok(grayToneRes && grayToneRes.area >= 24, 'gray-screentone bubble must pass Stage-3');
  assert.equal(grayToneRes.isDarkBubble, true, 'tap component with >=55% luma<142 must classify as dark bubble');

  // Mean luminance < 120 case (e.g., 50% luma=20 + 50% luma=200 => darkRatio=50% < 55%, but meanLuma=110 < 120).
  const meanDarkRgba = createImage(size, size, 248);
  for (let y = 78; y < 178; y += 1) {
    for (let x = 78; x < 178; x += 1) {
      const v = (x + y) % 2 === 0 ? 20 : 200;
      const p = (y * size + x) * 4;
      meanDarkRgba[p] = v;
      meanDarkRgba[p + 1] = v;
      meanDarkRgba[p + 2] = v;
    }
  }
  const meanDarkRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: grayToneProb,
    guideRgba: meanDarkRgba,
    size,
    isDarkBubble: 2,
    tapX: 128,
    tapY: 128,
  });
  assert.ok(meanDarkRes && meanDarkRes.area >= 24);
  assert.equal(meanDarkRes.isDarkBubble, true, 'tap component with meanLuma < 120 must classify as dark bubble');

  // Stage-4 explicit isDarkBubble skip & 28% white-core protection via WASM ma_unet_refine_alpha_dual.
  const sw = 80;
  const sh = 80;
  const darkAlpha = new Uint8Array(sw * sh);
  const darkGuide = new Float32Array(sw * sh);
  darkGuide.fill(0.1);
  for (let y = 10; y < 70; y += 1) {
    for (let x = 10; x < 70; x += 1) {
      darkAlpha[y * sw + x] = 255;
      // Add a small bright text cluster (40 pixels >= 32, but 40/3600 = 1.1% < 28%).
      if (x >= 35 && x < 43 && y >= 35 && y < 40) {
        darkGuide[y * sw + x] = 0.95;
      }
    }
  }
  const darkAlphaSkip = wasm.refineAlphaStage4Dual(darkGuide, null, null, darkAlpha, sw, sh, true);
  assert.deepEqual(darkAlphaSkip, darkAlpha, 'explicit isDarkBubble=true must skip Stage-4 shaving completely');
  // Even with isDarkBubble=false, whiteCore (40) < 0.28 * fg (3600) must protect dark fill from shaving.
  const darkAlphaProtected = wasm.refineAlphaStage4Dual(darkGuide, null, null, darkAlpha, sw, sh, false);
  assert.deepEqual(darkAlphaProtected, darkAlpha, 'whiteCore < 0.28 * fg guard must protect predominantly dark bubbles');

  // 3. Stage-3 fine halftone screentone thought bubble fallback vs strict no-seed rejection.
  const halftoneRgba = createImage(size, size, 248);
  for (let y = 78; y < 178; y += 1) {
    for (let x = 78; x < 178; x += 1) {
      const v = x % 2 === 0 ? 115 : 240;
      const p = (y * size + x) * 4;
      halftoneRgba[p] = v;
      halftoneRgba[p + 1] = v;
      halftoneRgba[p + 2] = v;
    }
  }
  // High-confidence (>= 0.72) & area >= 320 -> gracefully degrades to tap-connected component and succeeds.
  const halftoneHighProb = new Float32Array(size * size);
  for (let y = 78; y < 178; y += 1) {
    for (let x = 78; x < 178; x += 1) halftoneHighProb[y * size + x] = 0.86;
  }
  const halftoneOk = wasm.extractTightBubbleBoundsClipped({
    probSticker: halftoneHighProb,
    guideRgba: halftoneRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 128,
  });
  assert.ok(halftoneOk && halftoneOk.area >= 24, 'fine halftone thought bubble with area>=320 && meanProb>=0.72 must degrade safely');

  // Low-confidence (< 0.72) with cavityArea < 16 -> strictly rejected (never blindly falls back to raw mask!).
  const halftoneWeakProb = new Float32Array(size * size);
  for (let y = 78; y < 178; y += 1) {
    for (let x = 78; x < 178; x += 1) halftoneWeakProb[y * size + x] = 0.66;
  }
  const halftoneWeak = wasm.extractTightBubbleBoundsClipped({
    probSticker: halftoneWeakProb,
    guideRgba: halftoneRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 128,
  });
  assert.equal(halftoneWeak, null, 'weak no-cavity mask (meanProb < 0.72) must be rejected');
  const roiHalftone = computeNaturalStickerRoi({ x: 78, y: 78, w: 100, h: 100 }, size, size, { x: 128, y: 128 });
  assert.equal(
    renderNaturalBubbleSticker(
      {
        modelRgba: halftoneRgba,
        hdRgba: halftoneRgba,
        hdPixelWidth: size,
        hdPixelHeight: size,
        roi: roiHalftone,
        bubbleKind: 'white',
        cachedProbSticker: halftoneWeakProb,
        cachedGridSize: 256,
        cachedUsedNeural: true,
        shadowEnabled: false,
      },
      wasm,
    ),
    null,
    'weak no-seed rejection must return null',
  );

  // 4. Stage-1 single-source WASM: bright white enclosed bubble with 1 centered detached stroke (ー / small 2x2)
  //    passes even with allowSilent=false, while border-attached stroke or gray oval is rejected.
  const singleDashRgba = createImage(400, 320, 248);
  ellipse(singleDashRgba, 400, 320, 200, 160, 72, 58, 12, 5);
  fillRect(singleDashRgba, 400, 320, 194, 159, 12, 2, 12);
  const singleDashBubbles = wasmDetectBubbles(
    wasm,
    { width: 400, height: 320, rgba: singleDashRgba },
    { allowSilent: false, readingDirection: 'rtl' },
  );
  assert.equal(singleDashBubbles.length, 1, 'bright white enclosed bubble with 1 centered detached ー (h=2) must be detected');
  assert.equal(singleDashBubbles[0].kind, 'white');

  // Same single dash inside a dim gray oval (paper=180 < 195) must be rejected when allowSilent=false.
  const graySingleDash = createImage(400, 320, 248);
  ellipse(graySingleDash, 400, 320, 200, 160, 72, 58, 180, 0);
  ellipse(graySingleDash, 400, 320, 200, 160, 72, 58, 12, 5);
  fillRect(graySingleDash, 400, 320, 194, 159, 12, 2, 12);
  assert.deepEqual(
    wasmDetectBubbles(wasm, { width: 400, height: 320, rgba: graySingleDash }, { allowSilent: false }),
    [],
    'gray oval with single stroke (rawNonInkMean < 195) must be rejected',
  );

  // Low-scale small 2x2 stroke (area=4, h=2) centered inside bright white enclosed bubble.
  const smallStrokeRgba = createImage(400, 320, 248);
  ellipse(smallStrokeRgba, 400, 320, 200, 160, 60, 50, 12, 5);
  fillRect(smallStrokeRgba, 400, 320, 199, 159, 2, 2, 12);
  const smallStrokeBubbles = wasmDetectBubbles(
    wasm,
    { width: 400, height: 320, rgba: smallStrokeRgba },
    { allowSilent: false },
  );
  assert.equal(smallStrokeBubbles.length, 1, 'bright white enclosed bubble with 2x2 (area=4, h=2) centered stroke must be detected');

  // 5. Stage-1 dark bubble 10% inset checks ENTIRE bright-hole bbox (1:1 C++17).
  const edgeHoleDarkRgba = createImage(400, 320, 245);
  ellipse(edgeHoleDarkRgba, 400, 320, 200, 160, 90, 65, 12);
  fillRect(edgeHoleDarkRgba, 400, 320, 123, 130, 20, 12, 245);
  fillRect(edgeHoleDarkRgba, 400, 320, 123, 152, 20, 12, 245);
  fillRect(edgeHoleDarkRgba, 400, 320, 123, 174, 20, 12, 245);
  assert.deepEqual(
    wasmDetectBubbles(wasm, { width: 400, height: 320, rgba: edgeHoleDarkRgba }),
    [],
    'dark bubble whose bright holes extend past the 10% bbox inset must be rejected (1:1 with C++17)',
  );

  const insetHoleDarkRgba = createImage(400, 320, 245);
  ellipse(insetHoleDarkRgba, 400, 320, 200, 160, 90, 65, 12);
  fillRect(insetHoleDarkRgba, 400, 320, 142, 130, 20, 12, 245);
  fillRect(insetHoleDarkRgba, 400, 320, 142, 152, 20, 12, 245);
  fillRect(insetHoleDarkRgba, 400, 320, 142, 174, 20, 12, 245);
  const insetDarkBubbles = wasmDetectBubbles(wasm, { width: 400, height: 320, rgba: insetHoleDarkRgba });
  assert.equal(insetDarkBubbles.length, 1);
  assert.equal(insetDarkBubbles[0].kind, 'dark');
});

test('3B-P2-5: anisotropic display/original coordinate scaling, real unfiltered channel hit, and non-tautological contour-adjacent halo check', async () => {
  const wasm = await getWasm();
  const {
    scaleRectBetweenSpaces,
    registerUnfilteredPageSource,
    clearUnfilteredPageSource,
    detectClickCandidateSync,
    detectForImage,
    detectLocalForImage,
    renderNaturalStickerForImage,
    clearBubbleDetectionCache,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  // 1. Direct anisotropic bidirectional coordinate mapping unit test (`toOrigX !== toOrigY`).
  const dispRectIn = { x: 100, y: 80, w: 200, h: 150 };
  const toOrigX = 2.0; // 800 / 400
  const toOrigY = 1.5; // 480 / 320
  const origRectMapped = scaleRectBetweenSpaces(dispRectIn, toOrigX, toOrigY);
  assert.deepEqual(origRectMapped, { x: 200, y: 120, w: 400, h: 225 });
  const roundTripDisp = scaleRectBetweenSpaces(origRectMapped, 1 / toOrigX, 1 / toOrigY);
  assert.ok(Math.abs(roundTripDisp.x - dispRectIn.x) < 1e-6);
  assert.ok(Math.abs(roundTripDisp.y - dispRectIn.y) < 1e-6);
  assert.ok(Math.abs(roundTripDisp.w - dispRectIn.w) < 1e-6);
  assert.ok(Math.abs(roundTripDisp.h - dispRectIn.h) < 1e-6);

  // 2. End-to-end BubbleDetectionService test with DIFFERENT pixel content in baked display <img> (400x320)
  //    vs unfiltered original ImageBitmap (800x480, anisotropic 2.0x width x 1.5x height):
  //    - Baked display <img> is solid purple poison (180, 30, 190) with ZERO bubbles.
  //    - Unfiltered original ImageBitmap has a real white/warm-cream (250, 240, 200) speech bubble at
  //      orig (200, 120, 400, 225) [center (400, 232.5)] -> display (100, 80, 200, 150) [center (200, 155)].
  const origW = 800;
  const origH = 480;
  const origRgba = new Uint8ClampedArray(origW * origH * 4);
  for (let i = 0; i < origW * origH; i += 1) {
    origRgba[i * 4] = 170;
    origRgba[i * 4 + 1] = 170;
    origRgba[i * 4 + 2] = 170;
    origRgba[i * 4 + 3] = 255;
  }
  // Fill bubble interior with distinctive warm cream (250, 240, 200), black outline (10, 10, 10), dark text.
  for (let y = 0; y < origH; y += 1) {
    for (let x = 0; x < origW; x += 1) {
      const outer = ((x - 400) / 190) ** 2 + ((y - 232) / 108) ** 2;
      const inner = ((x - 400) / 178) ** 2 + ((y - 232) / 96) ** 2;
      const p = (y * origW + x) * 4;
      if (outer <= 1 && inner >= 1) {
        origRgba[p] = 10;
        origRgba[p + 1] = 10;
        origRgba[p + 2] = 10;
      } else if (inner < 1) {
        origRgba[p] = 250;
        origRgba[p + 1] = 240;
        origRgba[p + 2] = 200;
      }
    }
  }
  drawText(origRgba, origW, origH, 400, 232, 5, 3, 10);

  const dispW = 400;
  const dispH = 320;
  const bakedPoisonRgba = new Uint8ClampedArray(dispW * dispH * 4);
  for (let i = 0; i < dispW * dispH; i += 1) {
    bakedPoisonRgba[i * 4] = 180;
    bakedPoisonRgba[i * 4 + 1] = 30;
    bakedPoisonRgba[i * 4 + 2] = 190;
    bakedPoisonRgba[i * 4 + 3] = 255;
  }

  const origBitmap = {
    label: 'unfiltered-orig-bitmap',
    width: origW,
    height: origH,
    __rgba: origRgba,
    close() {},
  };
  const bakedImg = {
    label: 'baked-display-img',
    complete: true,
    naturalWidth: dispW,
    naturalHeight: dispH,
    src: 'blob:baked-override-aniso',
    currentSrc: 'blob:baked-override-aniso',
    dataset: { readerPageSrc: '/pages/aniso-1', readerHasInvert: 'true' },
    getAttribute: (name) => (name === 'src' ? 'blob:baked-override-aniso' : null),
    getBoundingClientRect: () => ({ left: 0, top: 0, width: dispW, height: dispH, right: dispW, bottom: dispH }),
    __rgba: bakedPoisonRgba,
  };

  const drawnSources = [];
  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const restoreHardware = installMockHardwareGlobals();

  // Pixel-accurate mock 2D canvas sampler so drawImage reads real pixels from whichever source object was passed!
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      const state = { width: 0, height: 0, buf: null };
      const canvas = {
        get width() {
          return state.width;
        },
        set width(v) {
          state.width = v;
          state.buf = state.width > 0 && state.height > 0 ? new Uint8ClampedArray(state.width * state.height * 4) : null;
        },
        get height() {
          return state.height;
        },
        set height(v) {
          state.height = v;
          state.buf = state.width > 0 && state.height > 0 ? new Uint8ClampedArray(state.width * state.height * 4) : null;
        },
        getContext() {
          return {
            fillStyle: '#ffffff',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect(x, y, w, h) {
              if (!state.buf) return;
              const v = this.fillStyle === '#ffffff' ? 255 : 0;
              for (let yy = Math.max(0, y); yy < Math.min(state.height, y + h); yy += 1) {
                for (let xx = Math.max(0, x); xx < Math.min(state.width, x + w); xx += 1) {
                  const p = (yy * state.width + xx) * 4;
                  state.buf[p] = v;
                  state.buf[p + 1] = v;
                  state.buf[p + 2] = v;
                  state.buf[p + 3] = 255;
                }
              }
            },
            drawImage(srcObj, sx, sy, sw, sh, dx, dy, dw, dh) {
              drawnSources.push(srcObj.label);
              const srcRgba = srcObj.__rgba;
              const srcW = srcObj.naturalWidth ?? srcObj.width;
              const srcH = srcObj.naturalHeight ?? srcObj.height;
              if (!srcRgba || !state.buf) return;
              const dx0 = Math.max(0, Math.floor(dx));
              const dy0 = Math.max(0, Math.floor(dy));
              const dx1 = Math.min(state.width, Math.ceil(dx + dw));
              const dy1 = Math.min(state.height, Math.ceil(dy + dh));
              for (let y = dy0; y < dy1; y += 1) {
                const srcY = Math.max(0, Math.min(srcH - 1, Math.floor(sy + ((y - dy + 0.5) / Math.max(1e-6, dh)) * sh)));
                for (let x = dx0; x < dx1; x += 1) {
                  const srcX = Math.max(0, Math.min(srcW - 1, Math.floor(sx + ((x - dx + 0.5) / Math.max(1e-6, dw)) * sw)));
                  const sp = (srcY * srcW + srcX) * 4;
                  const dp = (y * state.width + x) * 4;
                  state.buf[dp] = srcRgba[sp];
                  state.buf[dp + 1] = srcRgba[sp + 1];
                  state.buf[dp + 2] = srcRgba[sp + 2];
                  state.buf[dp + 3] = srcRgba[sp + 3];
                }
              }
            },
            getImageData(_x, _y, w, h) {
              return { data: state.buf ? new Uint8ClampedArray(state.buf) : new Uint8ClampedArray(w * h * 4) };
            },
          };
        },
      };
      return canvas;
    },
  };
  globalThis.window = {
    innerWidth: 1200,
    innerHeight: 800,
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;
  // Make Worker constructor fail so BubbleDetectionService exercises main-thread WASM fallback on the exact sampled pixels!
  globalThis.Worker = class FailingWorker {
    constructor() {
      throw new Error('simulated worker unavailable');
    }
  };
  setMainThreadWasmForTests(wasm);
  resetBubbleSessionCircuitBreakerForTests();

  // Non-tautological contour-adjacent exterior halo measurer:
  // BFS outward from opaque foreground (`alpha >= 128`) across the entire sticker canvas and
  // inspect exterior ring `d in [4, 10]` (strictly outside the 1~3px Guided Filter AA edge and
  // inside the sticker region around the contour, NOT the tautological outermost 2px padding).
  const measureExteriorContourHalo = (rgba, w, h) => {
    const n = w * h;
    const dist = new Int16Array(n);
    dist.fill(-1);
    const queue = new Int32Array(n);
    let head = 0;
    let tail = 0;
    let fgPixels = 0;
    for (let i = 0; i < n; i += 1) {
      if (rgba[i * 4 + 3] >= 128) {
        dist[i] = 0;
        queue[tail++] = i;
        fgPixels += 1;
      }
    }
    while (head < tail) {
      const idx = queue[head++];
      const nextD = dist[idx] + 1;
      if (nextD > 10) continue;
      const x = idx % w;
      const y = (idx - x) / w;
      if (x > 0 && dist[idx - 1] < 0) {
        dist[idx - 1] = nextD;
        queue[tail++] = idx - 1;
      }
      if (x + 1 < w && dist[idx + 1] < 0) {
        dist[idx + 1] = nextD;
        queue[tail++] = idx + 1;
      }
      if (y > 0 && dist[idx - w] < 0) {
        dist[idx - w] = nextD;
        queue[tail++] = idx - w;
      }
      if (y + 1 < h && dist[idx + w] < 0) {
        dist[idx + w] = nextD;
        queue[tail++] = idx + w;
      }
    }
    let bandCount = 0;
    let haloAlphaPixels = 0;
    let pureShadowPixels = 0;
    for (let i = 0; i < n; i += 1) {
      const d = dist[i];
      const a = rgba[i * 4 + 3];
      if (d >= 2 && d <= 10 && a > 0 && rgba[i * 4] === 0 && rgba[i * 4 + 1] === 0 && rgba[i * 4 + 2] === 0) {
        pureShadowPixels += 1;
      }
      if (d >= 5 && d <= 10) {
        bandCount += 1;
        if (a > 0) haloAlphaPixels += 1;
      }
    }
    return { fgPixels, bandCount, haloAlphaPixels, pureShadowPixels };
  };

  try {
    clearBubbleDetectionCache();
    registerUnfilteredPageSource(bakedImg, {
      unfilteredSrc: 'blob:unfiltered-orig-aniso',
      unfilteredBitmap: origBitmap,
      naturalWidth: origW,
      naturalHeight: origH,
      hasBakedOverride: true,
      hasInvert: true,
    });

    // 2a. Synchronous click hit-test hits unfiltered original and maps rect back to 400x320 display space.
    const syncHit = detectClickCandidateSync(bakedImg, 200, 155, 'rtl');
    assert.ok(syncHit && syncHit.bubbles.length >= 1, 'sync hit-test must find bubble via unfiltered original');
    const syncRect = syncHit.bubbles[syncHit.index].rect;
    assert.ok(
      iou(syncRect, { x: 105, y: 83, w: 190, h: 144 }) > 0.72,
      `sync rect must map back to 400x320 display space, got ${JSON.stringify(syncRect)}`,
    );

    // 2b. Full-page & local detection also map accurately back to 400x320 display space.
    const fullBubbles = await detectForImage(bakedImg, { priority: 'high', longSide: 1000 });
    assert.equal(fullBubbles.length, 1);
    assert.ok(
      iou(fullBubbles[0].rect, { x: 105, y: 83, w: 190, h: 144 }) > 0.72,
      `full-page rect must map back to display space, got ${JSON.stringify(fullBubbles[0].rect)}`,
    );

    const localBubble = await detectLocalForImage(bakedImg, 200, 155, { priority: 'high' });
    assert.ok(localBubble);
    assert.ok(
      iou(localBubble.rect, { x: 105, y: 83, w: 190, h: 144 }) > 0.72,
      `local rect must map back to display space, got ${JSON.stringify(localBubble.rect)}`,
    );

    // 2c. Natural sticker cutout hits unfiltered original, maps tightNaturalRect back to 400x320 display space,
    //     and renders foreground pixels from unfiltered warm-cream (250,240,200) + Levels + Invert!
    const sticker = await renderNaturalStickerForImage(bakedImg, {
      bubbleRect: fullBubbles[0].rect,
      tapPoint: { x: 200, y: 155 },
      bubbleKind: 'white',
      targetPixelScale: 1.0,
      colorFilter: {
        invert: true,
        mangaFilter: { level: { enabled: true, black: 6, white: 94, center: 50, minimum: 0, maximum: 100 } },
      },
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.ok(sticker, 'sticker must render via unfiltered original channel');

    // Verify drawImage NEVER touched baked display pixels!
    assert.ok(drawnSources.length > 0);
    assert.equal(
      drawnSources.includes('baked-display-img'),
      false,
      `Rev44-P1-2 must NEVER read baked display pixels when unfiltered original is registered, saw ${drawnSources}`,
    );

    // Verify tightNaturalRect is mapped back to 400x320 display space (NOT 800x480 original space!).
    assert.ok(
      sticker.tightNaturalRect.x < 160 &&
        sticker.tightNaturalRect.x + sticker.tightNaturalRect.w <= dispW + 1 &&
        sticker.tightNaturalRect.y < 130 &&
        sticker.tightNaturalRect.y + sticker.tightNaturalRect.h <= dispH + 1,
      `tightNaturalRect must be in 400x320 display space, got ${JSON.stringify(sticker.tightNaturalRect)}`,
    );
    assert.ok(
      iou(sticker.tightNaturalRect, { x: 105, y: 83, w: 190, h: 144 }) > 0.65,
      `tightNaturalRect anisotropic IoU too low: ${JSON.stringify(sticker.tightNaturalRect)}`,
    );

    // Verify foreground pixels truly originated from unfiltered warm-cream (250,240,200) after Levels+Invert:
    // inverted cream -> dark blue-tinted (r < 20, b > r + 15), black ink -> bright (> 220), zero baked purple/green!
    const px = new Uint8ClampedArray(sticker.rgbaBuffer);
    let invertedCreamPixels = 0;
    let brightInkPixels = 0;
    let bakedPoisonPixels = 0;
    for (let i = 0; i < sticker.width * sticker.height; i += 1) {
      const r = px[i * 4];
      const g = px[i * 4 + 1];
      const b = px[i * 4 + 2];
      const a = px[i * 4 + 3];
      if (a < 220) continue;
      if (r < 25 && g < 35 && b > r + 15) invertedCreamPixels += 1;
      if (r > 220 && g > 220 && b > 220) brightInkPixels += 1;
      if ((r > 150 && g < 60 && b > 160) || (r < 100 && g > 190 && b < 100)) bakedPoisonPixels += 1;
    }
    assert.ok(
      invertedCreamPixels > 500,
      `foreground paper must come from unfiltered warm-cream + Levels + Invert, got ${invertedCreamPixels}`,
    );
    assert.ok(brightInkPixels > 100, `foreground ink must invert to bright, got ${brightInkPixels}`);
    assert.equal(bakedPoisonPixels, 0, 'sticker foreground must never contain baked display pixels');

    // 3. Non-tautological contour-adjacent exterior halo verification (`d in [4, 10]` outside foreground).
    const invertedHalo = measureExteriorContourHalo(px, sticker.width, sticker.height);
    assert.ok(invertedHalo.fgPixels > 500 && invertedHalo.bandCount > 100, JSON.stringify(invertedHalo));
    assert.equal(
      invertedHalo.pureShadowPixels,
      0,
      `inverted sticker must have ZERO contour-adjacent shadow pixels in d=[2..10], got ${JSON.stringify(invertedHalo)}`,
    );
    assert.equal(
      invertedHalo.haloAlphaPixels,
      0,
      `inverted sticker must have ZERO contour-adjacent exterior halo pixels in d=[5..10], got ${JSON.stringify(invertedHalo)}`,
    );

    // Sanity check proving `measureExteriorContourHalo` is genuinely discriminating (non-tautological):
    // rendering the exact same bubble WITH shadowEnabled=true MUST report > 100 exterior shadow pixels in d=[3..8].
    const imgBase = bubbleImage();
    const roiBase = computeNaturalStickerRoi({ x: 100, y: 85, w: 200, h: 150 }, imgBase.width, imgBase.height, {
      x: 200,
      y: 160,
    });
    const modelBase = new Uint8ClampedArray(256 * 256 * 4);
    modelBase.fill(255);
    for (let y = 0; y < 256; y += 1) {
      for (let x = 0; x < 256; x += 1) {
        const sx = Math.floor(roiBase.roiX + (x / 256) * roiBase.roiSpan);
        const sy = Math.floor(roiBase.roiY + (y / 256) * roiBase.roiSpan);
        if (sx >= 0 && sy >= 0 && sx < imgBase.width && sy < imgBase.height) {
          const sp = (sy * imgBase.width + sx) * 4;
          const dp = (y * 256 + x) * 4;
          modelBase[dp] = imgBase.rgba[sp];
          modelBase[dp + 1] = imgBase.rgba[sp + 1];
          modelBase[dp + 2] = imgBase.rgba[sp + 2];
          modelBase[dp + 3] = 255;
        }
      }
    }
    const hdBase = cropImage(imgBase, { sx: roiBase.hdX, sy: roiBase.hdY, sw: roiBase.hdW, sh: roiBase.hdH });
    const shadowed = renderNaturalBubbleSticker(
      {
        modelRgba: modelBase,
        hdRgba: hdBase.rgba,
        hdPixelWidth: hdBase.width,
        hdPixelHeight: hdBase.height,
        roi: roiBase,
        bubbleKind: 'white',
        shadowEnabled: true,
      },
      wasm,
    );
    assert.ok(shadowed);
    const shadowedHalo = measureExteriorContourHalo(
      new Uint8ClampedArray(shadowed.rgbaBuffer),
      shadowed.width,
      shadowed.height,
    );
    assert.ok(
      shadowedHalo.haloAlphaPixels > 500 && shadowedHalo.pureShadowPixels > 500,
      `contour-adjacent halo checker must detect active shadows (non-tautological), got ${JSON.stringify(shadowedHalo)}`,
    );
  } finally {
    clearUnfilteredPageSource(bakedImg);
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
  }
});

test('v4.4.1 Stage-1 border 4-in-1: left bleed bubble, x=0 1px frame, FastROI clipped narrow bubble, and >22% local / <12% page bubble', async () => {
  const wasm = await getWasm();
  const { computeReferencePageMetrics } = await servicePromise;

  // 1a. Left page-edge open bleed bubble (touches x=0 with no left outline, closed black top/right/bottom).
  {
    const w = 600;
    const h = 800;
    const rgba = createImage(w, h, 180);
    fillRect(rgba, w, h, 0, 220, 150, 160, 250);
    fillRect(rgba, w, h, 0, 215, 155, 6, 12);
    fillRect(rgba, w, h, 0, 380, 155, 6, 12);
    fillRect(rgba, w, h, 150, 215, 6, 171, 12);
    drawText(rgba, w, h, 78, 300, 4, 3, 12);

    const bubbles = wasmDetectBubbles(wasm, { width: w, height: h, rgba }, { readingDirection: 'rtl' });
    assert.equal(bubbles.length, 1, `left bleed bubble must be detected, got ${JSON.stringify(bubbles)}`);
    assert.equal(bubbles[0].kind, 'white');
    assert.equal(bubbles[0].rect.x, 0, 'bleed bubble rect must reach physical left edge x=0');
    assert.ok(bubbles[0].rect.w >= 130 && bubbles[0].rect.h >= 140, JSON.stringify(bubbles[0].rect));
  }

  // 1b. x=0 strictly 1px black frame against pure white paper (replicate-border erode must preserve x=0 barrier).
  {
    const w = 600;
    const h = 800;
    const rgba = createImage(w, h, 248);
    fillRect(rgba, w, h, 0, 240, 1, 140, 10);
    fillRect(rgba, w, h, 0, 236, 160, 5, 10);
    fillRect(rgba, w, h, 0, 379, 160, 5, 10);
    fillRect(rgba, w, h, 156, 236, 5, 148, 10);
    drawText(rgba, w, h, 80, 310, 4, 3, 10);

    const bubbles = wasmDetectBubbles(wasm, { width: w, height: h, rgba }, { readingDirection: 'rtl' });
    assert.equal(bubbles.length, 1, `x=0 1px-framed bubble must survive replicate-border erode, got ${JSON.stringify(bubbles)}`);
    assert.ok(bubbles[0].rect.x <= 4 && bubbles[0].rect.w <= 170, `must not leak into page margin: ${JSON.stringify(bubbles[0].rect)}`);
  }

  // 1c. FastROI locally bisected tall/narrow bubble (clipped at bottom of 480x480 ROI, non-physical bottom edge).
  {
    const fullW = 800;
    const fullH = 1200;
    const fullRgba = createImage(fullW, fullH, 175);
    fillRect(fullRgba, fullW, fullH, 300, 220, 120, 420, 250);
    outlineRect(fullRgba, fullW, fullH, 295, 215, 130, 430, 5, 10);
    drawText(fullRgba, fullW, fullH, 360, 345, 3, 4, 10);

    const ref = computeReferencePageMetrics(120, 0, 480, 480, 480, 480, fullW, fullH);
    assert.equal(ref.physicalEdgeMask, 4, 'ROI touches top physical border only');
    assert.equal(ref.referencePageArea, fullW * fullH);

    const bubbles = wasmDetectBubbles(
      wasm,
      { width: fullW, height: fullH, rgba: fullRgba },
      { readingDirection: 'rtl', roiX: 120, roiY: 0, roiW: 480, roiH: 480 },
    );
    assert.equal(bubbles.length, 1, `FastROI clipped narrow bubble must be admitted, got ${JSON.stringify(bubbles)}`);
    assert.ok(bubbles[0].rect.y + bubbles[0].rect.h >= 475, `expected clipped bottom touch: ${JSON.stringify(bubbles[0].rect)}`);
  }

  // 1d. Medium-large bubble >22% of local ROI area & near ROI border, yet <12% of full page area.
  {
    const fullW = 800;
    const fullH = 1200;
    const roiX = 160;
    const roiY = 360;
    const roiW = 480;
    const roiH = 480;
    const fullRgba = createImage(fullW, fullH, 175);
    fillRect(fullRgba, fullW, fullH, roiX + 16, roiY + 16, 260, 240, 250);
    outlineRect(fullRgba, fullW, fullH, roiX + 11, roiY + 11, 270, 250, 5, 10);
    drawText(fullRgba, fullW, fullH, roiX + 146, roiY + 136, 5, 4, 10);

    // Without full-page context (cropped standalone 480x480), nearEdge && areaFraction > 0.18 rejects it.
    const croppedOnly = cropImage({ width: fullW, height: fullH, rgba: fullRgba }, { sx: roiX, sy: roiY, sw: roiW, sh: roiH });
    assert.deepEqual(
      wasmDetectBubbles(wasm, croppedOnly),
      [],
      'without full-page context, >22% ROI near-edge bubble would be dropped',
    );

    const ref = computeReferencePageMetrics(roiX, roiY, roiW, roiH, roiW, roiH, fullW, fullH);
    assert.equal(ref.physicalEdgeMask, 0, 'interior ROI touches zero physical page edges');
    assert.equal(ref.referencePageArea, fullW * fullH);
    const bubbles = wasmDetectBubbles(
      wasm,
      { width: fullW, height: fullH, rgba: fullRgba },
      { roiX, roiY, roiW, roiH },
    );
    assert.equal(bubbles.length, 1, `medium-large bubble (<12% full page) must pass with full-page ROI context: ${JSON.stringify(bubbles)}`);
    const localFraction = (bubbles[0].rect.w * bubbles[0].rect.h) / (roiW * roiH);
    const pageFraction = (bubbles[0].rect.w * bubbles[0].rect.h) / ref.referencePageArea;
    assert.ok(localFraction > 0.22, `expected >22% ROI fraction, got ${localFraction}`);
    assert.ok(pageFraction < 0.12, `expected <12% full-page fraction, got ${pageFraction}`);
  }
});

test('v4.4.1 webtoon 800x12000 referencePageArea cap protects small bubbles from min-area rejection', async () => {
  const wasm = await getWasm();
  const { computeReferencePageMetrics } = await servicePromise;

  const fullW = 800;
  const fullH = 12000;
  const roiW = 800;
  const roiH = 960;

  // Verify webtoon reference height caps at effFullW * 2 = 1600 (NOT 12000) in both 1:1 and scaled work coordinates.
  const ref1x = computeReferencePageMetrics(0, 4800, roiW, roiH, roiW, roiH, fullW, fullH);
  assert.equal(ref1x.referencePageArea, 800 * 1600, '800x12000 webtoon referencePageArea must cap at 800*(800*2)');
  assert.equal(ref1x.physicalEdgeMask, 3, 'middle webtoon band touches left+right physical edges only');

  const refScaled = computeReferencePageMetrics(0, 4800, roiW, roiH, 640, 768, fullW, fullH);
  assert.equal(refScaled.referencePageArea, 640 * 1280, 'scaled work canvas must scale referencePageArea by scaleWorkX*scaleWorkY');

  // Tall webtoon strip (800 x 3200, aspect = 4.0 > 2.0): C++ caps fullRefWorkArea at w * 2w so small 74x34 bubble survives!
  const stripH = 2400;
  const rgba = createImage(roiW, stripH, 180);
  fillRect(rgba, roiW, stripH, 360, 1180, 74, 34, 10);
  fillRect(rgba, roiW, stripH, 364, 1184, 66, 26, 250);
  fillRect(rgba, roiW, stripH, 374, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 388, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 402, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 416, 1190, 6, 14, 10);

  const detected = wasmDetectBubbles(
    wasm,
    { width: roiW, height: stripH, rgba },
    { enableBanding: false, roiX: 0, roiY: 720, roiW, roiH, maxWorkingSide: 1200 },
  );
  assert.equal(detected.length, 1, `capped webtoon referencePageArea must keep small bubble alive, got ${JSON.stringify(detected)}`);
});

test('v4.4.1 pure-white L-shaped page margins and bottom-edge page numbers produce 0 false positives', async () => {
  const wasm = await getWasm();

  const w = 600;
  const h = 800;
  const rgba = createImage(w, h, 250);

  fillRect(rgba, w, h, 44, 50, 512, 680, 130);
  outlineRect(rgba, w, h, 44, 50, 512, 680, 5, 10);
  fillRect(rgba, w, h, 220, 0, 5, 50, 10);
  fillRect(rgba, w, h, 0, 260, 44, 5, 10);
  fillRect(rgba, w, h, 286, 756, 6, 16, 10);
  fillRect(rgba, w, h, 298, 756, 10, 16, 10);
  fillRect(rgba, w, h, 314, 756, 8, 16, 10);
  fillRect(rgba, w, h, 14, 18, 6, 12, 10);
  fillRect(rgba, w, h, 26, 18, 6, 12, 10);

  const bubbles = wasmDetectBubbles(wasm, { width: w, height: h, rgba }, { readingDirection: 'rtl' });
  assert.deepEqual(bubbles, [], `page margins and bottom page numbers must yield 0 bubbles, got ${JSON.stringify(bubbles)}`);
});

test('v4.4.1 toWorkerDetectorOptions explicitly forwards referencePageArea & physicalEdgeMask and Worker tasks receive them', async () => {
  const {
    toWorkerDetectorOptions,
    detectForImage,
    detectLocalForImage,
    clearBubbleDetectionCache,
  } = await servicePromise;

  const forwarded = toWorkerDetectorOptions({
    scoreThreshold: 0.35,
    allowSilent: false,
    maxCandidates: 24,
    minDim: 16,
    referencePageArea: 960000,
    physicalEdgeMask: 5,
    priority: 'high',
    longSide: 1280,
  });
  assert.equal(forwarded.referencePageArea, 960000);
  assert.equal(forwarded.physicalEdgeMask, 5);
  assert.equal(forwarded.allowSilent, false);
  assert.equal('priority' in forwarded, false, 'request-only fields must not leak into worker options');

  const overridden = toWorkerDetectorOptions(
    { referencePageArea: 100, physicalEdgeMask: 1 },
    { referencePageArea: 200, physicalEdgeMask: 15 },
  );
  assert.equal(overridden.referencePageArea, 200);
  assert.equal(overridden.physicalEdgeMask, 15);

  // Verify detectBand (via detectForImage) and detectLocalForImage post referencePageArea & physicalEdgeMask to Worker.
  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const restoreHardware = installMockHardwareGlobals();
  const postedMessages = [];

  class InspectWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (msg && (msg.type === 'initWasm' || msg.type === 'initModel' || msg.type === 'releaseArena')) {
        return;
      }
      postedMessages.push(msg);
      queueMicrotask(() => {
        this.onmessage?.({ data: { id: msg.id, bubbles: [] } });
      });
    }
    terminate() {}
  }

  globalThis.Worker = InspectWorker;
  globalThis.document = {
    createElement() {
      return {
        width: 0,
        height: 0,
        getContext() {
          return {
            fillStyle: '',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect() {},
            drawImage() {},
            getImageData(_x, _y, w, h) {
              return { data: new Uint8ClampedArray(w * h * 4) };
            },
          };
        },
      };
    },
  };
  globalThis.window = {
    innerWidth: 1200,
    innerHeight: 800,
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;

  try {
    clearBubbleDetectionCache();
    const tallImg = {
      complete: true,
      naturalWidth: 800,
      naturalHeight: 4000,
      src: 'blob:tall-webtoon',
      currentSrc: 'blob:tall-webtoon',
      dataset: { readerPageSrc: '/pages/tall' },
      getAttribute: (name) => (name === 'src' ? 'blob:tall-webtoon' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 4000 }),
    };

    await detectForImage(tallImg, { priority: 'high', longSide: 2048 });
    assert.ok(postedMessages.length >= 2, 'tall page must post multiple band tasks');
    assert.equal(postedMessages[0].options.physicalEdgeMask, 7, 'top webtoon band touches L+R+T (7)');
    assert.ok(
      Number.isFinite(postedMessages[0].options.referencePageArea) &&
        postedMessages[0].options.referencePageArea > 0,
      'band task must include referencePageArea',
    );
    const lastBandMsg = postedMessages[postedMessages.length - 1];
    assert.equal(lastBandMsg.options.physicalEdgeMask, 11, 'bottom webtoon band touches L+R+B (11)');

    const beforeLocal = postedMessages.length;
    await detectLocalForImage(tallImg, 400, 2000, { priority: 'high' });
    assert.equal(postedMessages.length, beforeLocal + 1);
    const localMsg = postedMessages[beforeLocal];
    assert.equal(localMsg.options.allowSilent, false, 'detectLocalForImage must default allowSilent to false');
    assert.equal(localMsg.options.physicalEdgeMask, 3, 'middle full-width local window touches L+R (3)');
    assert.ok(
      Number.isFinite(localMsg.options.referencePageArea) && localMsg.options.referencePageArea > 0,
      'detectLocalForImage must forward capped referencePageArea',
    );
  } finally {
    clearBubbleDetectionCache();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
  }
});

test('v4.4.1 default allowSilent=false rejects 0-stroke hollow geometric circle while single centered symbol passes', async () => {
  const wasm = await getWasm();

  // 1. 0-stroke hollow geometric circle (bright white interior, clean black ring, ZERO internal strokes).
  const w = 400;
  const h = 320;
  const hollowCircle = createImage(w, h, 248);
  ellipse(hollowCircle, w, h, 200, 160, 56, 56, 10, 5);

  assert.deepEqual(
    wasmDetectBubbles(wasm, { width: w, height: h, rgba: hollowCircle }),
    [],
    'default allowSilent=false must reject 0-stroke hollow geometric circle',
  );
  assert.equal(
    wasmDetectLocalSeed(wasm, { width: w, height: h, rgba: hollowCircle }, 200, 160),
    null,
    'detectLocalSeed must NOT hardcode allowSilent=true and must reject 0-stroke hollow circle by default',
  );
  // Explicit allowSilent=true still opts in when caller requests it.
  const explicitSilent = wasmDetectBubbles(wasm, { width: w, height: h, rgba: hollowCircle }, { allowSilent: true });
  assert.equal(explicitSilent.length, 1, 'explicit allowSilent=true should still admit silent circle');

  // 2. Bright white bubble with a single centered detached symbol (`ー`) passes under default options.
  const singleSymbol = createImage(w, h, 248);
  ellipse(singleSymbol, w, h, 200, 160, 68, 54, 10, 5);
  fillRect(singleSymbol, w, h, 193, 158, 14, 4, 10);

  const detected = wasmDetectBubbles(wasm, { width: w, height: h, rgba: singleSymbol });
  assert.equal(detected.length, 1, 'single centered symbol bubble must pass with default options');
  assert.equal(detected[0].kind, 'white');
  const localHit = wasmDetectLocalSeed(wasm, { width: w, height: h, rgba: singleSymbol }, 200, 160);
  assert.ok(localHit, 'detectLocalSeed must detect single centered symbol bubble with default options');
});

test('v4.4.1 NaturalBubbleStickerEngine hard-zeros out-of-page white padding before Stage-3 (neural & classic fallback)', async () => {
  const wasm = await getWasm();
  const {
    computeNaturalStickerRoi,
    computeModelValidPageBounds,
    renderNaturalBubbleSticker,
  } = await stickerPromise;

  const pageW = 600;
  const pageH = 800;
  const pageRgba = createImage(pageW, pageH, 175);
  // Left-edge open bleed white bubble [0..150) x [240..390) with black top/right/bottom border and text.
  fillRect(pageRgba, pageW, pageH, 0, 240, 150, 150, 250);
  fillRect(pageRgba, pageW, pageH, 0, 235, 155, 6, 12);
  fillRect(pageRgba, pageW, pageH, 0, 390, 155, 6, 12);
  fillRect(pageRgba, pageW, pageH, 150, 235, 6, 161, 12);
  drawText(pageRgba, pageW, pageH, 76, 315, 4, 3, 12);

  const roi = computeNaturalStickerRoi(
    { x: 0, y: 240, w: 150, h: 150 },
    pageW,
    pageH,
    { x: 76, y: 315 },
  );
  assert.ok(roi.roiX < 0 && roi.hdX === 0, `expected left out-of-page ROI padding, got ${JSON.stringify(roi)}`);
  const validBounds = computeModelValidPageBounds(roi, 256);
  assert.ok(validBounds.validX0 >= 20, `expected significant left padding column count, got ${JSON.stringify(validBounds)}`);

  // Synthesize 256x256 modelRgba with pure white (#ffffff) out-of-page padding for x < 0.
  const modelRgba = new Uint8ClampedArray(256 * 256 * 4);
  for (let y = 0; y < 256; y += 1) {
    for (let x = 0; x < 256; x += 1) {
      const sx = Math.floor(roi.roiX + ((x + 0.5) / 256) * roi.roiSpan);
      const sy = Math.floor(roi.roiY + ((y + 0.5) / 256) * roi.roiSpan);
      const dp = (y * 256 + x) * 4;
      if (sx >= 0 && sy >= 0 && sx < pageW && sy < pageH) {
        const sp = (sy * pageW + sx) * 4;
        modelRgba[dp] = pageRgba[sp];
        modelRgba[dp + 1] = pageRgba[sp + 1];
        modelRgba[dp + 2] = pageRgba[sp + 2];
        modelRgba[dp + 3] = 255;
      } else {
        modelRgba[dp] = 255;
        modelRgba[dp + 1] = 255;
        modelRgba[dp + 2] = 255;
        modelRgba[dp + 3] = 255;
      }
    }
  }
  const hdCrop = cropImage({ width: pageW, height: pageH, rgba: pageRgba }, {
    sx: roi.hdX,
    sy: roi.hdY,
    sw: roi.hdW,
    sh: roi.hdH,
  });

  // Path A: Neural / cachedProb256 that spills 0.95 into the entire left out-of-page white strip.
  const leakingProb = new Float32Array(256 * 256);
  for (let y = 0; y < 256; y += 1) {
    for (let x = 0; x < 256; x += 1) {
      if (x < validBounds.validX0) {
        // Out-of-page white padding spill across full column height!
        leakingProb[y * 256 + x] = 0.95;
      } else {
        const sx = roi.roiX + ((x + 0.5) / 256) * roi.roiSpan;
        const sy = roi.roiY + ((y + 0.5) / 256) * roi.roiSpan;
        if (sx >= 0 && sx <= 154 && sy >= 236 && sy <= 394) {
          leakingProb[y * 256 + x] = 0.95;
        }
      }
    }
  }
  const neuralOut = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      cachedProbSticker: leakingProb,
      cachedGridSize: 256,
      cachedUsedNeural: true,
      shadowEnabled: false,
    },
    wasm,
  );
  assert.ok(neuralOut, 'bleed bubble with pre-Stage-3 out-of-page zeroing must pass Stage-3');
  let neuralOutOfPageNonZero = 0;
  for (let y = 0; y < 256; y += 1) {
    for (let x = 0; x < validBounds.validX0; x += 1) {
      if (neuralOut.cleanedSticker[y * 256 + x] !== 0) neuralOutOfPageNonZero += 1;
    }
  }
  assert.equal(neuralOutOfPageNonZero, 0, 'all out-of-page cleanedSticker pixels must be strictly zeroed before Stage-3');
  assert.ok(neuralOut.tightNaturalRect.x >= 0 && neuralOut.tightNaturalRect.w <= 165, JSON.stringify(neuralOut.tightNaturalRect));

  // Path B: Classic fallback (`model = null`) on open bleed bubble facing out-of-page white padding.
  const classicOut = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      shadowEnabled: false,
    },
    wasm,
  );
  assert.ok(classicOut, 'classic fallback must render left-edge bleed bubble without leaking into white padding');
  assert.equal(classicOut.usedNeuralModel, false);
  let classicOutOfPageNonZero = 0;
  for (let y = 0; y < 256; y += 1) {
    for (let x = 0; x < validBounds.validX0; x += 1) {
      if (classicOut.cleanedSticker[y * 256 + x] !== 0) classicOutOfPageNonZero += 1;
    }
  }
  assert.equal(classicOutOfPageNonZero, 0, 'classic fallback must never spill mask into out-of-page white padding');
  assert.ok(
    classicOut.tightNaturalRect.x >= 0 && classicOut.tightNaturalRect.w <= 170,
    `classic fallback tightNaturalRect must stay within physical bleed bubble: ${JSON.stringify(classicOut.tightNaturalRect)}`,
  );
});

test('v4.4.1 ReaderBubbleMagnifier committedToken zero-flash gating & Stage-3 stepping auto-skip / lastValidIndex hold', () => {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  const extractFn = (name) => {
    const fnStart = magnifierSrc.indexOf(`export function ${name}`);
    assert.ok(fnStart >= 0, `ReaderBubbleMagnifier.tsx must export ${name}`);
    const braceStart = magnifierSrc.indexOf('{', magnifierSrc.indexOf(')', fnStart));
    assert.ok(braceStart >= 0, `${name} body opening brace not found`);
    let depth = 0;
    let fnEnd = -1;
    for (let i = braceStart; i < magnifierSrc.length; i += 1) {
      if (magnifierSrc[i] === '{') depth += 1;
      else if (magnifierSrc[i] === '}') {
        depth -= 1;
        if (depth === 0) {
          fnEnd = i + 1;
          break;
        }
      }
    }
    assert.ok(fnEnd > braceStart, `${name} closing brace not found`);
    const rawTs = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
    return typeof moduleApi.stripTypeScriptTypes === 'function' ? moduleApi.stripTypeScriptTypes(rawTs) : rawTs;
  };

  const visJs = extractFn('isNaturalStickerSessionVisible');
  const nextJs = extractFn('findNextUnrejectedBubbleIndex');
  const rejectJs = extractFn('resolveStage3RejectionAction');
  const {
    isNaturalStickerSessionVisible,
    findNextUnrejectedBubbleIndex,
    resolveStage3RejectionAction,
  } = new Function(
    `${visJs}\n${nextJs}\n${rejectJs}\nreturn { isNaturalStickerSessionVisible, findNextUnrejectedBubbleIndex, resolveStage3RejectionAction };`,
  )();

  // 1. Session-level committedToken zero-flash gating:
  //    - Uncommitted first click in natural_sticker -> hidden (opacity: 0, pointerEvents: 'none').
  assert.equal(isNaturalStickerSessionVisible(true, 'page-1', ''), false);
  assert.equal(isNaturalStickerSessionVisible(true, 'page-2', 'page-1'), false);
  //    - Committed first sticker -> visible, and stays visible across same-page stepping.
  assert.equal(isNaturalStickerSessionVisible(true, 'page-1', 'page-1'), true);
  //    - Classic card mode -> always visible immediately.
  assert.equal(isNaturalStickerSessionVisible(false, 'page-1', ''), true);

  // 2. Initial click Stage-3 null rejection -> silent close (zero flash because session was uncommitted).
  assert.deepEqual(
    resolveStage3RejectionAction({
      currentIndex: 0,
      totalBubbles: 3,
      stepDir: 0,
      lastValidIndex: -1,
      sessionCommitted: false,
      rejectedIndices: new Set(),
    }),
    { action: 'close' },
  );

  // 3. Forward step hitting Stage-3 fake index 1 in [0(valid), 1(fake), 2(valid)] -> auto-skip to 2.
  const stepOverFake = resolveStage3RejectionAction({
    currentIndex: 1,
    totalBubbles: 3,
    stepDir: 1,
    lastValidIndex: 0,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(stepOverFake, { action: 'step', nextIndex: 2, nextRejected: [1] });

  // 4. All remaining candidates in direction are fake ([0(valid), 1(fake), 2(fake)]):
  //    hits 1 -> tries 2 -> hits 2 -> settles calmly back at lastValidIndex=0 (MUST NOT close!).
  const stepTo2 = resolveStage3RejectionAction({
    currentIndex: 1,
    totalBubbles: 3,
    stepDir: 1,
    lastValidIndex: 0,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(stepTo2, { action: 'step', nextIndex: 2, nextRejected: [1] });
  const holdAtAnchor = resolveStage3RejectionAction({
    currentIndex: 2,
    totalBubbles: 3,
    stepDir: 1,
    lastValidIndex: 0,
    sessionCommitted: true,
    rejectedIndices: new Set(stepTo2.nextRejected),
  });
  assert.deepEqual(holdAtAnchor, { action: 'stay', index: 0, nextRejected: [1, 2] });
  assert.equal(
    findNextUnrejectedBubbleIndex(0, 1, 3, new Set(holdAtAnchor.nextRejected)),
    null,
    'once all sibling candidates are rejected, further stepping stays put without wasted work',
  );

  // 5. Backward step (stepDir = -1) hitting fake index 0 in [0(fake), 1(valid), 2(valid)] wraps cleanly to 2.
  const backwardSkip = resolveStage3RejectionAction({
    currentIndex: 0,
    totalBubbles: 3,
    stepDir: -1,
    lastValidIndex: 1,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(backwardSkip, { action: 'step', nextIndex: 2, nextRejected: [0] });

  // 6. Verify source-level zero-flash wiring & 1A timer protection in ReaderBubbleMagnifier.tsx.
  assert.match(magnifierSrc, /const\s+\[committedToken,\s*setCommittedToken\]\s*=\s*useState<string>\(\s*''\s*\)/);
  assert.match(magnifierSrc, /opacity:\s*isStickerSessionCommitted\s*\?\s*1\s*:\s*0/);
  assert.match(magnifierSrc, /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/);
  assert.match(magnifierSrc, /opacity:\s*isStickerSessionCommitted\s*\?\s*0\.92\s*:\s*0/);
});

test('v4.4.1 refineWithFullPage remaps lastValidIndexRef via lastValidBubbleRef so post-refine Stage-3 null stays on original valid bubble without closing', async () => {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  const extractFn = (name) => {
    const fnStart = magnifierSrc.indexOf(`export function ${name}`);
    assert.ok(fnStart >= 0, `ReaderBubbleMagnifier.tsx must export ${name}`);
    const braceStart = magnifierSrc.indexOf('{', magnifierSrc.indexOf(')', fnStart));
    assert.ok(braceStart >= 0, `${name} body opening brace not found`);
    let depth = 0;
    let fnEnd = -1;
    for (let i = braceStart; i < magnifierSrc.length; i += 1) {
      if (magnifierSrc[i] === '{') depth += 1;
      else if (magnifierSrc[i] === '}') {
        depth -= 1;
        if (depth === 0) {
          fnEnd = i + 1;
          break;
        }
      }
    }
    assert.ok(fnEnd > braceStart, `${name} closing brace not found`);
    const rawTs = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
    return typeof moduleApi.stripTypeScriptTypes === 'function' ? moduleApi.stripTypeScriptTypes(rawTs) : rawTs;
  };

  const refineJs = extractFn('resolveRefinedPopupState');
  const remapJs = extractFn('remapLastValidBubbleIndex');
  const rejectJs = extractFn('resolveStage3RejectionAction');
  const { resolveRefinedPopupState, remapLastValidBubbleIndex, resolveStage3RejectionAction } = new Function(
    'findBubbleAt',
    `${refineJs}\n${remapJs}\n${rejectJs}\nreturn { resolveRefinedPopupState, remapLastValidBubbleIndex, resolveStage3RejectionAction };`,
  )(findBubbleAt);

  // 1. Reordered/expanded full-page list: validOrig moves from sync index 0 -> full-page index 2.
  const validOrig = { rect: { x: 420, y: 120, w: 120, h: 90 }, kind: 'white', score: 0.91, textDensity: 0.14 };
  const fakeStepped = { rect: { x: 140, y: 260, w: 110, h: 85 }, kind: 'white', score: 0.62, textDensity: 0.08 };
  const initialPopup = {
    bubbles: [validOrig, fakeStepped],
    index: 0,
    token: 'classic-cv@1|page-refine|800x1200|/pages/1',
    point: { x: 480, y: 165 },
    localOnly: false,
  };
  const lastValidBubble = validOrig;
  const steppedPopup = { ...initialPopup, index: 1 };

  const fakeHead0 = { rect: { x: 640, y: 40, w: 90, h: 70 }, kind: 'white', score: 0.55, textDensity: 0.06 };
  const fakeHead1 = { rect: { x: 520, y: 540, w: 95, h: 75 }, kind: 'white', score: 0.52, textDensity: 0.06 };
  const validOrigRefined = { rect: { x: 418, y: 122, w: 124, h: 88 }, kind: 'white', score: 0.93, textDensity: 0.15 };
  const fakeSteppedRefined = { rect: { x: 142, y: 258, w: 108, h: 86 }, kind: 'white', score: 0.61, textDensity: 0.08 };
  const fullBubbles = [fakeHead0, fakeHead1, validOrigRefined, fakeSteppedRefined];

  const refinedPopup = resolveRefinedPopupState(steppedPopup, initialPopup, fullBubbles, 24);
  assert.equal(refinedPopup.bubbles, fullBubbles);
  assert.equal(refinedPopup.index, 3, 'refined popup stays on stepped candidate at its new full-page index');

  const remappedAnchor = remapLastValidBubbleIndex(refinedPopup.bubbles, lastValidBubble, 24);
  assert.equal(remappedAnchor, 2, 'lastValidIndex must remap from stale sync index 0 to full-page index 2');

  // Step through Stage-3 null rejections on indices 3 -> 0 -> 1 -> MUST stay calmly on index 2 (validOrigRefined), never close!
  const d1 = resolveStage3RejectionAction({
    currentIndex: 3,
    totalBubbles: fullBubbles.length,
    stepDir: 1,
    lastValidIndex: remappedAnchor,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(d1, { action: 'step', nextIndex: 0, nextRejected: [3] });

  const d2 = resolveStage3RejectionAction({
    currentIndex: 0,
    totalBubbles: fullBubbles.length,
    stepDir: 1,
    lastValidIndex: remappedAnchor,
    sessionCommitted: true,
    rejectedIndices: new Set(d1.nextRejected),
  });
  assert.deepEqual(d2, { action: 'step', nextIndex: 1, nextRejected: [0, 3] });

  const d3 = resolveStage3RejectionAction({
    currentIndex: 1,
    totalBubbles: fullBubbles.length,
    stepDir: 1,
    lastValidIndex: remappedAnchor,
    sessionCommitted: true,
    rejectedIndices: new Set(d2.nextRejected),
  });
  assert.deepEqual(
    d3,
    { action: 'stay', index: 2, nextRejected: [0, 1, 3] },
    'post-refine Stage-3 null exhaustion must stay calmly on remapped original valid bubble (index 2) without closing',
  );

  // Non-tautological contrast: without remapping (stale lastValidIndex=0), d1 would wrongly snap to fakeHead0 (index 0)!
  const unremapped = resolveStage3RejectionAction({
    currentIndex: 3,
    totalBubbles: fullBubbles.length,
    stepDir: 1,
    lastValidIndex: 0,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(unremapped, { action: 'stay', index: 0, nextRejected: [3] });

  // 2. Shrunk full-page list: stale lastValidIndex=2 would be out-of-bounds for a 2-item refined list and falsely close!
  const shrunkFullBubbles = [fakeSteppedRefined, validOrigRefined];
  const shrunkRemapped = remapLastValidBubbleIndex(shrunkFullBubbles, lastValidBubble, 24);
  assert.equal(shrunkRemapped, 1, 'shrunk full-page list must remap validOrig from stale index 2 to index 1');
  const shrunkDecision = resolveStage3RejectionAction({
    currentIndex: 0,
    totalBubbles: shrunkFullBubbles.length,
    stepDir: 1,
    lastValidIndex: shrunkRemapped,
    sessionCommitted: true,
    rejectedIndices: new Set(),
  });
  assert.deepEqual(
    shrunkDecision,
    { action: 'stay', index: 1, nextRejected: [0] },
    'remapped anchor in shrunk full-page list must stay on validOrigRefined instead of calling close()',
  );

  // 3. Missing anchor returns -1 cleanly (never retains stale numeric index).
  assert.equal(remapLastValidBubbleIndex([fakeHead0, fakeHead1], lastValidBubble, 24), -1);

  // 4. Verify live component wiring in ReaderBubbleMagnifier.tsx (1A 220ms timer contract intact).
  assert.match(magnifierSrc, /const\s+lastValidBubbleRef\s*=\s*useRef<BubbleCandidate\s*\|\s*null>\(\s*null\s*\)/);
  assert.match(
    magnifierSrc,
    /refineWithFullPage[\s\S]{0,650}?syncLastValidAnchorToList\(\s*refined\.token,\s*refined\.bubbles\s*\)/,
    'refineWithFullPage must remap lastValidIndexRef when bubbles list is replaced',
  );
  const rejectionStart = magnifierSrc.indexOf('const handleStage3NullRejection =');
  assert.ok(rejectionStart >= 0);
  const rejectionSlice = magnifierSrc.slice(rejectionStart, rejectionStart + 900);
  assert.match(
    rejectionSlice,
    /syncLastValidAnchorToList\(\s*activePopup\.token,\s*activePopup\.bubbles\s*\)/,
    'handleStage3NullRejection entry must defensively remap lastValidIndexRef if bubbles list changed',
  );
  assert.equal(
    rejectionSlice.includes('clearSingleClickCloseTimer('),
    false,
    'handleStage3NullRejection must never cancel a pending 1A 220ms single-click close timer',
  );
});

test('v4.4.1 detectClickCandidateSync computes and forwards full-page context band & physical edges for >22% local / <12% page edge bubbles', async () => {
  const wasm = await getWasm();
  const {
    clearBubbleDetectionCache,
    computeLocalRegionBounds,
    detectClickCandidateSync,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;

  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const restoreHardware = installMockHardwareGlobals();

  function installCanvasMock(pagesByImg) {
    globalThis.document = {
      createElement(tag) {
        assert.equal(tag, 'canvas');
        let canvasW = 0;
        let canvasH = 0;
        let buffer = new Uint8ClampedArray(0);
        return {
          get width() {
            return canvasW;
          },
          set width(v) {
            canvasW = v;
            buffer = new Uint8ClampedArray(canvasW * canvasH * 4);
          },
          get height() {
            return canvasH;
          },
          set height(v) {
            canvasH = v;
            buffer = new Uint8ClampedArray(canvasW * canvasH * 4);
          },
          getContext() {
            return {
              fillStyle: '#ffffff',
              imageSmoothingEnabled: true,
              imageSmoothingQuality: 'high',
              fillRect(rx, ry, rw, rh) {
                for (let y = Math.max(0, ry); y < Math.min(canvasH, ry + rh); y += 1) {
                  for (let x = Math.max(0, rx); x < Math.min(canvasW, rx + rw); x += 1) {
                    const p = (y * canvasW + x) * 4;
                    buffer[p] = 255;
                    buffer[p + 1] = 255;
                    buffer[p + 2] = 255;
                    buffer[p + 3] = 255;
                  }
                }
              },
              drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) {
                const src = pagesByImg.get(img);
                assert.ok(src, 'unexpected img passed to canvas.drawImage');
                for (let y = 0; y < dh; y += 1) {
                  const srcY = Math.min(src.height - 1, Math.max(0, Math.floor(sy + ((y + 0.5) * sh) / dh)));
                  for (let x = 0; x < dw; x += 1) {
                    const srcX = Math.min(src.width - 1, Math.max(0, Math.floor(sx + ((x + 0.5) * sw) / dw)));
                    const sp = (srcY * src.width + srcX) * 4;
                    const dp = ((dy + y) * canvasW + (dx + x)) * 4;
                    buffer[dp] = src.rgba[sp];
                    buffer[dp + 1] = src.rgba[sp + 1];
                    buffer[dp + 2] = src.rgba[sp + 2];
                    buffer[dp + 3] = src.rgba[sp + 3];
                  }
                }
              },
              getImageData(_x, _y, w, h) {
                assert.equal(w, canvasW);
                assert.equal(h, canvasH);
                return { data: new Uint8ClampedArray(buffer) };
              },
            };
          },
        };
      },
    };
    globalThis.window = {
      innerWidth: 1600,
      innerHeight: 2000,
      getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
    };
    globalThis.getComputedStyle = globalThis.window.getComputedStyle;
  }

  function makePageImg(label, width, height) {
    return {
      complete: true,
      naturalWidth: width,
      naturalHeight: height,
      src: `blob:${label}`,
      currentSrc: `blob:${label}`,
      dataset: { readerPageSrc: `/pages/${label}` },
      getAttribute: (name) => (name === 'src' ? `blob:${label}` : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width, height }),
    };
  }

  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);
    const pagesByImg = new Map();
    installCanvasMock(pagesByImg);

    // 1. Physical-edge bubble: >22% of the 960x960 local window, yet <12% of the 1200x1800 full page.
    {
      const fullW = 1200;
      const fullH = 1800;
      const rgba = createImage(fullW, fullH, 175);
      fillRect(rgba, fullW, fullH, 12, 670, 480, 460, 250);
      outlineRect(rgba, fullW, fullH, 6, 664, 492, 472, 6, 10);
      drawText(rgba, fullW, fullH, 252, 900, 10, 8, 10);

      const pageImg = makePageImg('sync-edge-ref-area', fullW, fullH);
      pagesByImg.set(pageImg, { width: fullW, height: fullH, rgba });

      const clickX = 252;
      const clickY = 900;
      const roi = computeLocalRegionBounds(clickX, clickY, fullW, fullH, 240, 480, 0.5);
      assert.deepEqual(roi, { sx: 0, sy: 420, sw: 960, sh: 960 });

      // Non-tautological check: running standalone detectBubbles on the cropped 960x960 alone rejects it (>18% near edge).
      const localCrop = cropImage({ width: fullW, height: fullH, rgba }, roi);
      assert.deepEqual(
        wasmDetectBubbles(wasm, localCrop, { scoreThreshold: 0.36, allowSilent: false, readingDirection: 'rtl', maxCandidates: 32 }),
        [],
        'without full-page context, >22% local near-edge bubble must be rejected',
      );

      // detectClickCandidateSync passes the full context band + ROI to single-source WASM so the bubble IS detected.
      const hit = detectClickCandidateSync(pageImg, clickX, clickY, 'rtl');
      assert.ok(hit && hit.bubbles.length >= 1, 'detectClickCandidateSync must detect >22% local / <12% full-page edge bubble');
      const rect = hit.bubbles[hit.index].rect;
      const expected = { x: 12, y: 670, w: 480, h: 460 };
      assert.ok(iou(rect, expected) > 0.85, `sync edge bubble rect mismatch: ${JSON.stringify(rect)}`);
      const localFraction = (rect.w * rect.h) / (roi.sw * roi.sh);
      const pageFraction = (rect.w * rect.h) / (fullW * fullH);
      assert.ok(localFraction > 0.22, `expected >22% local ROI area fraction, got ${localFraction}`);
      assert.ok(pageFraction < 0.12, `expected <12% full-page area fraction, got ${pageFraction}`);
    }

    // 2. Non-physical interior ROI edge: 660x640 bubble (~21.55% of 1400x1400 page) sitting inside interior ROI.
    {
      const fullW = 1400;
      const fullH = 1400;
      const rgba = createImage(fullW, fullH, 175);
      fillRect(rgba, fullW, fullH, 242, 380, 660, 640, 250);
      outlineRect(rgba, fullW, fullH, 236, 374, 672, 652, 6, 10);
      drawText(rgba, fullW, fullH, 572, 700, 14, 10, 10);

      const pageImg = makePageImg('sync-interior-phys-mask', fullW, fullH);
      pagesByImg.set(pageImg, { width: fullW, height: fullH, rgba });

      const clickX = 700;
      const clickY = 700;
      const roi = computeLocalRegionBounds(clickX, clickY, fullW, fullH, 240, 480, 0.5);
      assert.deepEqual(roi, { sx: 220, sy: 220, sw: 960, sh: 960 });

      // Non-tautological check: running on cropped 960x960 standalone treats ROI border as physical edge and rejects!
      const localCrop = cropImage({ width: fullW, height: fullH, rgba }, roi);
      assert.deepEqual(
        wasmDetectBubbles(wasm, localCrop, {
          scoreThreshold: 0.36,
          allowSilent: false,
          readingDirection: 'rtl',
          maxCandidates: 32,
        }),
        [],
        'standalone crop without full-page context wrongly treats interior ROI border as physical edge',
      );

      // detectClickCandidateSync passes full context band so the interior bubble is cleanly detected!
      const hit = detectClickCandidateSync(pageImg, clickX, clickY, 'rtl');
      assert.ok(hit && hit.bubbles.length >= 1, 'detectClickCandidateSync must detect interior bubble via full context band');
      const rect = hit.bubbles[hit.index].rect;
      const expected = { x: 242, y: 380, w: 660, h: 640 };
      assert.ok(iou(rect, expected) > 0.85, `sync interior bubble rect mismatch: ${JSON.stringify(rect)}`);
    }
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
    await new Promise((r) => setImmediate(r));
  }
});

test('v4.4.2 dual-tap consistency: 3-chamber L-shaped conjoined bubble gets full cavHint & consistent Stage-2/3 masks from head or tail tap', async () => {
  const wasm = await getWasm();
  const {
    computeNaturalStickerRoi,
    detectInnerWallHit,
    computeExpandedNaturalStickerRoi,
  } = await stickerPromise;

  // Build 3-chamber L-shaped / stepped white-neck conjoined bubble on a gray (165) page in 256x256 space:
  const size = 256;
  const hw = size * size;
  const inLBubble = (x, y, pad = 0) => {
    const c1 = ((x - 68) / (28 + pad)) ** 2 + ((y - 66) / (28 + pad)) ** 2 <= 1;
    const c2 = ((x - 68) / (28 + pad)) ** 2 + ((y - 134) / (30 + pad)) ** 2 <= 1;
    const c3 = ((x - 144) / (34 + pad)) ** 2 + ((y - 152) / (28 + pad)) ** 2 <= 1;
    const neck12 = x >= 58 - pad && x <= 78 + pad && y >= 86 - pad && y <= 114 + pad;
    const neck23 = x >= 88 - pad && x <= 122 + pad && y >= 134 - pad && y <= 156 + pad;
    return c1 || c2 || c3 || neck12 || neck23;
  };

  const rgba = createImage(size, size, 165);
  const prob = new Float32Array(hw);
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const inside = inLBubble(x, y, 0);
      const outline = !inside && inLBubble(x, y, 3);
      const p = (y * size + x) * 4;
      if (inside) {
        rgba[p] = 252;
        rgba[p + 1] = 252;
        rgba[p + 2] = 252;
        prob[y * size + x] = 0.93;
      } else if (outline) {
        rgba[p] = 12;
        rgba[p + 1] = 12;
        rgba[p + 2] = 12;
        prob[y * size + x] = 0.85;
      }
    }
  }

  // Head tap in chamber 1 vs tail tap in chamber 3 via single-source WASM buildMicroUNetInputRgba.
  const tHead = wasm.buildMicroUNetInputRgba(rgba, size, 68, 66, false);
  const tTail = wasm.buildMicroUNetInputRgba(rgba, size, 144, 152, false);
  const darkRgba = createImage(size, size, 60);
  const tHeadNoCav = wasm.buildMicroUNetInputRgba(darkRgba, size, 68, 66, false);
  const tTailNoCav = wasm.buildMicroUNetInputRgba(darkRgba, size, 144, 152, false);

  for (const [label, px, py] of [
    ['chamber1-head', 68, 66],
    ['chamber2-elbow', 68, 134],
    ['chamber3-tail', 144, 152],
  ]) {
    const idx = py * size + px;
    const headVal = tHead[3 * hw + idx];
    const tailVal = tTail[3 * hw + idx];
    assert.ok(headVal > 0.38, `head tap ch4 must stay strong at ${label}, got ${headVal}`);
    assert.ok(tailVal > 0.38, `tail tap ch4 must stay strong at ${label}, got ${tailVal}`);
    assert.ok(
      headVal - tHeadNoCav[3 * hw + idx] >= 0.25,
      `head tap must boost ${label} via cavHint (delta=${headVal - tHeadNoCav[3 * hw + idx]})`,
    );
    assert.ok(
      tailVal - tTailNoCav[3 * hw + idx] >= 0.25,
      `tail tap must boost ${label} via cavHint (delta=${tailVal - tTailNoCav[3 * hw + idx]})`,
    );
  }
  const outsideIdx = 40 * size + 210;
  assert.ok(tHead[3 * hw + outsideIdx] < 0.15, `outside ch4 should be low, got ${tHead[3 * hw + outsideIdx]}`);

  // Stage-3 isolation from chamber 1 head tap vs chamber 3 tail tap produces identical full 3-chamber mask!
  const s3Head = wasm.extractTightBubbleBoundsClipped({
    probSticker: prob,
    guideRgba: rgba,
    size,
    isDarkBubble: 0,
    tapX: 68,
    tapY: 66,
  });
  const s3Tail = wasm.extractTightBubbleBoundsClipped({
    probSticker: prob,
    guideRgba: rgba,
    size,
    isDarkBubble: 0,
    tapX: 144,
    tapY: 152,
  });
  assert.ok(s3Head && s3Head.area >= 24, 'head tap Stage-3 must pass');
  assert.ok(s3Tail && s3Tail.area >= 24, 'tail tap Stage-3 must pass');
  let maskInter = 0;
  let maskUnion = 0;
  for (let i = 0; i < hw; i += 1) {
    const a = s3Head.cleanedSticker[i] >= 0.5 ? 1 : 0;
    const b = s3Tail.cleanedSticker[i] >= 0.5 ? 1 : 0;
    if (a && b) maskInter += 1;
    if (a || b) maskUnion += 1;
  }
  const maskIoU = maskUnion > 0 ? maskInter / maskUnion : 0;
  assert.ok(maskIoU >= 0.99, `head vs tail Stage-3 mask IoU must be >= 0.99, got ${maskIoU}`);
  assert.equal(s3Head.minX, s3Tail.minX);
  assert.equal(s3Head.minY, s3Tail.minY);
  assert.equal(s3Head.maxX, s3Tail.maxX);
  assert.equal(s3Head.maxY, s3Tail.maxY);

  // Stage-2 ROI framing & R6 expand consistency when tapping chamber 1 vs chamber 3 of the same candidate rect.
  const pageW = 1000;
  const pageH = 1400;
  const candRect = { x: 200, y: 200, w: 420, h: 460 };
  const roiHead = computeNaturalStickerRoi(candRect, pageW, pageH, { x: 250, y: 260 });
  const roiTail = computeNaturalStickerRoi(candRect, pageW, pageH, { x: 560, y: 590 });
  assert.equal(roiHead.roiSpan, roiTail.roiSpan, 'same L-bubble candidate must frame identical Pass-1 roiSpan');
  assert.equal(roiHead.roiX, roiTail.roiX);
  assert.equal(roiHead.roiY, roiTail.roiY);
  const expBounds = { minX: 2, minY: 20, maxX: 253, maxY: 230 };
  const expHit = detectInnerWallHit(expBounds, roiHead, pageW, pageH);
  assert.equal(expHit.left && expHit.right, true);
  const expHead = computeExpandedNaturalStickerRoi(roiHead, expBounds, pageW, pageH);
  const expTail = computeExpandedNaturalStickerRoi(roiTail, expBounds, pageW, pageH);
  assert.ok(expHead && expTail);
  assert.equal(expHead.roiSpan, expTail.roiSpan);
  assert.equal(expHead.roiX, expTail.roiX);
});

test('v4.4.2 anti-bleed Patch #1 & #2: 45-degree touching bubbles stay separate in Stage-1, zero cavHint leak in Channel-4, and hard-zeroed in Stage-3', async () => {
  const wasm = await getWasm();

  // 1. Patch #1: Stage-1 detectBubbles on two 45-degree diagonally adjacent bubbles (AABB overlap ~28%)
  //    MUST return 2 independent boxes and NEVER merge them!
  {
    const w = 480;
    const h = 480;
    const rgba = createImage(w, h, 210);
    ellipse(rgba, w, h, 186, 294, 90, 90, 252, 0);
    ellipse(rgba, w, h, 186, 294, 90, 90, 10, 5);
    drawText(rgba, w, h, 174, 306, 3, 3, 10);

    ellipse(rgba, w, h, 294, 186, 90, 90, 252, 0);
    ellipse(rgba, w, h, 294, 186, 90, 90, 10, 5);
    drawText(rgba, w, h, 294, 186, 3, 3, 10);

    const bubbles = wasmDetectBubbles(wasm, { width: w, height: h, rgba }, { readingDirection: 'rtl' });
    assert.equal(
      bubbles.length,
      2,
      `Patch #1: 45-deg touching bubbles must remain 2 separate boxes (NEVER merged), got ${JSON.stringify(bubbles)}`,
    );
    const boxIoU = iou(bubbles[0].rect, bubbles[1].rect);
    assert.ok(boxIoU > 0.05 && boxIoU < 0.45, `expected overlapping AABBs without merge, got IoU=${boxIoU}`);
  }

  // 2. Patch #2: Channel-4 whiteCore 1px pre-erosion seals 45-deg 2px antialiased black line with ZERO cavHint leak!
  const size = 256;
  const hw = size * size;
  const diagRgba = createImage(size, size, 225);
  const b1Mask = new Uint8Array(hw);
  const b2Mask = new Uint8Array(hw);
  const b1Cx = 158;
  const b1Cy = 98;
  const b2Cx = 98;
  const b2Cy = 158;
  const rad = 52;

  const paintAaCircle = (cx, cy, r, markMask) => {
    for (let y = 0; y < size; y += 1) {
      for (let x = 0; x < size; x += 1) {
        const d = Math.hypot(x - cx, y - cy);
        const idx = y * size + x;
        const p = idx * 4;
        if (d <= r - 1.5) {
          diagRgba[p] = 255;
          diagRgba[p + 1] = 255;
          diagRgba[p + 2] = 255;
          markMask[idx] = 1;
        } else if (d <= r + 1.0) {
          const edgeDist = Math.abs(d - (r - 0.25));
          const inkAlpha = Math.max(0, Math.min(1, 1.35 - edgeDist));
          const v = Math.round(255 * (1 - inkAlpha) + 12 * inkAlpha);
          diagRgba[p] = v;
          diagRgba[p + 1] = v;
          diagRgba[p + 2] = v;
          if (d <= r) markMask[idx] = 1;
        }
      }
    }
  };
  paintAaCircle(b2Cx, b2Cy, rad, b2Mask);
  paintAaCircle(b1Cx, b1Cy, rad, b1Mask);

  const ch4Tensor = wasm.buildMicroUNetInputRgba(diagRgba, size, b1Cx, b1Cy, false);
  let maxB2LeakDelta = 0;
  let b1DeepBoostMin = 1;
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const idx = y * size + x;
      const d1 = Math.hypot(x - b1Cx, y - b1Cy);
      const d2 = Math.hypot(x - b2Cx, y - b2Cy);
      const val = ch4Tensor[3 * hw + idx];
      if (d1 <= 36) {
        const gBase = 0.28 * Math.exp(-(d1 * d1) / 392) + 0.42 * Math.exp(-(d1 * d1) / 6272);
        const boost = val - gBase;
        if (boost < b1DeepBoostMin) b1DeepBoostMin = boost;
      }
      if (d2 <= 32 && d1 >= rad + 12) {
        const minDistToEff = Math.max(0, d1 - 10);
        const upperGaussOnly =
          0.28 * Math.exp(-(d1 * d1) / 392) + 0.42 * Math.exp(-(minDistToEff * minDistToEff) / 6272);
        const excess = val - upperGaussOnly;
        if (excess > maxB2LeakDelta) maxB2LeakDelta = excess;
      }
    }
  }
  assert.ok(b1DeepBoostMin > 0.25, `primary top-right bubble must get +0.30 cavHint, got min boost=${b1DeepBoostMin}`);
  assert.ok(
    maxB2LeakDelta < 0.02,
    `Patch #2: Channel-4 cavHint leaked into bottom-left bubble deep interior (excess=${maxB2LeakDelta})`,
  );

  // 3. Stage-3 barrier isolation on the exact same 45-degree touching pair with leaky prob covering BOTH bubbles:
  const leakyProb = new Float32Array(hw);
  for (let i = 0; i < hw; i += 1) {
    if (b1Mask[i] || b2Mask[i]) leakyProb[i] = 0.94;
  }
  const s3 = wasm.extractTightBubbleBoundsClipped({
    probSticker: leakyProb,
    guideRgba: diagRgba,
    size,
    isDarkBubble: 0,
    tapX: b1Cx,
    tapY: b1Cy,
  });
  assert.ok(s3 && s3.area >= 24, 'top-right bubble must pass Stage-3');
  assert.ok(s3.cleanedSticker[b1Cy * size + b1Cx] > 0.9, 'top-right center must stay high');
  let b2LeakedPx = 0;
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const d1 = Math.hypot(x - b1Cx, y - b1Cy);
      const d2 = Math.hypot(x - b2Cx, y - b2Cy);
      if (d2 <= 32 && d1 >= rad + 6 && s3.cleanedSticker[y * size + x] > 0) {
        b2LeakedPx += 1;
      }
    }
  }
  assert.equal(b2LeakedPx, 0, `Stage-3 must hard-zero bottom-left neighbor bubble, leaked ${b2LeakedPx} px`);
});

test('v4.4.2 R5 Stage-3 spiky 24-burst r=3 shaved-core exemption vs thin mesh rejection & large multi-chamber minFillToBox=0.24', async () => {
  const wasm = await getWasm();
  const size = 256;
  const hw = size * size;

  // 1. 24-spike spiky shout burst (solid round trunk rIn=44 with 24 sharp manga spikes extending to rOut=92) -> PASS!
  const burstProb = new Float32Array(hw);
  const burstRgba = createImage(size, size, 248);
  const rIn = 44;
  const rOut = 92;
  const spikes = 24;
  const baseFrac = 0.35;
  for (let y = 0; y < size; y += 1) {
    for (let x = 0; x < size; x += 1) {
      const dx = x - 128;
      const dy = y - 128;
      const d = Math.hypot(dx, dy);
      let inside = d <= rIn;
      if (!inside && d <= rOut) {
        let ang = Math.atan2(dy, dx);
        if (ang < 0) ang += Math.PI * 2;
        const sector = (ang / (Math.PI * 2)) * spikes;
        const frac = Math.abs(sector - Math.floor(sector) - 0.5) * 2;
        const maxD = rIn + (rOut - rIn) * Math.max(0, 1 - frac / baseFrac);
        inside = d <= maxD;
      }
      if (inside) burstProb[y * size + x] = 0.92;
    }
  }
  const burstRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: burstProb,
    guideRgba: burstRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 128,
  });
  assert.ok(burstRes && burstRes.area >= 24, 'R5: 24-spike burst with solid r=3 trunk must pass Stage-3');

  // 2. Thin spiky comb/dendrite noise (4px thin branches, NO solid core) -> REJECT!
  const combProb = new Float32Array(hw);
  const combRgba = createImage(size, size, 248);
  for (let y = 44; y <= 212; y += 1) {
    for (let x = 126; x <= 130; x += 1) combProb[y * size + x] = 0.92;
  }
  for (let k = 0; k < 15; k += 1) {
    const ry = 46 + k * 11;
    for (let y = ry; y < ry + 4; y += 1) {
      for (let x = 76; x <= 180; x += 1) combProb[y * size + x] = 0.92;
    }
  }
  const combRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: combProb,
    guideRgba: combRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 128,
  });
  assert.equal(combRes, null, 'thin 4px-branch comb/sieve with no solid core must be rejected');

  // 3. Large multi-chamber L-shaped bubble (fillToBox ~ 0.267 in [0.24, 0.34)) -> ACCEPTED via R5 adaptive minFillToBox=0.24!
  const lProb = new Float32Array(hw);
  const lRgba = createImage(size, size, 248);
  for (let y = 30; y <= 210; y += 1) {
    for (let x = 36; x < 62; x += 1) lProb[y * size + x] = 0.90;
  }
  for (let y = 185; y <= 210; y += 1) {
    for (let x = 36; x <= 216; x += 1) lProb[y * size + x] = 0.90;
  }
  const lHighRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: lProb,
    guideRgba: lRgba,
    size,
    isDarkBubble: 0,
    tapX: 48,
    tapY: 196,
  });
  assert.ok(lHighRes && lHighRes.area >= 24, 'R5 large multi-chamber L-bubble must pass');

  // Contrast: lower confidence (meanProb = 0.66 < 0.70) keeps strict minFillToBox = 0.34 and REJECTS!
  const lLowProb = new Float32Array(hw);
  for (let i = 0; i < hw; i += 1) {
    if (lProb[i] > 0) lLowProb[i] = i % 2 === 0 ? 0.76 : 0.56;
  }
  const lLowRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: lLowProb,
    guideRgba: lRgba,
    size,
    isDarkBubble: 0,
    tapX: 48,
    tapY: 196,
  });
  assert.equal(lLowRes, null, 'low-prob (<0.70) L-shape must not get 0.24 fillToBox exemption');
});

test('v4.4.2 R4-hardening Patch #3: dead-center tap on internal floating bold black character passes without severing narrow bubble', async () => {
  const wasm = await getWasm();
  const size = 256;
  const hw = size * size;

  const rgba = createImage(size, size, 200);
  const prob = new Float32Array(hw);
  fillRect(rgba, size, size, 108, 48, 41, 161, 12);
  fillRect(rgba, size, size, 110, 50, 37, 157, 252);
  fillRect(rgba, size, size, 116, 118, 24, 17, 10);
  for (let y = 48; y < 209; y += 1) {
    for (let x = 108; x < 149; x += 1) prob[y * size + x] = 0.93;
  }

  const res = wasm.extractTightBubbleBoundsClipped({
    probSticker: prob,
    guideRgba: rgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 126,
  });
  assert.ok(res && res.area >= 24, 'dead-center tap on internal bold text must pass Stage-3');
  assert.ok(res.cleanedSticker[70 * size + 128] > 0.9, 'upper half of narrow bubble must remain connected');
  assert.ok(res.cleanedSticker[185 * size + 128] > 0.9, 'lower half of narrow bubble must remain connected');
  assert.ok(res.cleanedSticker[126 * size + 128] > 0.9, 'clicked bold black glyph itself must remain intact');

  // Negative contrast: exterior-touching divider between two vertically stacked bubbles is NEVER exempted!
  const splitRgba = createImage(size, size, 248);
  const splitProb = new Float32Array(hw);
  fillRect(splitRgba, size, size, 94, 48, 69, 157, 12);
  fillRect(splitRgba, size, size, 96, 50, 65, 75, 252);
  fillRect(splitRgba, size, size, 96, 128, 65, 75, 252);
  fillRect(splitRgba, size, size, 94, 125, 69, 3, 12);
  for (let y = 48; y < 205; y += 1) {
    for (let x = 94; x < 163; x += 1) splitProb[y * size + x] = 0.94;
  }
  const splitRes = wasm.extractTightBubbleBoundsClipped({
    probSticker: splitProb,
    guideRgba: splitRgba,
    size,
    isDarkBubble: 0,
    tapX: 128,
    tapY: 86,
  });
  assert.ok(splitRes && splitRes.area >= 24);
  assert.ok(splitRes.cleanedSticker[86 * size + 128] > 0.9, 'top target bubble must stay intact');
  assert.equal(splitRes.cleanedSticker[166 * size + 128], 0, 'exterior-touching divider must never be exempted by Patch #3');
});

test('v4.4.2 R1 FastROI 280/720/0.65 & physBt vs innerRoiBt split gating', async () => {
  const wasm = await getWasm();
  const { computeLocalRegionBounds } = await servicePromise;

  // 1. Default ratio = 0.65 and 280/720 bounds check.
  const bDefault = computeLocalRegionBounds(700, 1000, 1400, 2000, 280, 720);
  assert.deepEqual(bDefault, { sx: 0, sy: 280, sw: 1400, sh: 1440 });
  const bSmall = computeLocalRegionBounds(400, 500, 800, 1000, 280, 720, 0.65);
  assert.deepEqual(bSmall, { sx: 0, sy: 0, sw: 800, sh: 1000 });

  // Helper to embed a 500x500 ROI patch inside a 1400x2000 page at (ox, oy) so C++ derives exact physBt vs innerRoiBt.
  const embedPatch = (patchRgba, patchW, patchH, fullW, fullH, ox, oy) => {
    const full = createImage(fullW, fullH, 175);
    for (let y = 0; y < patchH; y += 1) {
      const srcOff = y * patchW * 4;
      const dstOff = ((oy + y) * fullW + ox) * 4;
      full.set(patchRgba.subarray(srcOff, srcOff + patchW * 4), dstOff);
    }
    return { width: fullW, height: fullH, rgba: full };
  };

  // 2. Tall speech bubble clipped at BOTH top & bottom of an interior FastROI (innerRoiBt = 12, physBt = 0):
  {
    const roiW = 500;
    const roiH = 500;
    const rgba = createImage(roiW, roiH, 175);
    fillRect(rgba, roiW, roiH, 160, 0, 180, roiH, 252);
    fillRect(rgba, roiW, roiH, 154, 0, 6, roiH, 10);
    fillRect(rgba, roiW, roiH, 340, 0, 6, roiH, 10);
    drawText(rgba, roiW, roiH, 250, 250, 4, 8, 10);

    const interiorPage = embedPatch(rgba, roiW, roiH, 1400, 2000, 450, 750);
    const admitted = wasmDetectBubbles(wasm, interiorPage, {
      enableBanding: false,
      roiX: 450,
      roiY: 750,
      roiW,
      roiH,
    });
    assert.equal(
      admitted.length,
      1,
      `R1: top+bottom FastROI-clipped speech bubble must be admitted under interior ROI (physBt=0), got ${JSON.stringify(admitted)}`,
    );

    const rejectedPhys = wasmDetectBubbles(wasm, { width: roiW, height: roiH, rgba }, { enableBanding: false });
    assert.deepEqual(
      rejectedPhys,
      [],
      'physical page edge 5-gate must STILL reject top+bottom spanning strip when all 4 edges are physical',
    );
  }

  // 3. Negative R1 innerRoiBt guards: textless white background & single-symbol noise MUST be rejected!
  {
    const roiW = 500;
    const roiH = 500;

    // 3a. Textless white artwork strip clipped by bottom ROI edge -> REJECT even if allowSilent=true!
    const blankRgba = createImage(roiW, roiH, 175);
    fillRect(blankRgba, roiW, roiH, 160, 100, 180, 400, 252);
    fillRect(blankRgba, roiW, roiH, 154, 94, 192, 6, 10);
    fillRect(blankRgba, roiW, roiH, 154, 94, 6, 406, 10);
    fillRect(blankRgba, roiW, roiH, 340, 94, 6, 406, 10);
    const blankPage = embedPatch(blankRgba, roiW, roiH, 1400, 2000, 450, 750);
    assert.deepEqual(
      wasmDetectBubbles(wasm, blankPage, { enableBanding: false, roiX: 450, roiY: 750, roiW, roiH, allowSilent: true }),
      [],
      'R1: textless background touching innerRoiBt must NEVER pass (even with allowSilent=true)',
    );

    // 3b. Single centered symbol inside innerRoiBt-clipped region -> REJECT!
    const oneSymRgba = new Uint8ClampedArray(blankRgba);
    fillRect(oneSymRgba, roiW, roiH, 242, 298, 16, 4, 10);
    const oneSymPage = embedPatch(oneSymRgba, roiW, roiH, 1400, 2000, 450, 750);
    assert.deepEqual(
      wasmDetectBubbles(wasm, oneSymPage, { enableBanding: false, roiX: 450, roiY: 750, roiW, roiH }),
      [],
      'R1: single-symbol noise in innerRoiBt region must be rejected',
    );

    // 3c. Full-ROI 4-side sweep with text -> REJECT!
    const sweepRgba = createImage(roiW, roiH, 252);
    drawText(sweepRgba, roiW, roiH, 250, 250, 4, 4, 10);
    const sweepPage = embedPatch(sweepRgba, roiW, roiH, 1400, 2000, 450, 750);
    assert.deepEqual(
      wasmDetectBubbles(wasm, sweepPage, { enableBanding: false, roiX: 450, roiY: 750, roiW, roiH }),
      [],
      'R1: 4-side spanning white background sweep must be rejected',
    );
  }
});

test('v4.4.2 R1 mixed border touch (physBt !== 0 && innerRoiBt !== 0) enforces physBt 5-gate instead of innerRoiBt branch', async () => {
  const wasm = await getWasm();
  const roiW = 500;
  const roiH = 500;

  const embedAt = (patchRgba, fullW, fullH, ox, oy) => {
    const full = createImage(fullW, fullH, 175);
    for (let y = 0; y < roiH; y += 1) {
      const srcOff = y * roiW * 4;
      const dstOff = ((oy + y) * fullW + ox) * 4;
      full.set(patchRgba.subarray(srcOff, srcOff + roiW * 4), dstOff);
    }
    return { width: fullW, height: fullH, rgba: full };
  };

  // 1. Span cap: h = 370 (0.74 * roiH, strictly > 0.62 physBt cap and <= 0.86 innerRoiBt cap).
  {
    const rgba = createImage(roiW, roiH, 175);
    const bw = 180;
    const bh = 370;
    const topY = roiH - bh;
    fillRect(rgba, roiW, roiH, 0, topY, bw, bh, 252);
    fillRect(rgba, roiW, roiH, 0, topY - 6, bw + 6, 6, 10);
    fillRect(rgba, roiW, roiH, bw, topY - 6, 6, bh + 6, 10);
    drawText(rgba, roiW, roiH, Math.round(bw / 2), topY + Math.round(bh / 2), 4, 6, 10);

    const pureInner = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 450, 750), {
      enableBanding: false,
      roiX: 450,
      roiY: 750,
      roiW,
      roiH,
    });
    assert.equal(
      pureInner.length,
      1,
      `baseline: h=0.74*roiH left+bottom bubble must pass pure innerRoiBt (<= 0.86), got ${JSON.stringify(pureInner)}`,
    );

    const mixedPhys = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 0, 750), {
      enableBanding: false,
      roiX: 0,
      roiY: 750,
      roiW,
      roiH,
    });
    assert.deepEqual(
      mixedPhys,
      [],
      'mixed touch (physBt=1, innerRoiBt=8) must enforce physBt 5-gate h <= 0.62*height and reject h=0.74*roiH',
    );
  }

  // 2. Solidity cap: L-shaped component touching left+bottom with h=240<=0.62*roiH, w=240, solidity ~= 0.36.
  {
    const rgba = createImage(roiW, roiH, 175);
    const arm = 48;
    const span = 240;
    const topY = roiH - span;
    const botArmTop = roiH - arm;
    fillRect(rgba, roiW, roiH, 0, topY - 6, arm + 6, span + 6, 10);
    fillRect(rgba, roiW, roiH, 0, botArmTop - 6, span + 6, arm + 6, 10);
    fillRect(rgba, roiW, roiH, 0, topY, arm, span, 252);
    fillRect(rgba, roiW, roiH, 0, botArmTop, span, arm, 252);
    drawText(rgba, roiW, roiH, 24, 340, 1, 4, 10);
    drawText(rgba, roiW, roiH, 140, 476, 4, 1, 10);

    const pureInner = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 450, 750), {
      enableBanding: false,
      roiX: 450,
      roiY: 750,
      roiW,
      roiH,
      scoreThreshold: 0.36,
    });
    assert.equal(
      pureInner.length,
      1,
      `baseline: solidity~=0.36 L-shape touching left+bottom must pass pure innerRoiBt (>= 0.30), got ${JSON.stringify(pureInner)}`,
    );

    const mixedPhys = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 0, 750), {
      enableBanding: false,
      roiX: 0,
      roiY: 750,
      roiW,
      roiH,
      scoreThreshold: 0.36,
    });
    assert.deepEqual(
      mixedPhys,
      [],
      'mixed touch (physBt=1, innerRoiBt=8) must enforce physBt 5-gate solidity >= 0.42 and reject solidity~=0.36',
    );
  }

  // 3. Text gate branch parity: compact bright single-glyph bleed bubble touching left+bottom.
  {
    const rgba = createImage(roiW, roiH, 175);
    const bw = 180;
    const bh = 220;
    const topY = roiH - bh;
    for (let y = topY - 6; y < roiH; y += 1) {
      for (let x = 0; x < bw + 6; x += 1) {
        const nx = x / bw;
        const ny = (roiH - 1 - y) / bh;
        const d2 = nx * nx + ny * ny;
        const p = (y * roiW + x) * 4;
        if (d2 <= 1.0) {
          rgba[p] = 252;
          rgba[p + 1] = 252;
          rgba[p + 2] = 252;
        } else if (d2 <= 1.09) {
          rgba[p] = 10;
          rgba[p + 1] = 10;
          rgba[p + 2] = 10;
        }
      }
    }
    fillRect(rgba, roiW, roiH, 76, 388, 12, 14, 10);

    const pureInnerSingle = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 450, 750), {
      enableBanding: false,
      roiX: 450,
      roiY: 750,
      roiW,
      roiH,
    });
    assert.deepEqual(
      pureInnerSingle,
      [],
      'pure innerRoiBt (physBt=0, innerRoiBt=9) must reject single-symbol bubble',
    );

    const mixedPhysSingle = wasmDetectBubbles(wasm, embedAt(rgba, 1400, 2000, 0, 750), {
      enableBanding: false,
      roiX: 0,
      roiY: 750,
      roiW,
      roiH,
    });
    assert.equal(
      mixedPhysSingle.length,
      1,
      `mixed touch (physBt=1, innerRoiBt=8) must take physBt 5-gate branch and admit valid bright single-glyph bleed bubble, got ${JSON.stringify(mixedPhysSingle)}`,
    );
  }
});

test('v4.5.0-rc R2-hardening gentle seed pull (0.70/0.30) & R6 tightened wallMargin 3/4/5 + anchored 1.42x / dual-wall 1.52x + 40% bubbleCenter re-centering (256, 320 & 384)', async () => {
  const wasm = await getWasm();
  const {
    computeNaturalStickerRoi,
    detectInnerWallHit,
    computeExpandedNaturalStickerRoi,
    renderNaturalBubbleSticker,
  } = await stickerPromise;

  const pageW = 1000;
  const pageH = 1400;

  // 1. R2-hardening: normal bubble tap inside rect pulls seed 30% toward bubbleCenter (0.70*tap + 0.30*center).
  const rect = { x: 200, y: 300, w: 200, h: 160 }; // center = (300, 380)
  const tapInside = { x: 220, y: 320 };
  const roiInside = computeNaturalStickerRoi(rect, pageW, pageH, tapInside);
  const expectedSeedX = 0.7 * 220 + 0.3 * 300; // 244
  const expectedSeedY = 0.7 * 320 + 0.3 * 380; // 338
  const actualSeedX = roiInside.roiX + (roiInside.tapModelX / 256) * roiInside.roiSpan;
  const actualSeedY = roiInside.roiY + (roiInside.tapModelY / 256) * roiInside.roiSpan;
  assert.ok(Math.abs(actualSeedX - expectedSeedX) < 1e-3, `seedX mismatch: ${actualSeedX} vs ${expectedSeedX}`);
  assert.ok(Math.abs(actualSeedY - expectedSeedY) < 1e-3, `seedY mismatch: ${actualSeedY} vs ${expectedSeedY}`);
  assert.equal(roiInside.bubbleCenterX, 300);
  assert.equal(roiInside.bubbleCenterY, 380);

  // Tap slightly outside rect within margin -> keeps raw tapPoint.
  const tapMargin = { x: 190, y: 380 };
  const roiMargin = computeNaturalStickerRoi(rect, pageW, pageH, tapMargin);
  const marginSeedX = roiMargin.roiX + (roiMargin.tapModelX / 256) * roiMargin.roiSpan;
  assert.ok(Math.abs(marginSeedX - 190) < 1e-3, `margin tap should stay at 190, got ${marginSeedX}`);

  // Tap farther than margin outside normal rect -> falls back to bubble.center (300, 380).
  const tapFar = { x: 120, y: 200 };
  const roiFar = computeNaturalStickerRoi(rect, pageW, pageH, tapFar);
  const farSeedX = roiFar.roiX + (roiFar.tapModelX / 256) * roiFar.roiSpan;
  const farSeedY = roiFar.roiY + (roiFar.tapModelY / 256) * roiFar.roiSpan;
  assert.ok(Math.abs(farSeedX - 300) < 1e-3, `far-outside tap must fall back to bubbleCenterX=300, got ${farSeedX}`);
  assert.ok(Math.abs(farSeedY - 380) < 1e-3, `far-outside tap must fall back to bubbleCenterY=380, got ${farSeedY}`);

  // Giant candidate: tap inside giant box keeps raw tapPoint.
  const giantRect = { x: 100, y: 200, w: 760, h: 600 };
  const giantTap = { x: 240, y: 360 };
  const roiGiant = computeNaturalStickerRoi(giantRect, pageW, pageH, giantTap);
  const giantSeedX = roiGiant.roiX + (roiGiant.tapModelX / 256) * roiGiant.roiSpan;
  const giantSeedY = roiGiant.roiY + (roiGiant.tapModelY / 256) * roiGiant.roiSpan;
  assert.ok(Math.abs(giantSeedX - giantTap.x) < 1e-3, `giant candidate seedX must keep raw tap ${giantTap.x}, got ${giantSeedX}`);
  assert.ok(Math.abs(giantSeedY - giantTap.y) < 1e-3, `giant candidate seedY must keep raw tap ${giantTap.y}, got ${giantSeedY}`);

  // 2. R6 tightened inner-wall threshold (wallMargin = 3@256, 4@320, 5@384).
  const baseRoi = {
    roiX: 300,
    roiY: 400,
    roiSpan: 200,
    hdX: 300,
    hdY: 400,
    hdW: 200,
    hdH: 200,
    tapModelX: 128,
    tapModelY: 128,
    modelSize: 256,
    pageWidth: pageW,
    pageHeight: pageH,
    bubbleCenterX: 460,
    bubbleCenterY: 540,
  };
  assert.equal(detectInnerWallHit({ minX: 4, minY: 4, maxX: 251, maxY: 251 }, baseRoi, pageW, pageH, 256).hit, false);
  const edgeHit256 = detectInnerWallHit({ minX: 3, minY: 3, maxX: 252, maxY: 252 }, baseRoi, pageW, pageH, 256);
  assert.deepEqual(edgeHit256, { hit: true, left: true, right: true, top: true, bottom: true });
  // For modelSize = 320, wallMargin = floor(3*320/256 + 0.5) = 4 -> minX <= 4 / maxX >= 315.
  assert.equal(detectInnerWallHit({ minX: 5, minY: 5, maxX: 314, maxY: 314 }, baseRoi, pageW, pageH, 320).hit, false);
  const edgeHit320 = detectInnerWallHit({ minX: 4, minY: 4, maxX: 315, maxY: 315 }, baseRoi, pageW, pageH, 320);
  assert.deepEqual(edgeHit320, { hit: true, left: true, right: true, top: true, bottom: true });
  // For modelSize = 384, wallMargin = floor(3*384/256 + 0.5) = 5 -> minX <= 5 / maxX >= 378.
  assert.equal(detectInnerWallHit({ minX: 6, minY: 6, maxX: 377, maxY: 377 }, baseRoi, pageW, pageH, 384).hit, false);
  const edgeHit384 = detectInnerWallHit({ minX: 5, minY: 5, maxX: 378, maxY: 378 }, baseRoi, pageW, pageH, 384);
  assert.deepEqual(edgeHit384, { hit: true, left: true, right: true, top: true, bottom: true });

  // 3. R6 single-wall hit -> 1.42x span & non-hit mask edge anchored at maskLeft - 0.14 * oldSpan!
  const singleRightBounds = { minX: 64, minY: 40, maxX: 253, maxY: 200 }; // maskLeftNat = 300 + (64/256)*200 = 350
  const expSingle = computeExpandedNaturalStickerRoi(baseRoi, singleRightBounds, pageW, pageH, { x: 460, y: 540 }, 256);
  assert.ok(expSingle);
  assert.equal(expSingle.roiSpan, Math.round(200 * 1.42)); // 284
  // targetCx = 350 - 0.14 * 200 + 142 = 464
  const expSingleCx = expSingle.roiX + expSingle.roiSpan * 0.5;
  assert.ok(Math.abs(expSingleCx - 464) <= 1, `R6 single-wall anchored center expected 464, got ${expSingleCx}`);

  // 4. R6 opposite-wall hit (left && right) -> 1.52x span & 40% re-centering toward bubbleCenter!
  const oppXBounds = { minX: 2, minY: 60, maxX: 253, maxY: 190 };
  const expOppWithCenter = computeExpandedNaturalStickerRoi(baseRoi, oppXBounds, pageW, pageH, { x: 460, y: 540 }, 256);
  assert.ok(expOppWithCenter);
  assert.equal(expOppWithCenter.roiSpan, Math.round(200 * 1.52)); // 304
  const expOppCx = expOppWithCenter.roiX + expOppWithCenter.roiSpan * 0.5;
  assert.ok(Math.abs(expOppCx - 424) <= 1, `R6 opposite-wall 40% pull expected 424, got ${expOppCx}`);

  // Explicit null bubbleCenter -> keeps oldCx = 400.
  const expOppNoCenter = computeExpandedNaturalStickerRoi(baseRoi, oppXBounds, pageW, pageH, null, 256);
  assert.ok(expOppNoCenter);
  assert.equal(expOppNoCenter.roiSpan, Math.round(200 * 1.52));
  assert.ok(Math.abs(expOppNoCenter.roiX + expOppNoCenter.roiSpan * 0.5 - 400) <= 1);

  // 5. Verify renderNaturalBubbleSticker Pass-1 opposite-wall hit returns R6 1.52x + 40% pull expandRoi + stage3 metrics!
  const modelRgba = createImage(256, 256, 250);
  const probHitBothX = new Float32Array(256 * 256);
  for (let y = 70; y <= 186; y += 1) {
    for (let x = 2; x <= 253; x += 1) probHitBothX[y * 256 + x] = 0.92;
  }
  const pass1 = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: modelRgba,
      hdPixelWidth: 256,
      hdPixelHeight: 256,
      roi: baseRoi,
      bubbleKind: 'white',
      cachedProbSticker: probHitBothX,
      cachedGridSize: 256,
      cachedUsedNeural: true,
      allowExpand: true,
      shadowEnabled: false,
    },
    wasm,
  );
  assert.ok(pass1 && pass1.expandRoi, 'Pass-1 hitting left+right inner walls must return expandRoi');
  assert.equal(pass1.expandRoi.roiSpan, Math.round(200 * 1.52));
  assert.ok(typeof pass1.stage3EffArea === 'number' && pass1.stage3EffArea > 0, 'expandRoi pass must report stage3EffArea');
  assert.ok(typeof pass1.stage3Aspect === 'number' && pass1.stage3Aspect >= 1.5, 'expandRoi pass must report stage3Aspect');
  assert.ok(pass1.tightNaturalRect.w > 150 && pass1.tightNaturalRect.h < 130, 'expandRoi pass must report real tightNaturalRect');
  const pass1ExpCx = pass1.expandRoi.roiX + pass1.expandRoi.roiSpan * 0.5;
  assert.ok(Math.abs(pass1ExpCx - 424) <= 1, `renderNaturalBubbleSticker must forward bubbleCenter to 1.52x R6 expand, got ${pass1ExpCx}`);
});

test('v4.4.3 Wave 2B hardware admission gate (isBubbleZoomHardwareSupported): WASM SIMD128 probe, Worker, OffscreenCanvas/createImageBitmap, and deviceMemory >= 2', async () => {
  const {
    WASM_SIMD128_PROBE_BYTES,
    MIN_BUBBLE_DEVICE_MEMORY_GB,
    BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE,
    isBubbleZoomHardwareSupported,
  } = await typesPromise;

  assert.equal(WASM_SIMD128_PROBE_BYTES.byteLength, 31, 'standard 128-bit WASM SIMD probe byte length');
  assert.equal(MIN_BUBBLE_DEVICE_MEMORY_GB, 2);
  assert.match(BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE, /WebAssembly SIMD/);

  const baseSupportedEnv = {
    WebAssembly,
    Worker: class FakeWorker {},
    OffscreenCanvas: class FakeOffscreen {},
    createImageBitmap: undefined,
    navigator: { deviceMemory: 4 },
  };
  assert.equal(isBubbleZoomHardwareSupported(baseSupportedEnv), true, 'SIMD + Worker + OffscreenCanvas + 4GB RAM must pass');
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, OffscreenCanvas: undefined, createImageBitmap: () => {} }),
    true,
    'createImageBitmap without OffscreenCanvas must pass',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, navigator: {} }),
    true,
    'browsers omitting navigator.deviceMemory (e.g. Safari/Firefox) must pass',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, navigator: { deviceMemory: 2 } }),
    true,
    'deviceMemory === 2 GB boundary must pass',
  );

  // Hard rejections:
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, WebAssembly: undefined }),
    false,
    'missing WebAssembly must fail',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, WebAssembly: { validate: () => false } }),
    false,
    'WebAssembly.validate returning false (no SIMD128) must fail',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({
      ...baseSupportedEnv,
      WebAssembly: {
        validate: () => {
          throw new Error('CSP / wasm blocked');
        },
      },
    }),
    false,
    'throwing WebAssembly.validate must safely return false',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, Worker: undefined }),
    false,
    'missing Worker must fail',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, OffscreenCanvas: undefined, createImageBitmap: undefined }),
    false,
    'missing both OffscreenCanvas and createImageBitmap must fail',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, navigator: { deviceMemory: 1 } }),
    false,
    'deviceMemory = 1 (< 2 GB) must fail',
  );
  assert.equal(
    isBubbleZoomHardwareSupported({ ...baseSupportedEnv, navigator: { deviceMemory: 0.5 } }),
    false,
    'deviceMemory = 0.5 (< 2 GB) must fail',
  );
});

test('v4.4.3 Wave 2B dynamic .mabm header parser & WASM loader support both arch=2 (256, 1-head) and arch=3 (256/320, 1/2-head) and reject invalid headers', async () => {
  const {
    MABM_HEADER_BYTES,
    computeArch3MabmParamCounts,
    parseMabmHeader,
  } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));

  // Verify real shipped arch=5 3-head W8A8 dual-tier models: Web v5-Fast-320 v4 (1.04 MiB) & Android v5-Unified-22 (1.48 MiB).
  const realModel = fs.readFileSync(MABM_PATH);
  const realU8 = new Uint8Array(realModel.buffer, realModel.byteOffset, realModel.byteLength);
  const realInfo = parseMabmHeader(realU8);
  assert.ok(realInfo);
  assert.equal(realInfo.archId, 5);
  assert.equal(realInfo.inputSize, 320);
  assert.equal(realInfo.inChannels, 5);
  assert.equal(realInfo.outChannels, 3);
  assert.equal(realInfo.quantMode, 2);
  assert.equal(realInfo.expectedBytes, 1089294);
  assert.equal(realInfo.crc32.toString(16).padStart(8, '0'), '409bf368');

  const androidMabmPath = path.join(repo, 'android/app/src/standard/assets/bubble_micro_unet_v2.mabm');
  const androidModel = fs.readFileSync(androidMabmPath);
  const androidU8 = new Uint8Array(androidModel.buffer, androidModel.byteOffset, androidModel.byteLength);
  const androidInfo = parseMabmHeader(androidU8);
  assert.ok(androidInfo);
  assert.equal(androidInfo.archId, 5);
  assert.equal(androidInfo.inputSize, 384);
  assert.equal(androidInfo.inChannels, 5);
  assert.equal(androidInfo.outChannels, 3);
  assert.equal(androidInfo.quantMode, 2);
  assert.equal(androidInfo.expectedBytes, 1551704);
  assert.equal(androidInfo.crc32.toString(16).padStart(8, '0'), '44e353a8');

  // Verify backward-compatible synthetic arch=2 (256, 1-head, 221,508 B) still parses & loads cleanly.
  const synthArch2 = new Uint8Array(221508);
  synthArch2[0] = 0x4d;
  synthArch2[1] = 0x41;
  synthArch2[2] = 0x42;
  synthArch2[3] = 0x4d;
  const v2View = new DataView(synthArch2.buffer);
  v2View.setUint32(4, 2, true);
  v2View.setUint32(8, 2, true);
  v2View.setUint32(12, 256, true);
  v2View.setUint32(16, 106512, true);
  v2View.setUint32(20, 2105, true);
  v2View.setUint32(24, wasm.crc32(synthArch2.subarray(MABM_HEADER_BYTES)) >>> 0, true);
  const v2Info = parseMabmHeader(synthArch2);
  assert.ok(v2Info);
  assert.equal(v2Info.archId, 2);
  assert.equal(v2Info.inputSize, 256);
  assert.equal(v2Info.outChannels, 1);
  assert.equal(v2Info.expectedBytes, 221508);
  assert.deepEqual(wasm.loadModel(synthArch2), {
    loaded: true,
    inputSize: 256,
    inChannels: 4,
    outChannels: 1,
    archId: 2,
  });
  wasm.freeModel();

  const buildSyntheticArch3 = ({
    inputSize,
    c0 = 16,
    c1 = 24,
    c2 = 48,
    c3 = 96,
    cb = 128,
    nBot = 3,
    cr = 24,
    outChannels = 2,
    extraReserved = 0,
    byteDelta = 0,
  }) => {
    const counts = computeArch3MabmParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels);
    assert.ok(counts, 'valid arch=3 channel spec must compute param counts');
    const totalBytes = counts.fileBytes + byteDelta;
    const buf = new Uint8Array(totalBytes);
    buf[0] = 0x4d;
    buf[1] = 0x41;
    buf[2] = 0x42;
    buf[3] = 0x4d;
    const view = new DataView(buf.buffer);
    view.setUint32(4, 2, true); // version
    view.setUint32(8, 3, true); // arch = 3
    view.setUint32(12, inputSize, true);
    view.setUint32(16, counts.weightCount, true);
    view.setUint32(20, counts.biasCount, true);
    view.setUint16(28, c0, true);
    view.setUint16(30, c1, true);
    view.setUint16(32, c2, true);
    view.setUint16(34, c3, true);
    view.setUint16(36, cb, true);
    view.setUint16(38, nBot, true);
    view.setUint16(40, cr, true);
    view.setUint16(42, outChannels, true);
    if (extraReserved) buf[52] = extraReserved;
    const crc = wasm.crc32(buf.subarray(MABM_HEADER_BYTES));
    view.setUint32(24, crc, true);
    return { buf, counts };
  };

  // Valid arch=3 (320x320, dual-head outChannels=2, nBot=4) -> both TS header parser AND real bubble_core.wasm load it!
  const v3Dual = buildSyntheticArch3({ inputSize: 320, nBot: 4, outChannels: 2 });
  const parsedDual = parseMabmHeader(v3Dual.buf);
  assert.ok(parsedDual, 'valid arch=3 320x320 dual-head .mabm header must parse');
  assert.equal(parsedDual.archId, 3);
  assert.equal(parsedDual.inputSize, 320);
  assert.equal(parsedDual.outChannels, 2);
  assert.equal(parsedDual.weightCount, v3Dual.counts.weightCount);
  assert.equal(parsedDual.biasCount, v3Dual.counts.biasCount);
  const wasmLoadedDual = wasm.loadModel(v3Dual.buf);
  assert.deepEqual(wasmLoadedDual, { loaded: true, inputSize: 320, inChannels: 4, outChannels: 2, archId: 3 });
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), 0, 'freeModel must reclaim all arch=3 WASM memory');

  // Valid arch=3 (256x256, single-head, nBot=3)
  const v3Single = buildSyntheticArch3({ inputSize: 256, nBot: 3, outChannels: 1 });
  assert.equal(parseMabmHeader(v3Single.buf)?.inputSize, 256);
  assert.equal(parseMabmHeader(v3Single.buf)?.outChannels, 1);

  // Rejects non-zero reserved tail bytes [44..63] or byte-length mismatch.
  assert.equal(
    parseMabmHeader(buildSyntheticArch3({ inputSize: 320, outChannels: 2, extraReserved: 1 }).buf),
    null,
    'non-zero reserved bytes in header[44..63] must reject',
  );
  assert.equal(
    parseMabmHeader(buildSyntheticArch3({ inputSize: 320, outChannels: 2, byteDelta: -4 }).buf),
    null,
    'truncated arch=3 buffer must reject',
  );
  assert.equal(computeArch3MabmParamCounts(16, 24, 48, 96, 128, 2, 24, 2), null, 'arch=3 rejects nBot=2');
  assert.equal(computeArch3MabmParamCounts(16, 24, 48, 96, 128, 3, 24, 3), null, 'arch=3 rejects outChannels=3');
});

test('v4.4.3 Wave 2B session circuit breaker (WasmOomError & 2 consecutive timeouts) short-circuits with 0 Worker spawns', async () => {
  const { WasmOomError, isWasmOomError } = await wasmPromise;
  const {
    MAX_CONSECUTIVE_STICKER_TIMEOUTS,
    canUseBubbleMagnifier,
    isBubbleSessionCircuitBroken,
    getBubbleSessionCircuitReason,
    tripBubbleSessionCircuitBreaker,
    recordStickerRenderOutcome,
    resetBubbleSessionCircuitBreakerForTests,
    detectForImage,
    detectClickCandidateSync,
    renderNaturalStickerForImage,
  } = await servicePromise;

  const restoreHardware = installMockHardwareGlobals();
  let workerSpawns = 0;
  globalThis.Worker = class CountingWorker {
    constructor() {
      workerSpawns += 1;
    }
    postMessage() {}
    terminate() {}
  };

  try {
    assert.equal(MAX_CONSECUTIVE_STICKER_TIMEOUTS, 2);
    assert.equal(isWasmOomError(new WasmOomError('oom')), true);
    assert.equal(isWasmOomError(new Error('normal')), false);

    resetBubbleSessionCircuitBreakerForTests();
    assert.equal(canUseBubbleMagnifier(), true);
    assert.equal(isBubbleSessionCircuitBroken(), false);

    // 1 timeout followed by 1 success resets consecutive counter (must NOT trip!).
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), false);
    recordStickerRenderOutcome(false);
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), false);

    // 2nd consecutive timeout trips session circuit breaker!
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), true);
    assert.equal(getBubbleSessionCircuitReason(), 'consecutive-sticker-timeout');
    assert.equal(canUseBubbleMagnifier(), false);

    // Once broken, all service calls short-circuit immediately with 0 Worker spawns!
    const fakeImg = { complete: true, naturalWidth: 400, naturalHeight: 600, src: 'blob:x' };
    assert.deepEqual(await detectForImage(fakeImg), []);
    assert.equal(detectClickCandidateSync(fakeImg, 100, 100, 'rtl'), null);
    assert.equal(
      await renderNaturalStickerForImage(fakeImg, { bubbleRect: { x: 10, y: 10, w: 80, h: 80 } }),
      null,
    );
    assert.equal(workerSpawns, 0, 'broken circuit breaker must spawn 0 Workers');

    // Explicit OOM trip sets wasm-oom reason.
    resetBubbleSessionCircuitBreakerForTests();
    tripBubbleSessionCircuitBreaker('wasm-oom');
    assert.equal(isBubbleSessionCircuitBroken(), true);
    assert.equal(getBubbleSessionCircuitReason(), 'wasm-oom');
  } finally {
    resetBubbleSessionCircuitBreakerForTests();
    restoreHardware();
  }
});

test('v4.4.3 Wave 2B R6 runR6StickerHopLoop caps at 2 hops and preserves previous valid hop when hop 2 fails', async () => {
  const { runR6StickerHopLoop } = await servicePromise;
  const { MAX_WALL_HIT_EXPANSION_HOPS } = await stickerPromise;
  assert.equal(MAX_WALL_HIT_EXPANSION_HOPS, 2);

  const mkRoi = (span) => ({
    roiX: 100,
    roiY: 100,
    roiSpan: span,
    hdX: 100,
    hdY: 100,
    hdW: span,
    hdH: span,
    tapModelX: 128,
    tapModelY: 128,
    modelSize: 256,
  });
  const mkSticker = (tag) => ({
    rgbaBuffer: new ArrayBuffer(4),
    width: tag,
    height: tag,
    tightWidth: tag,
    tightHeight: tag,
    padLeft: 0,
    padTop: 0,
    padRight: 0,
    padBottom: 0,
    tightNaturalRect: { x: 0, y: 0, w: tag, h: tag },
    usedNeuralModel: true,
  });

  // Case 1: Hop 0 expands -> Hop 1 (slender elongated strip aspect >= 2.2) expands -> Hop 2 renders (max 2 expansions, allowExpand=false on 3rd pass).
  {
    const calls = [];
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        calls.push({ span: roi.roiSpan, allowExpand });
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 8000, stage3Aspect: 2.3, tightNaturalRect: { x: 100, y: 100, w: 60, h: 138 } };
        }
        if (roi.roiSpan === 284 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(403), stage3EffArea: 12000, stage3Aspect: 2.6, tightNaturalRect: { x: 100, y: 100, w: 70, h: 182 } };
        }
        return { kind: 'rendered', sticker: mkSticker(roi.roiSpan), stage3EffArea: 16000, stage3Aspect: 2.8, tightNaturalRect: { x: 100, y: 100, w: 72, h: 202 } };
      },
      () => false,
    );
    assert.equal(res?.width, 403);
    assert.deepEqual(calls, [
      { span: 200, allowExpand: true },
      { span: 284, allowExpand: true },
      { span: 403, allowExpand: false },
    ]);
  }

  // Case 2: Hop 0 expands -> Hop 1 (elongated strip) expands -> Hop 2 REJECTS Stage-3 -> falls back cleanly to Hop 1 (284) instead of null!
  {
    const calls = [];
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        calls.push({ span: roi.roiSpan, allowExpand });
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 8000, stage3Aspect: 2.3, tightNaturalRect: { x: 100, y: 100, w: 60, h: 138 } };
        }
        if (roi.roiSpan === 284 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(403), stage3EffArea: 12000, stage3Aspect: 2.6, tightNaturalRect: { x: 100, y: 100, w: 70, h: 182 } };
        }
        if (roi.roiSpan === 403) return { kind: 'rejected' };
        return { kind: 'rendered', sticker: mkSticker(roi.roiSpan), stage3EffArea: 12000, stage3Aspect: 2.6 };
      },
      () => false,
    );
    assert.equal(res?.width, 284, 'hop 2 failure must preserve hop 1 valid prediction instead of dropping popup');
    assert.deepEqual(calls, [
      { span: 200, allowExpand: true },
      { span: 284, allowExpand: true },
      { span: 403, allowExpand: false },
      { span: 284, allowExpand: false },
    ]);
  }

  // Case 3: Hop 0 rejects immediately (no previous valid hop) -> returns null.
  {
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async () => ({ kind: 'rejected' }),
      () => false,
    );
    assert.equal(res, null);
  }
});

test('v4.5.0-rc R8-c single-tap neural-gated Tier-2 rescue enforces score >= 0.34, strict interior hit (0px tolerance), and rejects 0.20 Tier-3 fallback', async () => {
  const {
    SINGLE_TAP_TIER2_RESCUE_MIN_SCORE,
    evaluateSingleTapTier2RescueCandidate,
  } = await servicePromise;
  assert.equal(SINGLE_TAP_TIER2_RESCUE_MIN_SCORE, 0.34);

  const readyGate = {
    displayStyle: 'natural_sticker',
    wasmReady: true,
    unetReady: true,
    circuitBroken: false,
    toleranceNatural: 24,
  };
  const tier1 = { rect: { x: 100, y: 100, w: 120, h: 90 }, kind: 'local', score: 0.48, textDensity: 0 };
  const tier2 = { rect: { x: 100, y: 100, w: 120, h: 90 }, kind: 'local', score: 0.34, textDensity: 0 };
  const belowMin = { rect: { x: 100, y: 100, w: 120, h: 90 }, kind: 'local', score: 0.33, textDensity: 0 };
  const tier3Fallback = { rect: { x: 100, y: 100, w: 120, h: 90 }, kind: 'local', score: 0.20, textDensity: 0 };

  assert.equal(evaluateSingleTapTier2RescueCandidate(tier1, 160, 145, readyGate), tier1, 'Tier-1 (>=0.34) interior admitted');
  assert.equal(evaluateSingleTapTier2RescueCandidate(tier2, 160, 145, readyGate), tier2, 'exact 0.34 threshold interior admitted');
  assert.equal(evaluateSingleTapTier2RescueCandidate(tier2, 100, 145, readyGate), tier2, 'exact border (borderDistance=0) admitted');
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(belowMin, 160, 145, readyGate),
    null,
    'score 0.33 (< 0.34) MUST be hard-rejected',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier2, 98, 145, readyGate),
    null,
    '2px outside border MUST be hard-rejected even when toleranceNatural=24 is passed',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier3Fallback, 160, 145, readyGate),
    null,
    'Tier-3 0.20 blank-area fallback MUST be hard-rejected',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier2, 160, 145, { ...readyGate, displayStyle: 'classic_card' }),
    null,
    'classic_card mode must not trigger R8-c Tier-2 rescue',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier2, 160, 145, { ...readyGate, unetReady: false }),
    null,
    'missing .mabm neural model must disable R8-c Tier-2 rescue',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier2, 160, 145, { ...readyGate, circuitBroken: true }),
    null,
    'tripped circuit breaker must disable R8-c Tier-2 rescue',
  );
  assert.equal(
    evaluateSingleTapTier2RescueCandidate(tier2, 300, 300, readyGate),
    null,
    'candidate outside tap box must be rejected',
  );
});

test('v4.4.3 Wave 2B Rev441-P1-3: stale tapPoint guard on giant box, stepBubble center reset, and committedToken stepping anti-stretch hold', async () => {
  const { computeNaturalStickerRoi } = await stickerPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  // 1. Stale tapPoint far outside a GIANT bubble candidate must NOT pull giant ROI center or seed!
  const giantRect = { x: 200, y: 200, w: 680, h: 640 }; // center = (540, 520), margin = max(16, 128) = 128
  const staleTapFarAway = { x: 20, y: 20 }; // outside [72..1008] x [72..968]!
  const roiStaleGiant = computeNaturalStickerRoi(giantRect, 1000, 1400, staleTapFarAway);
  const giantRoiCx = roiStaleGiant.roiX + roiStaleGiant.roiSpan * 0.5;
  const giantRoiCy = roiStaleGiant.roiY + roiStaleGiant.roiSpan * 0.5;
  assert.ok(Math.abs(giantRoiCx - 540) <= 1, `Rev441-P1-3: stale tapPoint must not pull giant ROI centerX (${giantRoiCx})`);
  assert.ok(Math.abs(giantRoiCy - 520) <= 1, `Rev441-P1-3: stale tapPoint must not pull giant ROI centerY (${giantRoiCy})`);
  const staleSeedX = roiStaleGiant.roiX + (roiStaleGiant.tapModelX / 256) * roiStaleGiant.roiSpan;
  const staleSeedY = roiStaleGiant.roiY + (roiStaleGiant.tapModelY / 256) * roiStaleGiant.roiSpan;
  assert.ok(Math.abs(staleSeedX - 540) <= 1, `Rev441-P1-3: stale tapPoint must fall back seedX to 540, got ${staleSeedX}`);
  assert.ok(Math.abs(staleSeedY - 520) <= 1, `Rev441-P1-3: stale tapPoint must fall back seedY to 520, got ${staleSeedY}`);

  // 2. Extract resolveDisplayedNaturalStickerState & verify stepping keeps geometry/index anchored to committed sticker!
  const { findBubbleAt } = await geometryPromise;
  const remapJs = extractExportedTsFunction(magnifierSrc, 'remapLastValidBubbleIndex');
  const jsFn = extractExportedTsFunction(magnifierSrc, 'resolveDisplayedNaturalStickerState');
  const resolveDisplayedNaturalStickerState = new Function(
    'findBubbleAt',
    `${remapJs}\n${jsFn}\nreturn resolveDisplayedNaturalStickerState;`,
  )(findBubbleAt);

  const bubble0 = { rect: { x: 100, y: 100, w: 120, h: 90 }, kind: 'white', score: 0.9, textDensity: 0 };
  const fake1 = { rect: { x: 500, y: 400, w: 300, h: 100 }, kind: 'white', score: 0.55, textDensity: 0 };
  const bubble2 = { rect: { x: 240, y: 300, w: 140, h: 110 }, kind: 'white', score: 0.88, textDensity: 0 };
  const token = 'classic-cv@wasm-simd-3|page1|800x1200|/p1';
  const committedMetrics0 = {
    key: `${token}:0`,
    token,
    index: 0,
    bubble: bubble0,
    tightNaturalRect: { x: 104, y: 104, w: 112, h: 82 },
    width: 150,
    height: 120,
    tightWidth: 112,
    tightHeight: 82,
    padLeft: 18,
    padTop: 18,
    padRight: 18,
    padBottom: 22,
  };

  // While stepping from valid bubble 0 onto unverified fake candidate 1, popup.index === 1,
  // but Worker has NOT returned sticker for index 1 yet -> display MUST stay anchored on index 0!
  const steppingOverFake = resolveDisplayedNaturalStickerState({
    isNaturalSticker: true,
    popup: { bubbles: [bubble0, fake1, bubble2], index: 1, token },
    committedToken: token,
    stickerMetrics: committedMetrics0,
    lastValidIndex: 0,
    lastValidBubble: bubble0,
  });
  assert.equal(steppingOverFake.isSteppingPending, true);
  assert.equal(steppingOverFake.displayIndex, 0, 'displayIndex must stay anchored to committed index 0 while stepping');
  assert.equal(steppingOverFake.displayBubble, bubble0, 'displayBubble must NOT stretch to fake1 rect');
  assert.equal(steppingOverFake.displayMetrics, committedMetrics0, 'displayMetrics must stay anchored to committedMetrics0');

  // Once Worker commits valid sticker for index 2 (skipping fake1), display advances atomically to index 2!
  const committedMetrics2 = {
    ...committedMetrics0,
    key: `${token}:2`,
    index: 2,
    bubble: bubble2,
    tightNaturalRect: bubble2.rect,
  };
  const settledOn2 = resolveDisplayedNaturalStickerState({
    isNaturalSticker: true,
    popup: { bubbles: [bubble0, fake1, bubble2], index: 2, token },
    committedToken: token,
    stickerMetrics: committedMetrics2,
    lastValidIndex: 2,
    lastValidBubble: bubble2,
  });
  assert.equal(settledOn2.isSteppingPending, false);
  assert.equal(settledOn2.displayIndex, 2);
  assert.equal(settledOn2.displayBubble, bubble2);
  assert.equal(settledOn2.displayMetrics, committedMetrics2);

  // Verify ReaderBubbleMagnifier.tsx wires stepBubble point reset to bubbleCenterPoint & session-keyed canvas!
  assert.match(magnifierSrc, /const\s+setBubbleIndex\s*=\s*useCallback[\s\S]{0,600}?bubbleCenterPoint\(/);
  const stepStart = magnifierSrc.indexOf('const stepBubble = useCallback');
  const stepEnd = magnifierSrc.indexOf('const handleStage3NullRejection', stepStart);
  assert.ok(stepStart >= 0 && stepEnd > stepStart, 'stepBubble callback boundaries must exist');
  const stepSlice = magnifierSrc.slice(stepStart, stepEnd);
  assert.ok(stepSlice.includes('bubbleCenterPoint('), 'stepBubble must reset popup.point via bubbleCenterPoint');
  assert.ok(stepSlice.includes('setBubbleIndex('), 'stepBubble must delegate index stepping to setBubbleIndex');
  assert.match(magnifierSrc, /resolveDisplayedNaturalStickerState\(/);
});

test('v4.4.3 Wave 2BF P1-1: unfiltered WASM sticker matches identity-filtered path within <= 1 LSB on white & dark AA edges (zero white halo)', async () => {
  const wasm = await getWasm();
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  const identityFilter = {
    mangaFilter: {
      level: { enabled: true, black: 0, white: 100, center: 50 },
    },
  };

  const assertStraightParity = (label, page, bubbleRect, bubbleKind) => {
    const tap = { x: bubbleRect.x + bubbleRect.w * 0.5, y: bubbleRect.y + bubbleRect.h * 0.5 };
    const roi = computeNaturalStickerRoi(bubbleRect, page.width, page.height, tap);
    const modelRgba = buildModelRgbaFromPage(page, roi, 256);
    const hdCrop = cropImage(page, { sx: roi.hdX, sy: roi.hdY, sw: roi.hdW, sh: roi.hdH });

    const unfiltered = renderNaturalBubbleSticker(
      {
        modelRgba,
        hdRgba: hdCrop.rgba,
        hdPixelWidth: hdCrop.width,
        hdPixelHeight: hdCrop.height,
        roi,
        bubbleKind,
        shadowEnabled: true,
      },
      wasm,
    );
    const filteredIdentity = renderNaturalBubbleSticker(
      {
        modelRgba,
        hdRgba: hdCrop.rgba,
        hdPixelWidth: hdCrop.width,
        hdPixelHeight: hdCrop.height,
        roi,
        bubbleKind,
        shadowEnabled: true,
        colorFilter: identityFilter,
      },
      wasm,
    );

    assert.ok(unfiltered && filteredIdentity, `${label}: both unfiltered and identity-filtered renders must succeed`);
    assert.equal(unfiltered.width, filteredIdentity.width);
    assert.equal(unfiltered.height, filteredIdentity.height);

    const u = new Uint8ClampedArray(unfiltered.rgbaBuffer);
    const f = new Uint8ClampedArray(filteredIdentity.rgbaBuffer);
    assert.equal(u.length, f.length);

    let translucentEdgePixels = 0;
    let maxRgbDiff = 0;
    let maxAlphaDiff = 0;
    for (let i = 0; i < u.length; i += 4) {
      const aDiff = Math.abs(u[i + 3] - f[i + 3]);
      if (aDiff > maxAlphaDiff) maxAlphaDiff = aDiff;
      if (u[i + 3] > 0 && u[i + 3] < 255) {
        translucentEdgePixels += 1;
      }
      for (let c = 0; c < 3; c += 1) {
        const diff = Math.abs(u[i + c] - f[i + c]);
        if (diff > maxRgbDiff) maxRgbDiff = diff;
      }
    }
    assert.ok(
      translucentEdgePixels >= 50,
      `${label}: expected >= 50 translucent AA/shadow edge pixels, got ${translucentEdgePixels}`,
    );
    assert.equal(maxAlphaDiff, 0, `${label}: alpha channel mismatch (${maxAlphaDiff} LSB)`);
    assert.ok(
      maxRgbDiff <= 1,
      `${label}: unfiltered vs identity-filtered straight RGBA max diff ${maxRgbDiff} LSB > 1 LSB (double-unpremultiply halo regression)`,
    );
  };

  // 1. White bubble with bold black ink outline + drop shadow on gray manga background.
  const whitePage = bubbleImage();
  assertStraightParity('white-bubble-black-ink-outline', whitePage, { x: 100, y: 85, w: 200, h: 150 }, 'white');

  // 2. Dark bubble with white text + dark shadow edge (worst case for double-unpremultiply +235 LSB white halo).
  const darkW = 420;
  const darkH = 420;
  const darkRgba = createImage(darkW, darkH, 240);
  ellipse(darkRgba, darkW, darkH, 210, 210, 95, 76, 18, 0);
  drawText(darkRgba, darkW, darkH, 210, 210, 4, 3, 245);
  assertStraightParity('dark-bubble-shadow-edge', { width: darkW, height: darkH, rgba: darkRgba }, { x: 115, y: 134, w: 190, h: 152 }, 'dark');
});

test('v4.4.3 Wave 2BF P1-3: 320x320 input falling back to classic 256x256 downsamples cleanly, scales tapX/Y, avoids skew, and leaks 0 WASM heap bytes', async () => {
  const { MABM_HEADER_BYTES, computeArch3MabmParamCounts } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { computeNaturalStickerRoi, downsampleSquareRgba, renderNaturalBubbleSticker } = await stickerPromise;

  const page = bubbleImage();
  const bubbleRect = { x: 100, y: 85, w: 200, h: 150 };
  const tap = { x: 200, y: 160 };
  const roi320 = computeNaturalStickerRoi(bubbleRect, page.width, page.height, tap, 1.48, 320);
  assert.equal(roi320.modelSize, 320);
  const modelRgba320 = buildModelRgbaFromPage(page, roi320, 320);
  assert.equal(modelRgba320.byteLength, 320 * 320 * 4);
  const hdCrop = cropImage(page, { sx: roi320.hdX, sy: roi320.hdY, sw: roi320.hdW, sh: roi320.hdH });

  // Direct bilinear downsampler sanity check: solid-color quadrants preserve geometry without row skew.
  const ds256 = downsampleSquareRgba(modelRgba320, 320, 256);
  assert.equal(ds256.byteLength, 256 * 256 * 4);

  // Case 1: Model unloaded/rejected in WASM -> 320x320 input falls back to 256x256 classic kernel.
  const wasmNoModel = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  assert.equal(wasmNoModel.modelInputSize(), 0);
  const outUnloaded = renderNaturalBubbleSticker(
    {
      modelRgba: modelRgba320,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi: roi320,
      bubbleKind: 'white',
      shadowEnabled: true,
    },
    wasmNoModel,
  );
  assert.ok(outUnloaded, '320x320 input must cleanly fall back to classic 256x256 kernel when model is unloaded');
  assert.equal(outUnloaded.usedNeuralModel, false);
  assert.equal(outUnloaded.gridSize, 256);
  assert.ok(
    iou(outUnloaded.tightNaturalRect, bubbleRect) > 0.70,
    `320->256 classic fallback rect skewed: ${JSON.stringify(outUnloaded.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
  );
  assert.equal(wasmNoModel.heapUsedBytes(), 0, '320->256 classic fallback must leak 0 WASM heap bytes');

  // Case 2: Loaded arch=3 320x320 model returns NaN from forwardDual -> falls back to classic 256x256 cleanly!
  const counts = computeArch3MabmParamCounts(16, 24, 48, 96, 128, 3, 24, 2);
  const v3Buf = new Uint8Array(counts.fileBytes);
  v3Buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
  const view = new DataView(v3Buf.buffer);
  view.setUint32(4, 2, true);
  view.setUint32(8, 3, true);
  view.setUint32(12, 320, true);
  view.setUint32(16, counts.weightCount, true);
  view.setUint32(20, counts.biasCount, true);
  view.setUint16(28, 16, true);
  view.setUint16(30, 24, true);
  view.setUint16(32, 48, true);
  view.setUint16(34, 96, true);
  view.setUint16(36, 128, true);
  view.setUint16(38, 3, true);
  view.setUint16(40, 24, true);
  view.setUint16(42, 2, true);
  view.setUint32(24, wasmNoModel.crc32(v3Buf.subarray(MABM_HEADER_BYTES)), true);
  assert.equal(wasmNoModel.loadModel(v3Buf).inputSize, 320);

  const nanForwardWasm = Object.create(wasmNoModel);
  nanForwardWasm.forwardDual = () => ({
    sticker: new Float32Array(320 * 320).fill(Number.NaN),
    ownRim: null,
    size: 320,
    outChannels: 1,
  });
  const outNanFallback = renderNaturalBubbleSticker(
    {
      modelRgba: modelRgba320,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi: roi320,
      bubbleKind: 'white',
      shadowEnabled: false,
    },
    nanForwardWasm,
  );
  assert.ok(outNanFallback, '320x320 NaN forwardDual must fall back to classic 256x256 without skewing');
  assert.equal(outNanFallback.usedNeuralModel, false);
  assert.equal(outNanFallback.gridSize, 256);
  assert.ok(
    iou(outNanFallback.tightNaturalRect, bubbleRect) > 0.70,
    `320->256 NaN fallback rect skewed: ${JSON.stringify(outNanFallback.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
  );
  wasmNoModel.freeArena();
  wasmNoModel.freeModel();
  assert.equal(wasmNoModel.heapUsedBytes(), 0, 'WASM heap must return to 0 bytes after arch=3 NaN fallback cleanup');

  // Static check on BubbleDetectionService.ts for modelBytes guard and fallback tap scaling.
  const serviceSrc = fs.readFileSync(path.join(hostDir, 'BubbleDetectionService.ts'), 'utf8');
  assert.match(
    serviceSrc,
    /const\s+activeModelSize\s*=\s*modelBytes\s*\?\s*\(getLoadedBubbleModelHeader\(\)\?\.inputSize\s*\?\?\s*MABM_INPUT_SIZE\)\s*:\s*MABM_INPUT_SIZE/,
    'BubbleDetectionService must only use arch=3 inputSize when modelBytes is actually available',
  );
  assert.match(
    serviceSrc,
    /const\s+fallbackScale\s*=\s*MABM_INPUT_SIZE\s*\/\s*gridSize[\s\S]{0,300}?tapModelX:[\s\S]{0,80}?roi\.tapModelX\s*\*\s*fallbackScale[\s\S]{0,120}?tapModelY:[\s\S]{0,80}?roi\.tapModelY\s*\*\s*fallbackScale/,
    'BubbleDetectionService main-thread fallback must scale tapModelX/Y by MABM_INPUT_SIZE / gridSize',
  );
});

test('v4.4.3 Wave 2BF P2-1: real WASM forwards referencePageArea & physicalEdgeMask for webtoon middle bands and pre-cropped local windows, plus detectLocalForImage needsUninvert', async () => {
  const wasm = await getWasm();
  const {
    clearUnfilteredPageSource,
    detectLocalForImage,
    registerUnfilteredPageSource,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;

  // 1. Real WASM webtoon middle band (500x500 strip from 500x2400 webtoon):
  //    Bubble crosses bottom cut with w=370 (0.74 * bandW, > 0.62 phys cap, <= 0.86 inner-cut cap).
  {
    const bandW = 500;
    const bandH = 500;
    const bandRgba = createImage(bandW, bandH, 175);
    const bw = 370;
    const bh = 180;
    const leftX = 65;
    const topY = bandH - bh;
    fillRect(bandRgba, bandW, bandH, leftX, topY, bw, bh, 252);
    fillRect(bandRgba, bandW, bandH, leftX - 6, topY - 6, bw + 12, 6, 10);
    fillRect(bandRgba, bandW, bandH, leftX - 6, topY - 6, 6, bh + 6, 10);
    fillRect(bandRgba, bandW, bandH, leftX + bw, topY - 6, 6, bh + 6, 10);
    drawText(bandRgba, bandW, bandH, leftX + Math.round(bw / 2), topY + Math.round(bh / 2), 6, 4, 10);

    // Without external context (physicalEdgeMask defaults to 0x0F -> bottom treated as physical page edge): REJECTED.
    const noCtx = wasm.detectBubblesRgba(bandRgba, bandW, bandH, {
      enableBanding: false,
      physicalEdgeMask: 0x0f,
    });
    assert.deepEqual(
      noCtx,
      [],
      'w=0.74*bandW bubble touching bottom edge MUST be rejected when bottom is marked physical (0x0F)',
    );

    // Webtoon middle band (left|right=0x03 physical, top|bottom NOT physical, refPageArea=500*1000): ADMITTED!
    const middleBand = wasm.detectBubblesRgba(bandRgba, bandW, bandH, {
      enableBanding: false,
      physicalEdgeMask: 0x03,
      referencePageArea: 500 * 1000,
    });
    assert.equal(
      middleBand.length,
      1,
      `webtoon middle band (physEdgeMask=0x03) must admit bottom-cut bubble via R1 innerRoiBt, got ${JSON.stringify(middleBand)}`,
    );
  }

  // 2. Real WASM pre-cropped local window (500x500) with left+bottom bubble (h = 370 = 0.74 * 500):
  {
    const roiW = 500;
    const roiH = 500;
    const rgba = createImage(roiW, roiH, 175);
    const bw = 180;
    const bh = 370;
    const topY = roiH - bh;
    fillRect(rgba, roiW, roiH, 0, topY, bw, bh, 252);
    fillRect(rgba, roiW, roiH, 0, topY - 6, bw + 6, 6, 10);
    fillRect(rgba, roiW, roiH, bw, topY - 6, 6, bh + 6, 10);
    drawText(rgba, roiW, roiH, Math.round(bw / 2), topY + Math.round(bh / 2), 4, 6, 10);

    const interiorWindow = wasm.detectBubblesRgba(rgba, roiW, roiH, {
      enableBanding: false,
      physicalEdgeMask: 0x00,
      referencePageArea: 1400 * 2000,
    });
    assert.equal(interiorWindow.length, 1, 'pre-cropped interior local window (physEdgeMask=0) must admit bubble');

    const leftPhysMixed = wasm.detectBubblesRgba(rgba, roiW, roiH, {
      enableBanding: false,
      physicalEdgeMask: 0x01,
      referencePageArea: 1400 * 2000,
    });
    assert.deepEqual(
      leftPhysMixed,
      [],
      'mixed physical-left + inner-bottom (physEdgeMask=1) must enforce physical 5-gate and reject h=0.74*roiH',
    );

    // Local seed export (ma_detect_local_seed_rgba_ex) must likewise honor physicalEdgeMask=0 vs 0x0F!
    const seedInterior = wasm.detectLocalSeedRgba(rgba, roiW, roiH, 90, 315, {
      allowFallback: false,
      physicalEdgeMask: 0x00,
      referencePageArea: 1400 * 2000,
    });
    assert.ok(seedInterior && seedInterior.score >= 0.4, `local seed with physEdgeMask=0 should hit Tier-1 bubble, got ${JSON.stringify(seedInterior)}`);

    const seedAllPhys = wasm.detectLocalSeedRgba(rgba, roiW, roiH, 90, 315, {
      allowFallback: false,
      physicalEdgeMask: 0x0f,
      referencePageArea: 1400 * 2000,
    });
    // Under physEdgeMask=0x0F Tier-1 rejects the 0.74*roiH bubble, so score cannot be a Tier-1 bubble (> 0.40).
    assert.ok(
      !seedAllPhys || seedAllPhys.score <= 0.35,
      `local seed with physEdgeMask=0x0F must reject Tier-1 bleed bubble, got ${JSON.stringify(seedAllPhys)}`,
    );
  }

  // 3. detectLocalForImage must uninvert baked-invert fallback pixels (`needsUninvert`) before WASM.
  const originalDocument = globalThis.document;
  const restoreHardware = installMockHardwareGlobals();
  const basePage = bubbleImage();
  const invertedRgba = new Uint8ClampedArray(basePage.rgba.length);
  for (let p = 0; p < basePage.rgba.length; p += 4) {
    invertedRgba[p] = 255 - basePage.rgba[p];
    invertedRgba[p + 1] = 255 - basePage.rgba[p + 1];
    invertedRgba[p + 2] = 255 - basePage.rgba[p + 2];
    invertedRgba[p + 3] = 255;
  }

  globalThis.Worker = class FailingWorker {
    postMessage() {
      setTimeout(() => this.onerror?.({ message: 'trigger main-thread wasm fallback' }), 0);
    }
    terminate() {}
  };
  globalThis.document = {
    createElement() {
      let cw = 0;
      let ch = 0;
      let lastCrop = null;
      return {
        get width() {
          return cw;
        },
        set width(v) {
          cw = v;
        },
        get height() {
          return ch;
        },
        set height(v) {
          ch = v;
        },
        getContext() {
          return {
            fillStyle: '',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect() {},
            drawImage(_src, sx, sy, sw, sh, _dx, _dy, dw, dh) {
              lastCrop = { sx, sy, sw, sh, dw, dh };
            },
            getImageData(_x, _y, w, h) {
              const out = new Uint8ClampedArray(w * h * 4);
              const { sx, sy, sw, sh } = lastCrop;
              for (let y = 0; y < h; y += 1) {
                const srcY = Math.min(basePage.height - 1, Math.floor(sy + (y / Math.max(1, h)) * sh));
                for (let x = 0; x < w; x += 1) {
                  const srcX = Math.min(basePage.width - 1, Math.floor(sx + (x / Math.max(1, w)) * sw));
                  const sp = (srcY * basePage.width + srcX) * 4;
                  const dp = (y * w + x) * 4;
                  out[dp] = invertedRgba[sp];
                  out[dp + 1] = invertedRgba[sp + 1];
                  out[dp + 2] = invertedRgba[sp + 2];
                  out[dp + 3] = 255;
                }
              }
              return { data: out };
            },
          };
        },
      };
    },
  };

  const img = {
    complete: true,
    naturalWidth: basePage.width,
    naturalHeight: basePage.height,
    src: 'blob:baked-invert-page',
    currentSrc: 'blob:baked-invert-page',
    getAttribute: (k) => (k === 'src' ? 'blob:baked-invert-page' : null),
    dataset: { readerPageSrc: '/pages/baked-invert', readerHasInvert: 'true' },
    getBoundingClientRect: () => ({ left: 0, top: 0, width: basePage.width, height: basePage.height }),
  };

  try {
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);
    // Register baked override WITHOUT unfilteredBitmap/unfilteredSrc so resolveUnfilteredImage falls back to `img`.
    registerUnfilteredPageSource(img, {
      unfilteredSrc: '',
      unfilteredBitmap: null,
      naturalWidth: basePage.width,
      naturalHeight: basePage.height,
      hasBakedOverride: true,
      hasInvert: true,
    });
    const found = await detectLocalForImage(img, 200, 160, { allowFallback: false });
    assert.ok(found, 'detectLocalForImage must uninvert baked-invert fallback pixels and find the white bubble');
    assert.ok(
      iou(found.rect, { x: 100, y: 85, w: 200, h: 150 }) > 0.65,
      `baked-invert detectLocalForImage IoU too low: ${JSON.stringify(found.rect)}`,
    );
  } finally {
    clearUnfilteredPageSource(img);
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    restoreHardware();
  }
});

test('v4.4.3 Wave 2BF P2-2: resolveDisplayedNaturalStickerState rejects ${token}:0 index collision after lazy [B2] -> [B1, B2, B3] list swap', async () => {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  const remapJs = extractExportedTsFunction(magnifierSrc, 'remapLastValidBubbleIndex');
  const jsFn = extractExportedTsFunction(magnifierSrc, 'resolveDisplayedNaturalStickerState');
  const resolveDisplayedNaturalStickerState = new Function(
    'findBubbleAt',
    `${remapJs}\n${jsFn}\nreturn resolveDisplayedNaturalStickerState;`,
  )(findBubbleAt);

  const b1 = { rect: { x: 420, y: 80, w: 130, h: 95 }, kind: 'white', score: 0.91, textDensity: 0 };
  const b2 = { rect: { x: 180, y: 240, w: 150, h: 110 }, kind: 'white', score: 0.89, textDensity: 0 };
  const b3 = { rect: { x: 120, y: 520, w: 140, h: 100 }, kind: 'white', score: 0.87, textDensity: 0 };
  const token = 'classic-cv@wasm-simd-3|page1|800x1200|/p1';

  // Local single-element popup [b2] committed at index 0 -> stickerMetrics.key === `${token}:0`!
  const committedMetricsB2 = {
    key: `${token}:0`,
    token,
    index: 0,
    bubble: b2,
    tightNaturalRect: { x: 184, y: 244, w: 142, h: 102 },
    width: 178,
    height: 142,
    tightWidth: 142,
    tightHeight: 102,
    padLeft: 18,
    padTop: 18,
    padRight: 18,
    padBottom: 22,
  };

  // Lazy full-page scan replaces [b2] with [b1, b2, b3] and steps backward to index 0 (which is now b1!).
  // Despite activeKey `${token}:0` matching committedMetricsB2.key, bubble identity differs -> MUST hold on b2 (index 1)!
  const collisionRes = resolveDisplayedNaturalStickerState({
    isNaturalSticker: true,
    popup: { bubbles: [b1, b2, b3], index: 0, token },
    committedToken: token,
    stickerMetrics: committedMetricsB2,
    lastValidIndex: 1,
    lastValidBubble: b2,
  });
  assert.equal(collisionRes.isSteppingPending, true, 'must treat ${token}:0 bubble mismatch as stepping pending');
  assert.equal(collisionRes.displayIndex, 1, 'counter must stay anchored on b2 at index 1 instead of jumping to 0');
  assert.equal(collisionRes.displayBubble, b2, 'displayBubble must stay on b2 instead of mixing b1 box with b2 pixels');
  assert.equal(collisionRes.displayMetrics, committedMetricsB2);

  // Once Worker finishes rendering b1 and commits metrics for b1 at `${token}:0`, state advances cleanly to index 0.
  const committedMetricsB1 = {
    ...committedMetricsB2,
    key: `${token}:0`,
    index: 0,
    bubble: b1,
    tightNaturalRect: b1.rect,
  };
  const settledB1 = resolveDisplayedNaturalStickerState({
    isNaturalSticker: true,
    popup: { bubbles: [b1, b2, b3], index: 0, token },
    committedToken: token,
    stickerMetrics: committedMetricsB1,
    lastValidIndex: 0,
    lastValidBubble: b1,
  });
  assert.equal(settledB1.isSteppingPending, false);
  assert.equal(settledB1.displayIndex, 0);
  assert.equal(settledB1.displayBubble, b1);
  assert.equal(settledB1.displayMetrics, committedMetricsB1);
});

test('v4.4.3 Wave 2BF P2-3: tripBubbleSessionCircuitBreaker releases mainThreadWasm, broadcasts disable, clears caches, and overrides dataBubbleEnabled=true in SpinnerImage', async () => {
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const {
    canUseBubbleMagnifier,
    getMainThreadWasmForTests,
    getUnfilteredDecodeCacheSizeForTests,
    isBubbleMagnifierEnabled,
    resetBubbleSessionCircuitBreakerForTests,
    setBubbleMagnifierEnabled,
    setMainThreadWasmForTests,
    subscribeBubbleMagnifierEnabled,
    tripBubbleSessionCircuitBreaker,
  } = await servicePromise;

  const restoreHardware = installMockHardwareGlobals();
  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  const realMabm = fs.readFileSync(MABM_PATH);
  wasm.loadModel(new Uint8Array(realMabm.buffer, realMabm.byteOffset, realMabm.byteLength));
  assert.ok(wasm.heapUsedBytes() > 0, 'loaded model should occupy WASM heap before circuit-breaker teardown');

  let freeArenaCalls = 0;
  let freeModelCalls = 0;
  const origFreeArena = wasm.freeArena.bind(wasm);
  const origFreeModel = wasm.freeModel.bind(wasm);
  wasm.freeArena = () => {
    freeArenaCalls += 1;
    origFreeArena();
  };
  wasm.freeModel = () => {
    freeModelCalls += 1;
    origFreeModel();
  };

  const busEvents = [];
  let spinnerBusForcedOff = false;
  let spinnerBitmapClosed = 0;
  const unsubscribe = subscribeBubbleMagnifierEnabled((enabled) => {
    busEvents.push(enabled);
    spinnerBusForcedOff = !enabled;
    if (!enabled) spinnerBitmapClosed += 1;
  });

  try {
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);
    setBubbleMagnifierEnabled(true);
    assert.equal(isBubbleMagnifierEnabled(), true);
    assert.equal(getMainThreadWasmForTests(), wasm);
    assert.equal(canUseBubbleMagnifier() && !spinnerBusForcedOff && Boolean(true), true);

    // Trip session circuit breaker: must freeArena + freeModel, null mainThreadWasm, clear cache, and broadcast false!
    tripBubbleSessionCircuitBreaker('wasm-oom');

    assert.equal(freeArenaCalls, 1, 'tripBubbleSessionCircuitBreaker must call mainThreadWasm.freeArena()');
    assert.equal(freeModelCalls, 1, 'tripBubbleSessionCircuitBreaker must call mainThreadWasm.freeModel()');
    assert.equal(wasm.heapUsedBytes(), 0, 'WASM heap must be completely reclaimed after circuit breaker trip');
    assert.equal(getMainThreadWasmForTests(), null, 'mainThreadWasm reference must be nulled on circuit breaker trip');
    assert.equal(isBubbleMagnifierEnabled(), false, 'bubble magnifier bus state must become false');
    assert.equal(getUnfilteredDecodeCacheSizeForTests(), 0, 'unfilteredDecodeCache must be cleared');
    assert.equal(busEvents[busEvents.length - 1], false, 'mounted SpinnerImage listeners must receive disable broadcast');
    assert.ok(spinnerBitmapClosed >= 1, 'mounted SpinnerImage must release existing ImageBitmap on disable broadcast');

    // Even while user preference prop `dataBubbleEnabled` remains `true`, SpinnerImage effective switch MUST be false!
    const dataBubbleEnabled = true;
    const bubbleEnabledViaBus = isBubbleMagnifierEnabled();
    const spinnerEffective =
      canUseBubbleMagnifier() && !spinnerBusForcedOff && Boolean(dataBubbleEnabled ?? bubbleEnabledViaBus);
    assert.equal(spinnerEffective, false, 'circuit-broken bus disable must override dataBubbleEnabled=true');

    // Subsequent setBubbleMagnifierEnabled(true) cannot re-enable while circuit is broken.
    setBubbleMagnifierEnabled(true);
    assert.equal(isBubbleMagnifierEnabled(), false);
  } finally {
    unsubscribe();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    setBubbleMagnifierEnabled(false);
    restoreHardware();
  }
});

test('v4.5.0 Wave v4-2B: parseMabmHeader + BubbleCoreWasm ABI v2 load/run arch=4 W8A32 S=384 inCh=5 outCh=3 (588,078 B) & reject malformed headers/scales', async () => {
  const {
    MABM_ARCH_V4_ID,
    MABM_HEADER_BYTES,
    MABM_MAX_INPUT_SIZE,
    computeArch4MabmParamCounts,
    parseMabmHeader,
  } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  assert.equal(MABM_ARCH_V4_ID, 4);
  assert.equal(MABM_MAX_INPUT_SIZE, 384);

  // Exact locked default v4 spec: S=384, (20,32,64,128,320), nBot=3, cr=24, inCh=5, outCh=3, dAttn=64, numHeads=4, quantMode=1
  const defSpec = computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1);
  assert.deepEqual(defSpec, {
    weightCount: 559148,
    biasCount: 4811,
    scaleCount: 4811,
    fileBytes: 588078,
  });

  // Also verify quantMode=0 (FP16) & dAttn=0 (no MHSA) parameter counts & rejection of invalid specs.
  const fp16NoMhsa = computeArch4MabmParamCounts(16, 24, 48, 96, 128, 2, 24, 2, 5, 0, 0, 0);
  assert.ok(fp16NoMhsa && fp16NoMhsa.scaleCount === 0);
  assert.equal(fp16NoMhsa.fileBytes, 64 + fp16NoMhsa.weightCount * 2 + fp16NoMhsa.biasCount * 4);
  assert.equal(computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 4, 64, 4, 1), null, 'arch=4 requires inChannels=5');
  assert.equal(computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 4, 5, 64, 4, 1), null, 'arch=4 rejects outChannels=4');
  assert.equal(computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 0, 4, 1), null, 'arch=4 dAttn=0 requires numHeads=0');
  assert.equal(computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 3, 1), null, 'arch=4 rejects numHeads=3');
  assert.equal(computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 2), null, 'arch=4 rejects quantMode=2');
  assert.equal(computeArch4MabmParamCounts(18, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1), null, 'arch=4 requires channels % 4 === 0');

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  assert.equal(wasm.abiVersion(), 2, 'compiled bubble_core.wasm must expose ABI v2');

  const buildSyntheticArch4 = ({
    inputSize = 384,
    c0 = 20,
    c1 = 32,
    c2 = 64,
    c3 = 128,
    cb = 320,
    nBot = 3,
    cr = 24,
    outChannels = 3,
    inChannels = 5,
    dAttn = 64,
    numHeads = 4,
    quantMode = 1,
    scaleFp16 = 0x2400, // ~0.00390625
    corruptScaleIndex = -1,
    corruptScaleFp16 = 0x7e00, // NaN
    extraReservedByte = 0,
    byteDelta = 0,
    badCrc = false,
  } = {}) => {
    const spec = computeArch4MabmParamCounts(
      c0,
      c1,
      c2,
      c3,
      cb,
      nBot,
      cr,
      outChannels,
      inChannels,
      dAttn,
      numHeads,
      quantMode,
    );
    assert.ok(spec, 'valid arch=4 spec expected');
    const buf = new Uint8Array(spec.fileBytes + byteDelta);
    buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
    const view = new DataView(buf.buffer);
    view.setUint32(4, 2, true);
    view.setUint32(8, 4, true);
    view.setUint32(12, inputSize, true);
    view.setUint32(16, spec.weightCount, true);
    view.setUint32(20, spec.biasCount, true);
    view.setUint16(28, c0, true);
    view.setUint16(30, c1, true);
    view.setUint16(32, c2, true);
    view.setUint16(34, c3, true);
    view.setUint16(36, cb, true);
    view.setUint16(38, nBot, true);
    view.setUint16(40, cr, true);
    view.setUint16(42, outChannels, true);
    view.setUint16(44, inChannels, true);
    view.setUint16(46, dAttn, true);
    view.setUint16(48, numHeads, true);
    view.setUint16(50, quantMode, true);
    view.setUint32(52, spec.scaleCount, true);
    if (extraReservedByte) buf[60] = extraReservedByte;

    if (quantMode === 1 && byteDelta === 0) {
      let off = MABM_HEADER_BYTES;
      for (let i = 0; i < spec.scaleCount; i += 1) {
        view.setUint16(off + i * 2, i === corruptScaleIndex ? corruptScaleFp16 : scaleFp16, true);
      }
      off += spec.scaleCount * 2;
      for (let i = 0; i < spec.weightCount; i += 1) {
        buf[off + i] = ((i % 5) - 2) & 0xff;
      }
      off += spec.weightCount;
      for (let i = 0; i < spec.biasCount; i += 1) {
        view.setFloat32(off + i * 4, (i % 3) * 0.01 - 0.01, true);
      }
    }
    const crc = wasm.crc32(buf.subarray(MABM_HEADER_BYTES)) >>> 0;
    view.setUint32(24, badCrc ? (crc ^ 0x1) >>> 0 : crc, true);
    return { buf, spec };
  };

  // 1. Valid default arch=4 W8A32 S=384 inCh=5 outCh=3 (588,078 B) end-to-end load + 5ch input + forwardV4!
  const v4 = buildSyntheticArch4();
  assert.equal(v4.buf.byteLength, 588078);
  const hdr = parseMabmHeader(v4.buf);
  assert.ok(hdr, 'valid arch=4 W8A32 384px .mabm must parse');
  assert.equal(hdr.archId, 4);
  assert.equal(hdr.inputSize, 384);
  assert.equal(hdr.inChannels, 5);
  assert.equal(hdr.outChannels, 3);
  assert.equal(hdr.dAttn, 64);
  assert.equal(hdr.numHeads, 4);
  assert.equal(hdr.quantMode, 1);
  assert.equal(hdr.scaleCount, 4811);
  assert.equal(hdr.weightCount, 559148);
  assert.equal(hdr.biasCount, 4811);
  assert.equal(hdr.expectedBytes, 588078);

  const loaded = wasm.loadModel(v4.buf);
  assert.deepEqual(loaded, {
    loaded: true,
    inputSize: 384,
    inChannels: 5,
    outChannels: 3,
    archId: 4,
  });

  // Build 5-channel 384x384 input tensor & verify ch4 matches standalone computeCornerSafeGeodesicCh4!
  const rgba384 = createImage(384, 384, 245);
  ellipse(rgba384, 384, 384, 192, 192, 95, 75, 10, 6);
  drawText(rgba384, 384, 384, 192, 192, 4, 3, 10);
  const tensor5 = wasm.buildMicroUNetInputRgbaV4(rgba384, 384, 5, 192, 192, false);
  const plane384 = 384 * 384;
  assert.equal(tensor5.length, 5 * plane384);

  const luma384 = new Uint8Array(plane384);
  for (let i = 0; i < plane384; i += 1) {
    const p = i * 4;
    luma384[i] = Math.round(0.2126 * rgba384[p] + 0.7152 * rgba384[p + 1] + 0.0722 * rgba384[p + 2]);
  }
  const directCh4 = wasm.computeCornerSafeGeodesicCh4(luma384, 384, 192, 192);
  let maxCh4Diff = 0;
  for (let i = 0; i < plane384; i += 1) {
    const d = Math.abs(tensor5[4 * plane384 + i] - directCh4[i]);
    if (d > maxCh4Diff) maxCh4Diff = d;
  }
  assert.ok(maxCh4Diff <= 1e-3, `ch4 in 5-ch tensor must match computeCornerSafeGeodesicCh4 (maxDiff=${maxCh4Diff})`);

  const fwd = wasm.forwardV4(tensor5);
  assert.equal(fwd.size, 384);
  assert.equal(fwd.inChannels, 5);
  assert.equal(fwd.outChannels, 3);
  assert.ok(fwd.sticker instanceof Float32Array && fwd.sticker.length === plane384);
  assert.ok(fwd.ownRim instanceof Float32Array && fwd.ownRim.length === plane384);
  assert.ok(fwd.neckWall instanceof Float32Array && fwd.neckWall.length === plane384);
  for (const [label, arr] of [
    ['sticker', fwd.sticker],
    ['ownRim', fwd.ownRim],
    ['neckWall', fwd.neckWall],
  ]) {
    for (let i = 0; i < arr.length; i += 1) {
      assert.ok(
        Number.isFinite(arr[i]) && arr[i] >= 0 && arr[i] <= 1,
        `forwardV4 ${label}[${i}] must be finite in [0, 1], got ${arr[i]}`,
      );
    }
  }
  wasm.freeArena();
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), 0, 'WASM heap must be 0 B after arch=4 forwardV4 + freeArena/freeModel');

  // 2. Reject malformed arch=4 headers, non-zero reserved bytes [56..63], bad CRC, and NaN / Inf / negative scales!
  assert.equal(
    parseMabmHeader(buildSyntheticArch4({ extraReservedByte: 1 }).buf),
    null,
    'non-zero reserved byte in arch=4 header[56..63] must reject',
  );
  assert.equal(
    wasm.loadModel(buildSyntheticArch4({ extraReservedByte: 1 }).buf).loaded,
    false,
    'WASM must reject non-zero arch=4 reserved header bytes',
  );
  assert.equal(
    parseMabmHeader(buildSyntheticArch4({ byteDelta: -8 }).buf),
    null,
    'truncated arch=4 buffer must reject',
  );
  assert.equal(
    wasm.loadModel(buildSyntheticArch4({ badCrc: true }).buf).loaded,
    false,
    'WASM must reject arch=4 bad CRC32',
  );
  assert.equal(
    wasm.loadModel(buildSyntheticArch4({ corruptScaleIndex: 17, corruptScaleFp16: 0x7e00 }).buf).loaded,
    false,
    'WASM must reject arch=4 W8A32 NaN FP16 scale',
  );
  assert.equal(
    wasm.loadModel(buildSyntheticArch4({ corruptScaleIndex: 17, corruptScaleFp16: 0x7c00 }).buf).loaded,
    false,
    'WASM must reject arch=4 W8A32 +Inf FP16 scale',
  );
  assert.equal(
    wasm.loadModel(buildSyntheticArch4({ corruptScaleIndex: 17, corruptScaleFp16: 0xbc00 }).buf).loaded,
    false,
    'WASM must reject arch=4 W8A32 negative FP16 scale',
  );
  assert.equal(wasm.heapUsedBytes(), 0, 'WASM heap must remain 0 B after all rejected arch=4 model loads');
});

test('v4.5.0 Wave v4-2B: computeCornerSafeGeodesicCh4 blocks 45-deg 1px diagonal black wall without leaking', async () => {
  const wasm = await getWasm();
  const heapBefore = wasm.heapUsedBytes();
  const S = 128;
  const luma = new Uint8Array(S * S).fill(255);
  // Draw a 1px 45-degree diagonal black wall dividing TL triangle (x + y < S - 1) from BR triangle (x + y > S - 1).
  for (let x = 0; x < S; x += 1) {
    const y = S - 1 - x;
    luma[y * S + x] = 0;
  }

  const lumaOpen = new Uint8Array(S * S).fill(255);
  const ch4Open = wasm.computeCornerSafeGeodesicCh4(lumaOpen, S, 32, 32);
  const ch4 = wasm.computeCornerSafeGeodesicCh4(luma, S, 32, 32);
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'computeCornerSafeGeodesicCh4 must leak 0 WASM heap bytes');
  assert.equal(ch4.length, S * S);
  for (let i = 0; i < ch4.length; i += 1) {
    assert.ok(Number.isFinite(ch4[i]) && ch4[i] > 0 && ch4[i] <= 1, `ch4[${i}] out of (0,1]: ${ch4[i]}`);
  }

  const atTap = ch4[32 * S + 32];
  const sameSideBeforeWall = ch4[60 * S + 60];
  const sameSideOpen = ch4Open[60 * S + 60];
  const acrossWallNear = ch4[68 * S + 68];
  const acrossOpenNear = ch4Open[68 * S + 68];
  const farAcrossWall = ch4[96 * S + 96];

  assert.ok(Math.abs(atTap - 1.0) < 1e-6, `tap pixel must have ch4 == 1.0, got ${atTap}`);
  assert.ok(
    Math.abs(sameSideBeforeWall - sameSideOpen) < 1e-5,
    `same-side pixel before wall must match open geodesic (${sameSideBeforeWall} vs ${sameSideOpen})`,
  );
  // A naive 8-conn geodesic jumps straight across a 1px 45-deg diagonal with ~0 penalty (across ~= acrossOpenNear);
  // corner-safe flanking cost must impose the full diagonal barrier penalty (>30% relative drop vs open canvas).
  assert.ok(
    acrossWallNear < acrossOpenNear * 0.70,
    `45-deg 1px diagonal wall must sharply block geodesic jump vs open canvas (walled=${acrossWallNear}, open=${acrossOpenNear})`,
  );
  assert.ok(
    acrossWallNear < sameSideBeforeWall * 0.60,
    `45-deg 1px diagonal wall must drop sharply across wall (sameSide=${sameSideBeforeWall}, across=${acrossWallNear})`,
  );
  assert.ok(farAcrossWall < acrossWallNear, `geodesic must continue decaying beyond wall (${farAcrossWall} vs ${acrossWallNear})`);
});

test('v4.5.0 Wave v4-2B: extractTightBoundsV4 probNeckWall achieves zero-leak cut on 45-deg touching bubble pair at S=384', async () => {
  const wasm = await getWasm();
  const heapBefore = wasm.heapUsedBytes();
  const S = 384;
  const planeN = S * S;

  // Two bright white circular bubbles touching diagonally at (192, 192) with NO black ink dividing the neck!
  const guideRgba = createImage(S, S, 248);
  const probSticker = new Float32Array(planeN);
  const probOwnRim = new Float32Array(planeN);
  const probNeckWall = new Float32Array(planeN);

  const c1 = { x: 132, y: 132, r: 72 };
  const c2 = { x: 252, y: 252, r: 72 };
  // Paint outer black rings on guideRgba EXCEPT at the shared diagonal neck around (192, 192).
  for (let y = 0; y < S; y += 1) {
    for (let x = 0; x < S; x += 1) {
      const d1 = Math.hypot(x - c1.x, y - c1.y);
      const d2 = Math.hypot(x - c2.x, y - c2.y);
      const inB1 = d1 <= c1.r;
      const inB2 = d2 <= c2.r;
      const inNeckBridge = Math.abs(x - y) <= 18 && x >= 164 && x <= 220 && y >= 164 && y <= 220;
      const idx = y * S + x;
      if (inB1 || inB2 || inNeckBridge) {
        probSticker[idx] = 0.96;
      }
      if ((Math.abs(d1 - c1.r) <= 3 && !inNeckBridge) || (Math.abs(d2 - c2.r) <= 3 && !inNeckBridge)) {
        const p = idx * 4;
        guideRgba[p] = 15;
        guideRgba[p + 1] = 15;
        guideRgba[p + 2] = 15;
        if (Math.abs(d1 - c1.r) <= 3) probOwnRim[idx] = 0.9;
      }
      // Semantic neck wall along the 45-degree seam x + y == 384 (width ~6px across the neck bridge).
      if (Math.abs(x + y - 384) <= 3 && x >= 150 && x <= 234 && y >= 150 && y <= 234) {
        probNeckWall[idx] = 0.92;
      }
    }
  }

  // Without probNeckWall: connected component bleeds across the open diagonal neck into bubble 2!
  const withoutNeck = wasm.extractTightBoundsV4({
    probSticker,
    probOwnRim,
    probNeckWall: null,
    guideRgba,
    size: S,
    tapX: c1.x,
    tapY: c1.y,
    isDarkBubble: 0,
    validX0: 0,
    validY0: 0,
    validX1: S,
    validY1: S,
  });
  assert.ok(withoutNeck, 'Stage-3 without probNeckWall must return merged bounds');
  assert.ok(
    withoutNeck.maxX > 280 && withoutNeck.maxY > 280,
    `without probNeckWall, touching pair must bleed into bubble 2 (got maxX=${withoutNeck.maxX}, maxY=${withoutNeck.maxY})`,
  );

  // With probNeckWall: semantic neck-wall barrier cuts cleanly at the 45-deg seam with ZERO leak into bubble 2!
  const withNeck = wasm.extractTightBoundsV4({
    probSticker,
    probOwnRim,
    probNeckWall,
    guideRgba,
    size: S,
    tapX: c1.x,
    tapY: c1.y,
    isDarkBubble: 0,
    validX0: 0,
    validY0: 0,
    validX1: S,
    validY1: S,
  });
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'extractTightBoundsV4 must leak 0 WASM heap bytes');
  assert.ok(withNeck, 'Stage-3 with probNeckWall must isolate bubble 1 cleanly');
  assert.ok(
    withNeck.maxX <= 220 && withNeck.maxY <= 220,
    `with probNeckWall, bounds must stop at bubble 1 without leaking into bubble 2 (got maxX=${withNeck.maxX}, maxY=${withNeck.maxY})`,
  );
  // Strictly zero leaked sticker probability at bubble 2's center!
  assert.equal(
    withNeck.cleanedSticker[c2.y * S + c2.x],
    0,
    'cleanedSticker at bubble 2 center must be strictly 0 after probNeckWall cut',
  );
  assert.ok(
    withNeck.cleanedSticker[c1.y * S + c1.x] > 0.9,
    'cleanedSticker at bubble 1 center must stay intact',
  );
});

test('v4.5.0 Wave v4-2B: 384x384 input falling back to classic 256x256 (unloaded & NaN forwardV4) has zero skew and 0 B WASM heap leak', async () => {
  const { MABM_HEADER_BYTES, computeArch4MabmParamCounts } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { computeNaturalStickerRoi, downsampleSquareRgba, renderNaturalBubbleSticker } = await stickerPromise;

  const page = bubbleImage();
  const bubbleRect = { x: 100, y: 85, w: 200, h: 150 };
  const tap = { x: 200, y: 160 };
  const roi384 = computeNaturalStickerRoi(bubbleRect, page.width, page.height, tap, 1.48, 384);
  assert.equal(roi384.modelSize, 384);
  const modelRgba384 = buildModelRgbaFromPage(page, roi384, 384);
  assert.equal(modelRgba384.byteLength, 384 * 384 * 4);
  const hdCrop = cropImage(page, { sx: roi384.hdX, sy: roi384.hdY, sw: roi384.hdW, sh: roi384.hdH });

  const ds256 = downsampleSquareRgba(modelRgba384, 384, 256);
  assert.equal(ds256.byteLength, 256 * 256 * 4);

  // Case 1: Model unloaded -> 384x384 falls back cleanly to 256x256 classic kernel.
  const wasmFresh = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  const outUnloaded = renderNaturalBubbleSticker(
    {
      modelRgba: modelRgba384,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi: roi384,
      bubbleKind: 'white',
      shadowEnabled: true,
    },
    wasmFresh,
  );
  assert.ok(outUnloaded, '384x384 input must cleanly fall back to classic 256x256 kernel when model is unloaded');
  assert.equal(outUnloaded.usedNeuralModel, false);
  assert.equal(outUnloaded.gridSize, 256);
  assert.ok(
    iou(outUnloaded.tightNaturalRect, bubbleRect) > 0.70,
    `384->256 classic fallback rect skewed: ${JSON.stringify(outUnloaded.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
  );
  assert.equal(wasmFresh.heapUsedBytes(), 0, '384->256 unloaded fallback must leak 0 WASM heap bytes');

  // Case 2: Loaded arch=4 W8A32 384x384 model returning NaN from forwardV4 -> falls back cleanly to 256x256!
  const spec = computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1);
  const v4Buf = new Uint8Array(spec.fileBytes);
  v4Buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
  const view = new DataView(v4Buf.buffer);
  view.setUint32(4, 2, true);
  view.setUint32(8, 4, true);
  view.setUint32(12, 384, true);
  view.setUint32(16, spec.weightCount, true);
  view.setUint32(20, spec.biasCount, true);
  view.setUint16(28, 20, true);
  view.setUint16(30, 32, true);
  view.setUint16(32, 64, true);
  view.setUint16(34, 128, true);
  view.setUint16(36, 320, true);
  view.setUint16(38, 3, true);
  view.setUint16(40, 24, true);
  view.setUint16(42, 3, true);
  view.setUint16(44, 5, true);
  view.setUint16(46, 64, true);
  view.setUint16(48, 4, true);
  view.setUint16(50, 1, true);
  view.setUint32(52, spec.scaleCount, true);
  // Zero-scale W8A32 payload must be strictly rejected by C++/WASM loader!
  view.setUint32(24, wasmFresh.crc32(v4Buf.subarray(MABM_HEADER_BYTES)) >>> 0, true);
  assert.equal(wasmFresh.loadModel(v4Buf).loaded, false, 'W8A32 model with zero scales must be rejected');
  // Populate positive FP16 scales (0x3C00 = 1.0f) and recompute CRC32.
  for (let i = 0; i < spec.scaleCount; i += 1) {
    view.setUint16(MABM_HEADER_BYTES + i * 2, 0x3c00, true);
  }
  view.setUint32(24, wasmFresh.crc32(v4Buf.subarray(MABM_HEADER_BYTES)) >>> 0, true);
  assert.deepEqual(wasmFresh.loadModel(v4Buf), {
    loaded: true,
    inputSize: 384,
    inChannels: 5,
    outChannels: 3,
    archId: 4,
  });

  const nanV4Wasm = Object.create(wasmFresh);
  let v4InputCalled = false;
  let v4ForwardCalled = false;
  nanV4Wasm.buildMicroUNetInputRgbaV4 = (...args) => {
    v4InputCalled = true;
    return wasmFresh.buildMicroUNetInputRgbaV4(...args);
  };
  nanV4Wasm.forwardV4 = () => {
    v4ForwardCalled = true;
    return {
      sticker: new Float32Array(384 * 384).fill(Number.NaN),
      ownRim: null,
      neckWall: null,
      size: 384,
      inChannels: 5,
      outChannels: 3,
    };
  };

  const outNanFallback = renderNaturalBubbleSticker(
    {
      modelRgba: modelRgba384,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi: roi384,
      bubbleKind: 'white',
      shadowEnabled: false,
    },
    nanV4Wasm,
  );
  assert.equal(v4InputCalled, true, 'arch=4 inCh=5 path must invoke buildMicroUNetInputRgbaV4');
  assert.equal(v4ForwardCalled, true, 'arch=4 inCh=5 path must invoke forwardV4');
  assert.ok(outNanFallback, '384x384 NaN forwardV4 must fall back to classic 256x256 without skewing');
  assert.equal(outNanFallback.usedNeuralModel, false);
  assert.equal(outNanFallback.gridSize, 256);
  assert.ok(
    iou(outNanFallback.tightNaturalRect, bubbleRect) > 0.70,
    `384->256 NaN fallback rect skewed: ${JSON.stringify(outNanFallback.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
  );

  // Case 3: Loaded arch=4 W8A32 384x384 model returning valid sticker+ownRim+neckWall -> invokes extractTightBoundsV4 & renders 384px sticker!
  const goodV4Wasm = Object.create(wasmFresh);
  let stage3V4Called = false;
  const synthSticker384 = new Float32Array(384 * 384);
  const synthRim384 = new Float32Array(384 * 384);
  const synthNeck384 = new Float32Array(384 * 384);
  for (let y = 0; y < 384; y += 1) {
    for (let x = 0; x < 384; x += 1) {
      const d = Math.hypot((x - 192) / 118, (y - 192) / 90);
      if (d <= 1.0) synthSticker384[y * 384 + x] = 0.95;
      if (Math.abs(d - 1.0) <= 0.05) synthRim384[y * 384 + x] = 0.85;
    }
  }
  goodV4Wasm.forwardV4 = () => ({
    sticker: synthSticker384,
    ownRim: synthRim384,
    neckWall: synthNeck384,
    size: 384,
    inChannels: 5,
    outChannels: 3,
  });
  goodV4Wasm.extractTightBoundsV4 = (params) => {
    stage3V4Called = true;
    assert.equal(params.probNeckWall, synthNeck384, 'NaturalBubbleStickerEngine must forward probNeckWall into extractTightBoundsV4');
    return wasmFresh.extractTightBoundsV4(params);
  };
  const outV4Good = renderNaturalBubbleSticker(
    {
      modelRgba: modelRgba384,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi: roi384,
      bubbleKind: 'white',
      shadowEnabled: true,
    },
    goodV4Wasm,
  );
  assert.equal(stage3V4Called, true, 'arch=4 path must call wasm.extractTightBoundsV4');
  assert.ok(outV4Good, 'arch=4 384x384 sticker render must succeed');
  assert.equal(outV4Good.usedNeuralModel, true);
  assert.equal(outV4Good.gridSize, 384);
  assert.equal(outV4Good.probNeckWall, synthNeck384);
  assert.ok(
    iou(outV4Good.tightNaturalRect, bubbleRect) > 0.70,
    `arch=4 384px sticker rect skewed: ${JSON.stringify(outV4Good.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
  );

  wasmFresh.freeArena();
  wasmFresh.freeModel();
  assert.equal(wasmFresh.heapUsedBytes(), 0, 'WASM heap must return to 0 bytes after arch=4 384px tests');
});

test('v4.5.0 Wave v4-2BF P0: BubbleDetectionService samples 384x384 ROI (589,824 B) and scales Worker crash fallback tap coordinates by 256/384', async () => {
  const { MABM_HEADER_BYTES, computeArch4MabmParamCounts } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const {
    getLoadedBubbleModelHeader,
    loadBubbleModelAsset,
    resetBubbleModelAssetLoaderForTests,
  } = await loaderPromise;
  const {
    clearBubbleDetectionCache,
    normalizeModelGridSize,
    renderNaturalStickerForImage,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { computeNaturalStickerRoi } = await stickerPromise;

  assert.equal(normalizeModelGridSize(384), 384);
  assert.equal(normalizeModelGridSize(320), 320);
  assert.equal(normalizeModelGridSize(256), 256);
  assert.equal(normalizeModelGridSize(undefined), 256);
  assert.equal(normalizeModelGridSize(128), 256);

  const wasmBytes = fs.readFileSync(WASM_PATH);
  const wasmFresh = await instantiateBubbleCoreWasmFromBytes(wasmBytes);

  // Build valid synthetic arch=4 W8A32 384x384 .mabm asset for BubbleModelAssetLoader.
  const spec = computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1);
  assert.ok(spec);
  const v4Buf = new Uint8Array(spec.fileBytes);
  v4Buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
  const view = new DataView(v4Buf.buffer);
  view.setUint32(4, 2, true);
  view.setUint32(8, 4, true);
  view.setUint32(12, 384, true);
  view.setUint32(16, spec.weightCount, true);
  view.setUint32(20, spec.biasCount, true);
  view.setUint16(28, 20, true);
  view.setUint16(30, 32, true);
  view.setUint16(32, 64, true);
  view.setUint16(34, 128, true);
  view.setUint16(36, 320, true);
  view.setUint16(38, 3, true);
  view.setUint16(40, 24, true);
  view.setUint16(42, 3, true);
  view.setUint16(44, 5, true);
  view.setUint16(46, 64, true);
  view.setUint16(48, 4, true);
  view.setUint16(50, 1, true);
  view.setUint32(52, spec.scaleCount, true);
  for (let i = 0; i < spec.scaleCount; i += 1) {
    view.setUint16(MABM_HEADER_BYTES + i * 2, 0x3c00, true);
  }
  view.setUint32(24, wasmFresh.crc32(v4Buf.subarray(MABM_HEADER_BYTES)) >>> 0, true);

  const page = (() => {
    const width = 640;
    const height = 520;
    const rgba = createImage(width, height);
    ellipse(rgba, width, height, 320, 260, 100, 75, 10, 6);
    drawText(rgba, width, height, 320, 260);
    return { width, height, rgba };
  })();
  const bubbleRect = { x: 220, y: 185, w: 200, h: 150 };
  // Off-center interior tap near bottom-right of non-bloated bubble so 384-space tapModelX (~260.1) > 256!
  // Without 256/384 scaling, unscaled coordinates would exceed [0, 255] and miss the bubble interior.
  const tapPoint = { x: 395, y: 285 };
  const expectedRoi384 = computeNaturalStickerRoi(bubbleRect, page.width, page.height, tapPoint, 1.48, 384);
  assert.equal(expectedRoi384.modelSize, 384);
  assert.ok(
    expectedRoi384.tapModelX > 256,
    `expected off-center 384-space tapModelX > 256, got ${expectedRoi384.tapModelX}`,
  );
  const expectedFallbackTapX = expectedRoi384.tapModelX * (256 / 384);
  const expectedFallbackTapY = expectedRoi384.tapModelY * (256 / 384);

  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const restoreHardware = installMockHardwareGlobals();

  const sampledCanvasSizes = [];
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      const state = { width: 0, height: 0, buf: null };
      return {
        get width() {
          return state.width;
        },
        set width(v) {
          state.width = v;
          state.buf = state.width > 0 && state.height > 0 ? new Uint8ClampedArray(state.width * state.height * 4) : null;
        },
        get height() {
          return state.height;
        },
        set height(v) {
          state.height = v;
          state.buf = state.width > 0 && state.height > 0 ? new Uint8ClampedArray(state.width * state.height * 4) : null;
        },
        getContext() {
          return {
            fillStyle: '#ffffff',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect(x, y, w, h) {
              if (!state.buf) return;
              const v = this.fillStyle === '#ffffff' ? 255 : 0;
              for (let yy = Math.max(0, y); yy < Math.min(state.height, y + h); yy += 1) {
                for (let xx = Math.max(0, x); xx < Math.min(state.width, x + w); xx += 1) {
                  const p = (yy * state.width + xx) * 4;
                  state.buf[p] = v;
                  state.buf[p + 1] = v;
                  state.buf[p + 2] = v;
                  state.buf[p + 3] = 255;
                }
              }
            },
            drawImage(_srcObj, sx, sy, sw, sh, dx, dy, dw, dh) {
              if (!state.buf) return;
              const dx0 = Math.max(0, Math.floor(dx));
              const dy0 = Math.max(0, Math.floor(dy));
              const dx1 = Math.min(state.width, Math.ceil(dx + dw));
              const dy1 = Math.min(state.height, Math.ceil(dy + dh));
              for (let y = dy0; y < dy1; y += 1) {
                const srcY = Math.max(0, Math.min(page.height - 1, Math.floor(sy + ((y - dy + 0.5) / Math.max(1e-6, dh)) * sh)));
                for (let x = dx0; x < dx1; x += 1) {
                  const srcX = Math.max(0, Math.min(page.width - 1, Math.floor(sx + ((x - dx + 0.5) / Math.max(1e-6, dw)) * sw)));
                  const sp = (srcY * page.width + srcX) * 4;
                  const dp = (y * state.width + x) * 4;
                  state.buf[dp] = page.rgba[sp];
                  state.buf[dp + 1] = page.rgba[sp + 1];
                  state.buf[dp + 2] = page.rgba[sp + 2];
                  state.buf[dp + 3] = 255;
                }
              }
            },
            getImageData(_x, _y, w, h) {
              sampledCanvasSizes.push({ w, h });
              return { data: state.buf ? new Uint8ClampedArray(state.buf) : new Uint8ClampedArray(w * h * 4) };
            },
          };
        },
      };
    },
  };
  globalThis.window = {
    location: { origin: 'http://127.0.0.1:8080', pathname: '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0001' },
    innerWidth: 1200,
    innerHeight: 800,
  };
  globalThis.fetch = async (url) => {
    const s = String(url);
    if (s.endsWith('/models/bubble_micro_unet_v2.mabm')) {
      return { ok: true, arrayBuffer: async () => v4Buf.slice().buffer };
    }
    if (s.endsWith('/models/bubble_core.wasm')) {
      return { ok: true, arrayBuffer: async () => wasmBytes.buffer.slice(wasmBytes.byteOffset, wasmBytes.byteOffset + wasmBytes.byteLength) };
    }
    return { ok: false, arrayBuffer: async () => new ArrayBuffer(0) };
  };

  const img = {
    complete: true,
    naturalWidth: page.width,
    naturalHeight: page.height,
    src: 'blob:test-v4-384-page',
    currentSrc: 'blob:test-v4-384-page',
    dataset: { readerPageSrc: '/pages/v4-384' },
    getAttribute: (k) => (k === 'src' ? 'blob:test-v4-384-page' : null),
  };

  try {
    resetBubbleModelAssetLoaderForTests();
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    const loadedBytes = await loadBubbleModelAsset();
    assert.ok(loadedBytes, 'synthetic arch=4 384x384 .mabm must pass BubbleModelAssetLoader validation');
    assert.equal(getLoadedBubbleModelHeader()?.archId, 4);
    assert.equal(getLoadedBubbleModelHeader()?.inputSize, 384);

    // 1. Worker primary path: must sample 384x384 (589,824 B) modelRgbaBuffer and send |384| cacheKey + 384 ROI.
    const workerRequests = [];
    globalThis.Worker = class Inspect384Worker {
      postMessage(msg) {
        if (msg?.type === 'renderSticker') {
          workerRequests.push({
            cacheKey: msg.cacheKey,
            modelByteLength: msg.modelRgbaBuffer.byteLength,
            roi: { ...msg.roi },
          });
          setTimeout(() => {
            this.onmessage?.({
              data: {
                id: msg.id,
                sticker: {
                  rgbaBuffer: new Uint8ClampedArray(16 * 16 * 4).buffer,
                  width: 16,
                  height: 16,
                  tightWidth: 12,
                  tightHeight: 12,
                  padLeft: 2,
                  padTop: 2,
                  padRight: 2,
                  padBottom: 2,
                  tightNaturalRect: bubbleRect,
                  usedNeuralModel: true,
                },
              },
            });
          }, 0);
        }
      }
      terminate() {}
    };

    const workerSticker = await renderNaturalStickerForImage(img, {
      bubbleRect,
      tapPoint,
      bubbleKind: 'white',
      targetPixelScale: 1.0,
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.ok(workerSticker, '384x384 Worker sticker path must succeed');
    assert.equal(workerRequests.length, 1);
    assert.equal(
      workerRequests[0].modelByteLength,
      384 * 384 * 4,
      `BubbleDetectionService must send 384x384x4 = 589,824 B modelRgbaBuffer, got ${workerRequests[0].modelByteLength}`,
    );
    assert.equal(workerRequests[0].roi.modelSize, 384);
    assert.ok(
      workerRequests[0].cacheKey.includes('|384|'),
      `cacheKey must encode gridSize=384, got ${workerRequests[0].cacheKey}`,
    );
    assert.ok(Math.abs(workerRequests[0].roi.tapModelX - expectedRoi384.tapModelX) < 1e-4);
    assert.ok(Math.abs(workerRequests[0].roi.tapModelY - expectedRoi384.tapModelY) < 1e-4);
    assert.ok(
      sampledCanvasSizes.some((s) => s.w === 384 && s.h === 384),
      `readSquareModelRoi must sample a 384x384 canvas, got ${JSON.stringify(sampledCanvasSizes)}`,
    );

    // 2. Worker transient crash -> main-thread fallback: must re-sample 256x256 and scale tapModelX/Y by 256/384!
    clearBubbleDetectionCache();
    const crashSeenRequests = [];
    globalThis.Worker = class Crashing384Worker {
      postMessage(msg) {
        if (msg?.type === 'renderSticker') {
          crashSeenRequests.push({
            modelByteLength: msg.modelRgbaBuffer.byteLength,
            roiModelSize: msg.roi.modelSize,
          });
          setTimeout(() => this.onerror?.({ message: 'simulated transient worker crash on 384 pass' }), 0);
        }
      }
      terminate() {}
    };

    const observedClassicCalls = [];
    const observedStage3Calls = [];
    const spiedWasm = Object.create(wasmFresh);
    spiedWasm.classicFallbackMaskClipped = (modelRgba, tapX, tapY, validBounds, invertLuma) => {
      observedClassicCalls.push({ byteLength: modelRgba.byteLength, tapX, tapY });
      return wasmFresh.classicFallbackMaskClipped(modelRgba, tapX, tapY, validBounds, invertLuma);
    };
    spiedWasm.extractTightBubbleBoundsClipped = (params) => {
      observedStage3Calls.push({ size: params.size, tapX: params.tapX, tapY: params.tapY });
      return wasmFresh.extractTightBubbleBoundsClipped(params);
    };
    setMainThreadWasmForTests(spiedWasm);

    const fallbackSticker = await renderNaturalStickerForImage(img, {
      bubbleRect,
      tapPoint,
      bubbleKind: 'white',
      targetPixelScale: 1.0,
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.equal(crashSeenRequests.length, 1);
    assert.equal(crashSeenRequests[0].modelByteLength, 384 * 384 * 4);
    assert.equal(crashSeenRequests[0].roiModelSize, 384);
    assert.ok(fallbackSticker, 'Worker transient crash on 384px ROI must succeed via main-thread 256px fallback');
    assert.ok(observedClassicCalls.length >= 1, 'main-thread fallback must invoke classicFallbackMaskClipped');
    assert.equal(observedClassicCalls[0].byteLength, 256 * 256 * 4, 'fallback modelRgba must be 256x256x4');
    assert.ok(
      Math.abs(observedClassicCalls[0].tapX - expectedFallbackTapX) < 1e-3,
      `fallback tapModelX must be scaled by 256/384 (${expectedFallbackTapX.toFixed(3)}), got ${observedClassicCalls[0].tapX}`,
    );
    assert.ok(
      Math.abs(observedClassicCalls[0].tapY - expectedFallbackTapY) < 1e-3,
      `fallback tapModelY must be scaled by 256/384 (${expectedFallbackTapY.toFixed(3)}), got ${observedClassicCalls[0].tapY}`,
    );
    assert.ok(observedStage3Calls.length >= 1);
    assert.equal(observedStage3Calls[0].size, 256);
    assert.ok(Math.abs(observedStage3Calls[0].tapX - expectedFallbackTapX) < 1e-3);
    assert.ok(Math.abs(observedStage3Calls[0].tapY - expectedFallbackTapY) < 1e-3);
    assert.ok(
      iou(fallbackSticker.tightNaturalRect, bubbleRect) > 0.70,
      `Worker crash 384->256 fallback rect skewed: ${JSON.stringify(fallbackSticker.tightNaturalRect)} vs ${JSON.stringify(bubbleRect)}`,
    );
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleModelAssetLoaderForTests();
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    restoreHardware();
    wasmFresh.freeArena();
    wasmFresh.freeModel();
    assert.equal(wasmFresh.heapUsedBytes(), 0, 'WASM heap must return to 0 bytes after Wave v4-2BF P0 test');
  }
});

test('v4.5.0 Wave v4-2BF Nit: renderManualRoundedCapsuleSticker preserves probNeckWall so Worker probCache never poisons subsequent normal clicks', async () => {
  const { MABM_HEADER_BYTES, computeArch4MabmParamCounts } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { renderNaturalBubbleSticker } = await stickerPromise;

  const S = 384;
  const wasmFresh = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  const spec = computeArch4MabmParamCounts(20, 32, 64, 128, 320, 3, 24, 3, 5, 64, 4, 1);
  assert.ok(spec);
  const v4Buf = new Uint8Array(spec.fileBytes);
  v4Buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
  const view = new DataView(v4Buf.buffer);
  view.setUint32(4, 2, true);
  view.setUint32(8, 4, true);
  view.setUint32(12, S, true);
  view.setUint32(16, spec.weightCount, true);
  view.setUint32(20, spec.biasCount, true);
  view.setUint16(28, 20, true);
  view.setUint16(30, 32, true);
  view.setUint16(32, 64, true);
  view.setUint16(34, 128, true);
  view.setUint16(36, 320, true);
  view.setUint16(38, 3, true);
  view.setUint16(40, 24, true);
  view.setUint16(42, 3, true);
  view.setUint16(44, 5, true);
  view.setUint16(46, 64, true);
  view.setUint16(48, 4, true);
  view.setUint16(50, 1, true);
  view.setUint32(52, spec.scaleCount, true);
  for (let i = 0; i < spec.scaleCount; i += 1) {
    view.setUint16(MABM_HEADER_BYTES + i * 2, 0x3c00, true);
  }
  view.setUint32(24, wasmFresh.crc32(v4Buf.subarray(MABM_HEADER_BYTES)) >>> 0, true);
  assert.equal(wasmFresh.loadModel(v4Buf).loaded, true);

  // Synthetic 45-degree touching bubble pair separated ONLY by semantic probNeckWall along x + y == 384.
  const guideRgba = new Uint8ClampedArray(S * S * 4).fill(255);
  const probSticker = new Float32Array(S * S);
  const probOwnRim = new Float32Array(S * S);
  const probNeckWall = new Float32Array(S * S);
  const c1 = { x: 132, y: 132, r: 72 };
  const c2 = { x: 252, y: 252, r: 72 };
  for (let y = 0; y < S; y += 1) {
    for (let x = 0; x < S; x += 1) {
      const d1 = Math.hypot(x - c1.x, y - c1.y);
      const d2 = Math.hypot(x - c2.x, y - c2.y);
      const inB1 = d1 <= c1.r;
      const inB2 = d2 <= c2.r;
      const inNeckBridge = Math.abs(x - y) <= 18 && x >= 164 && x <= 220 && y >= 164 && y <= 220;
      const idx = y * S + x;
      if (inB1 || inB2 || inNeckBridge) probSticker[idx] = 0.96;
      if ((Math.abs(d1 - c1.r) <= 3 && !inNeckBridge) || (Math.abs(d2 - c2.r) <= 3 && !inNeckBridge)) {
        const p = idx * 4;
        guideRgba[p] = 15;
        guideRgba[p + 1] = 15;
        guideRgba[p + 2] = 15;
        if (Math.abs(d1 - c1.r) <= 3) probOwnRim[idx] = 0.9;
      }
      if (Math.abs(x + y - 384) <= 3 && x >= 150 && x <= 234 && y >= 150 && y <= 234) {
        probNeckWall[idx] = 0.92;
      }
    }
  }

  const roi = {
    roiX: 0,
    roiY: 0,
    roiSpan: S,
    hdX: 0,
    hdY: 0,
    hdW: S,
    hdH: S,
    tapModelX: c1.x,
    tapModelY: c1.y,
    modelSize: S,
    pageWidth: S,
    pageHeight: S,
  };

  // Step 1: Force Stage-3 rejection with allowManualFallback=true so renderManualRoundedCapsuleSticker runs.
  const manualFallbackWasm = Object.create(wasmFresh);
  manualFallbackWasm.forwardV4 = () => ({
    sticker: probSticker,
    ownRim: probOwnRim,
    neckWall: probNeckWall,
    size: S,
    inChannels: 5,
    outChannels: 3,
  });
  manualFallbackWasm.extractTightBoundsV4 = () => null;

  const manualOut = renderNaturalBubbleSticker(
    {
      modelRgba: guideRgba,
      hdRgba: guideRgba,
      hdPixelWidth: S,
      hdPixelHeight: S,
      roi,
      bubbleKind: 'white',
      shadowEnabled: false,
      allowManualFallback: true,
    },
    manualFallbackWasm,
  );
  assert.ok(manualOut, 'manual rounded-capsule fallback must return a rendered sticker');
  assert.equal(manualOut.usedNeuralModel, true);
  assert.equal(manualOut.gridSize, S);
  assert.equal(manualOut.probSticker, probSticker);
  assert.equal(manualOut.probRim, probOwnRim);
  assert.equal(
    manualOut.probNeckWall,
    probNeckWall,
    'renderManualRoundedCapsuleSticker must preserve probNeckWall in its output',
  );

  // Step 2: Simulate BubbleDetectorWorker.putCachedProb -> subsequent normal click hitting the SAME cacheKey.
  // If manualOut.probNeckWall were missing (undefined -> null), bubble 1 would leak across the neck into bubble 2!
  const cachedWasm = Object.create(wasmFresh);
  cachedWasm.forwardV4 = () => {
    throw new Error('forwardV4 must not be re-invoked when cachedProbSticker hits');
  };
  let receivedCachedNeckWall = null;
  cachedWasm.extractTightBoundsV4 = (params) => {
    receivedCachedNeckWall = params.probNeckWall;
    return wasmFresh.extractTightBoundsV4(params);
  };

  const normalOut = renderNaturalBubbleSticker(
    {
      modelRgba: guideRgba,
      hdRgba: guideRgba,
      hdPixelWidth: S,
      hdPixelHeight: S,
      roi,
      bubbleKind: 'white',
      shadowEnabled: false,
      allowManualFallback: false,
      cachedProbSticker: manualOut.probSticker,
      cachedProbRim: manualOut.probRim,
      cachedProbNeckWall: manualOut.probNeckWall ?? null,
      cachedGridSize: manualOut.gridSize,
      cachedUsedNeural: manualOut.usedNeuralModel,
    },
    cachedWasm,
  );
  assert.ok(normalOut, 'subsequent normal click reusing cached probabilities must succeed');
  assert.equal(receivedCachedNeckWall, probNeckWall, 'cached probNeckWall must reach extractTightBoundsV4 intact');
  assert.equal(normalOut.probNeckWall, probNeckWall);
  assert.equal(
    normalOut.cleanedSticker[c2.y * S + c2.x],
    0,
    'subsequent normal click must cut cleanly at the 45-degree neck with zero leak into bubble 2',
  );
  assert.ok(
    normalOut.tightNaturalRect.x + normalOut.tightNaturalRect.w <= 220 &&
      normalOut.tightNaturalRect.y + normalOut.tightNaturalRect.h <= 220,
    `tightNaturalRect must stay isolated to bubble 1, got ${JSON.stringify(normalOut.tightNaturalRect)}`,
  );

  wasmFresh.freeArena();
  wasmFresh.freeModel();
  assert.equal(wasmFresh.heapUsedBytes(), 0, 'WASM heap must return to 0 bytes after Wave v4-2BF Nit test');
});

// ---------------------------------------------------------------------------
// v4.5.0-rc Wave 2B/3 Adversarial Hard Gates (WASM + Web TS)
// ---------------------------------------------------------------------------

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

test('Gate-SmoothDarkOverhangVsSpikyRecall: WASM smooth anti-cases 1-3 (<=8.5px), 1px shojo (>=0.90), and spiky/urchin recall (>=0.95)', async () => {
  const wasm = await getWasm();
  const heapBefore = wasm.heapUsedBytes();
  const S = 384;
  const N = S * S;
  const probIn = new Float32Array(N);
  const rimIn = new Float32Array(N);
  const gtWhite = new Uint8Array(N);

  // Anti-case 1: Smooth oval tangent top & bottom to 5px thick horizontal black panel lines
  {
    const guide = createImage(S, S, 242);
    ellipse(guide, S, S, 192, 192, 92, 76, 12, 0);
    ellipse(guide, S, S, 192, 192, 89, 73, 252, 0);
    drawGateTextGrid(guide, S, 192, 192, 3, 4, 10, 14, 14, 7, 7);
    fillRect(guide, S, S, 20, 112, 344, 5, 10);
    fillRect(guide, S, S, 20, 268, 344, 5, 10);

    gtWhite.fill(0);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const dxIn = (x - 192) / 89;
        const dyIn = (y - 192) / 73;
        const dxOut = (x - 192) / 92;
        const dyOut = (y - 192) / 76;
        const dxSpill = (x - 192) / 117;
        const dySpill = (y - 192) / 101;
        const i = y * S + x;
        if (dxIn * dxIn + dyIn * dyIn <= 1) gtWhite[i] = 1;
        const inOval = dxOut * dxOut + dyOut * dyOut <= 1;
        const inSpill25 =
          dxSpill * dxSpill + dySpill * dySpill <= 1 ||
          (((y >= 110 && y <= 119) || (y >= 266 && y <= 275)) && x >= 75 && x <= 309);
        if (inOval) {
          probIn[i] = 0.94;
          rimIn[i] = dxIn * dxIn + dyIn * dyIn >= 0.85 ? 0.7 : 0.12;
        } else if (inSpill25) {
          probIn[i] = 0.82;
          rimIn[i] = 0.6;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 192, 192);
    const overhang1 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
    assert.ok(overhang1 <= 8.5, `Gate-1 anti1 (tangent 5px panel lines) max_overhang_px=${overhang1.toFixed(2)} > 8.5`);
    assert.equal(fgOut[(192 * S + 192) * 4 + 3], 255, 'Gate-1 anti1 center must stay opaque');
  }

  // Anti-case 2: Smooth oval tightly abutting a huge solid black schoolbag/hair mass
  {
    const guide = createImage(S, S, 238);
    fillRect(guide, S, S, 230, 96, 116, 196, 10);
    ellipse(guide, S, S, 156, 192, 78, 88, 12, 0);
    ellipse(guide, S, S, 156, 192, 75, 85, 252, 0);
    drawGateTextGrid(guide, S, 156, 192, 3, 4, 10, 14, 14, 7, 7);

    gtWhite.fill(0);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const dxIn = (x - 156) / 75;
        const dyIn = (y - 192) / 85;
        const dxOut = (x - 156) / 78;
        const dyOut = (y - 192) / 88;
        const dxSpill = (x - 156) / 103;
        const dySpill = (y - 192) / 113;
        const i = y * S + x;
        if (dxIn * dxIn + dyIn * dyIn <= 1) gtWhite[i] = 1;
        const inOval = dxOut * dxOut + dyOut * dyOut <= 1;
        const inSpill25 = dxSpill * dxSpill + dySpill * dySpill <= 1;
        if (inOval) {
          probIn[i] = 0.94;
          rimIn[i] = dxIn * dxIn + dyIn * dyIn >= 0.85 ? 0.7 : 0.12;
        } else if (inSpill25) {
          probIn[i] = 0.82;
          rimIn[i] = 0.6;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 156, 192);
    const overhang2 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
    assert.ok(overhang2 <= 8.5, `Gate-1 anti2 (abutting black bag/hair) max_overhang_px=${overhang2.toFixed(2)} > 8.5`);
  }

  // Anti-case 3: Smooth twin round bubble on pure black night sky (isBlackSurround == true)
  {
    const guide = createImage(S, S, 10);
    let rng = 0x20261215 >>> 0;
    for (let sIdx = 0; sIdx < 90; sIdx += 1) {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      const sx = 8 + ((rng >>> 16) % 368);
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      const sy = 8 + ((rng >>> 16) % 368);
      fillRect(guide, S, S, sx, sy, 2, 2, 240);
    }
    ellipse(guide, S, S, 144, 192, 76, 76, 10, 0);
    ellipse(guide, S, S, 244, 192, 68, 68, 10, 0);
    ellipse(guide, S, S, 144, 192, 72, 72, 252, 0);
    ellipse(guide, S, S, 244, 192, 64, 64, 252, 0);
    fillRect(guide, S, S, 184, 160, 28, 64, 252);
    drawGateTextGrid(guide, S, 144, 192, 3, 4, 10, 8, 12, 6, 6);
    drawGateTextGrid(guide, S, 244, 192, 3, 4, 10, 8, 12, 6, 6);

    gtWhite.fill(0);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const dL = Math.hypot(x - 144, y - 192);
        const dR = Math.hypot(x - 244, y - 192);
        const inBridge = x >= 184 && x < 212 && y >= 160 && y < 224;
        const i = y * S + x;
        const inGt = dL <= 72 || dR <= 64 || inBridge;
        if (inGt) gtWhite[i] = 1;
        const inBubble = dL <= 76 || dR <= 68 || inBridge;
        const inSpill25 = dL <= 101 || dR <= 93;
        if (inBubble) {
          probIn[i] = 0.94;
          rimIn[i] = !inGt ? 0.72 : 0.12;
        } else if (inSpill25) {
          probIn[i] = 0.82;
          rimIn[i] = 0.6;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { stage3, fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 144, 192);
    assert.equal(stage3.isDarkBubble, false, 'Gate-1 anti3 white twin bubble on night sky must stay light bubble');
    const overhang3 = computeMaxDarkOverhangPx(guide, fgOut, gtWhite, S);
    assert.ok(overhang3 <= 8.5, `Gate-1 anti3 (night-sky smooth twin) max_overhang_px=${overhang3.toFixed(2)} > 8.5`);
  }

  // Anti-case 4: 1px ultra-thin black-line shojo round bubble on white page -> recall >= 0.90 (NOT FRAMELESS_TEXT)
  {
    const guide = createImage(S, S, 248);
    let frameTotal = 0;
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const d = Math.hypot(x - 192, y - 192);
        const i = y * S + x;
        if (Math.abs(d - 82) <= 0.55) {
          setGrayPixel(guide, S, x, y, 16);
          frameTotal += 1;
        } else if (d < 81.45) {
          setGrayPixel(guide, S, x, y, 252);
        }
        if (d <= 83.5) {
          probIn[i] = 0.92;
          rimIn[i] = Math.abs(d - 82) <= 2.5 ? 0.72 : 0.1;
        } else if (d <= 88) {
          probIn[i] = 0.25;
          rimIn[i] = 0.15;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    drawGateTextGrid(guide, S, 192, 192, 3, 3, 12, 14, 14, 7, 7);
    const { stage3, fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 192, 192);
    let maxFrameRim = 0;
    let frameHit = 0;
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const d = Math.hypot(x - 192, y - 192);
        if (Math.abs(d - 82) <= 0.55) {
          const i = y * S + x;
          if (stage3.cleanedRim[i] > maxFrameRim) maxFrameRim = stage3.cleanedRim[i];
          if (fgOut[i * 4 + 3] >= 128) frameHit += 1;
        }
      }
    }
    const thinFrameRecall = frameTotal > 0 ? frameHit / frameTotal : 0;
    assert.ok(
      maxFrameRim > 0.2 && maxFrameRim <= 0.5201,
      `Gate-1 anti4 1px shojo bubble must classify SMOOTH_CONTOUR (maxFrameRim=${maxFrameRim.toFixed(3)})`,
    );
    assert.ok(
      thinFrameRecall >= 0.9,
      `Gate-1 anti4 1px thin shojo frame recall=${thinFrameRecall.toFixed(4)} < 0.90 (${frameHit}/${frameTotal})`,
    );
  }

  // Positive Case 5a: Half-flat frame + left-arc jagged white-bg burst bubble -> spike recall >= 0.95 & 0 T-rail spill
  {
    const guide = createImage(S, S, 244);
    const gtSpikeDark = new Uint8Array(N);
    const cx = 204;
    const cy = 192;
    const nTeeth = 9;
    for (let y = 0; y < S; y += 1) {
      const dy = y - cy;
      for (let x = 0; x < S; x += 1) {
        const dx = x - cx;
        const i = y * S + x;
        let inOuter = false;
        let inWhite = false;
        let isLeftSpikeTip = false;
        if (dx >= 0) {
          inOuter = dx <= 88 && Math.abs(dy) <= 74;
          inWhite = dx <= 85 && Math.abs(dy) <= 71;
        } else {
          let ang = Math.atan2(dy, dx);
          if (ang < 0) ang += 2 * Math.PI;
          const u = (ang - 0.5 * Math.PI) / Math.PI;
          const phase = (u * nTeeth) % 1;
          const tri = 1 - 2 * Math.abs(phase - 0.5);
          const rOuter = 60 + 54 * tri;
          const rWhite = 56 + 42 * tri;
          const r = Math.hypot(dx, dy);
          inOuter = r <= rOuter;
          inWhite = r <= rWhite;
          if (inOuter && !inWhite && r >= 82) isLeftSpikeTip = true;
        }
        if (inWhite) {
          setGrayPixel(guide, S, x, y, 252);
        } else if (inOuter) {
          setGrayPixel(guide, S, x, y, 12);
          if (isLeftSpikeTip) gtSpikeDark[i] = 1;
        }
        const inRightRail = y >= 114 && y <= 118 && x >= 206 && x <= 364;
        if (inRightRail) setGrayPixel(guide, S, x, y, 10);
        const inRailSpill = y >= 112 && y <= 121 && x >= 292 && x <= 345;
        if (inOuter) {
          probIn[i] = 0.92;
          rimIn[i] = !inWhite ? 0.78 : 0.14;
        } else if (inRailSpill) {
          probIn[i] = 0.82;
          rimIn[i] = 0.6;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    drawGateTextGrid(guide, S, 224, 192, 3, 4, 10, 14, 14, 7, 7);
    const { fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 224, 192);
    let spikeTot = 0;
    let spikeHit = 0;
    let flatRailSpillPx = 0;
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const i = y * S + x;
        const a = fgOut[i * 4 + 3];
        if (gtSpikeDark[i]) {
          spikeTot += 1;
          if (a >= 128) spikeHit += 1;
        }
        if (x >= 302 && x <= 360 && y >= 114 && y <= 118 && a >= 64) {
          flatRailSpillPx += 1;
        }
      }
    }
    const jaggedRecall = spikeTot > 0 ? spikeHit / spikeTot : 0;
    assert.ok(
      spikeTot >= 100 && jaggedRecall >= 0.95,
      `Gate-1 pos5a left-arc jagged spike recall=${jaggedRecall.toFixed(4)} < 0.95 (${spikeHit}/${spikeTot})`,
    );
    assert.equal(flatRailSpillPx, 0, `Gate-1 pos5a right flat T-rail must have 0 spilled px, got ${flatRailSpillPx}`);
  }

  // Positive Case 5b: 360-deg sea-urchin dense radiating fine-bristle bubble on black background -> recall >= 0.95
  {
    const guide = createImage(S, S, 10);
    ellipse(guide, S, S, 192, 192, 66, 76, 252, 0);
    drawGateTextGrid(guide, S, 192, 192, 3, 4, 10, 14, 14, 7, 7);
    const gtBristle = new Uint8Array(N);
    const bristleProbEnv = new Uint8Array(N);
    const nRays = 48;
    for (let k = 0; k < nRays; k += 1) {
      const ang = (k * 2 * Math.PI) / nRays;
      const ca = Math.cos(ang);
      const sa = Math.sin(ang);
      const rBase = 1 / Math.hypot(ca / 66, sa / 76);
      for (let dr = -2; dr <= 32; dr += 0.5) {
        const r = rBase + dr;
        const ix = Math.floor(192 + ca * r + 0.5);
        const iy = Math.floor(192 + sa * r + 0.5);
        for (let dy = -1; dy <= 1; dy += 1) {
          for (let dx = -1; dx <= 1; dx += 1) {
            if (Math.abs(dx) + Math.abs(dy) > 1) continue;
            const px = ix + dx;
            const py = iy + dy;
            if (px >= 8 && px < S - 8 && py >= 8 && py < S - 8) {
              setGrayPixel(guide, S, px, py, 248);
              if (dr >= 8 && dr <= 30) gtBristle[py * S + px] = 1;
            }
          }
        }
        for (let dy = -2; dy <= 2; dy += 1) {
          for (let dx = -2; dx <= 2; dx += 1) {
            const px = ix + dx;
            const py = iy + dy;
            if (px >= 4 && px < S - 4 && py >= 4 && py < S - 4) bristleProbEnv[py * S + px] = 1;
          }
        }
      }
    }
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const ex = (x - 192) / 67;
        const ey = (y - 192) / 77;
        const i = y * S + x;
        if (ex * ex + ey * ey <= 1) {
          probIn[i] = 0.94;
          rimIn[i] = 0.2;
        } else if (bristleProbEnv[i]) {
          probIn[i] = 0.9;
          rimIn[i] = 0.78;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 192, 192);
    let brTot = 0;
    let brHit = 0;
    for (let i = 0; i < N; i += 1) {
      if (gtBristle[i]) {
        brTot += 1;
        if (fgOut[i * 4 + 3] >= 128) brHit += 1;
      }
    }
    const urchinRecall = brTot > 0 ? brHit / brTot : 0;
    assert.ok(
      brTot >= 400 && urchinRecall >= 0.95,
      `Gate-1 pos5b 360-deg sea-urchin bristle recall=${urchinRecall.toFixed(4)} < 0.95 (${brHit}/${brTot})`,
    );
  }

  assert.equal(wasm.heapUsedBytes(), heapBefore, 'Gate-SmoothDarkOverhangVsSpikyRecall must leak 0 WASM heap bytes');
});

test('Gate-BrokenBubbleNoPanelSwallow: WASM cavHint corridor breaker + bounded hole fill + R6 area/panel/aspect breakers', async () => {
  const wasm = await getWasm();
  const {
    R6_SECOND_HOP_MIN_ASPECT,
    R6_MAX_AREA_GROWTH_RATIO,
    R6_PANEL_SWALLOW_MAX_W_RATIO,
    R6_PANEL_SWALLOW_MAX_H_RATIO,
    canAttemptSecondR6Hop,
    shouldAcceptR6ExpandedHop,
    runR6StickerHopLoop,
  } = await servicePromise;
  const heapBefore = wasm.heapUsedBytes();
  const S = 384;
  const N = S * S;

  // Part 1: WASM Surgery A cavHint panel-corridor leak circuit breaker inside [14..S-15] (open tap + R8-a kanji '回' tap)
  {
    const scene = createImage(S, S, 12);
    fillRect(scene, S, S, 14, 14, S - 28, S - 28, 252);
    outlineRect(scene, S, S, 14, 14, S - 28, S - 28, 4, 10);
    fillRect(scene, S, S, 76, 174, 232, 162, 18);
    fillRect(scene, S, S, 28, 220, 42, 118, 24);
    fillRect(scene, S, S, 314, 210, 42, 128, 24);
    ellipse(scene, S, S, 72, 112, 42, 54, 10, 0);
    ellipse(scene, S, S, 72, 112, 38, 50, 252, 0);
    drawGateTextGrid(scene, S, 72, 112, 2, 3, 12, 12, 14, 6, 6);
    ellipse(scene, S, S, 312, 112, 42, 54, 10, 0);
    ellipse(scene, S, S, 312, 112, 38, 50, 252, 0);
    drawGateTextGrid(scene, S, 312, 112, 2, 3, 12, 12, 14, 6, 6);
    ellipse(scene, S, S, 192, 90, 48, 38, 10, 0);
    ellipse(scene, S, S, 192, 90, 44, 34, 252, 0);
    fillRect(scene, S, S, 162, 114, 7, 20, 252); // 5px breach into corridor
    outlineRect(scene, S, S, 182, 80, 21, 21, 3, 10); // enclosed kanji '回'

    const expectedPureGaussCh3 = (tapX, tapY, px, py) => {
      const sRatio = S / 256;
      const sn = 14 * sRatio;
      const sf = 56 * sRatio;
      const d2 = (px - tapX) ** 2 + (py - tapY) ** 2;
      return 0.28 * Math.exp(-d2 / (2 * sn * sn)) + 0.42 * Math.exp(-d2 / (2 * sf * sf));
    };

    const inpOpen = wasm.buildMicroUNetInputRgbaV4(scene, S, 5, 214, 90, false);
    const openRightDiff = Math.abs(inpOpen[3 * N + 348 * S + 340] - expectedPureGaussCh3(214, 90, 340, 348));
    const openLeftDiff = Math.abs(inpOpen[3 * N + 348 * S + 44] - expectedPureGaussCh3(214, 90, 44, 348));
    assert.ok(openRightDiff < 1e-5, `Gate-2 Surgery A open tap right corridor must have 0 cavHint lift (diff=${openRightDiff})`);
    assert.ok(openLeftDiff < 1e-5, `Gate-2 Surgery A open tap left corridor must have 0 cavHint lift (diff=${openLeftDiff})`);

    const inpKanji = wasm.buildMicroUNetInputRgbaV4(scene, S, 5, 192, 90, false);
    const kanjiDiff = Math.abs(inpKanji[3 * N + 348 * S + 340] - expectedPureGaussCh3(192, 90, 340, 348));
    assert.ok(kanjiDiff < 1e-5, `Gate-2 Surgery A R8-a kanji tap must skip leaking corridor (diff=${kanjiDiff})`);
  }

  // Part 2: WASM Stage-3/4 bounded hole fill rejects large low-prob character silhouette & leaves neighbor bubbles at alpha=0
  {
    const stage3Scene = createImage(S, S, 12);
    fillRect(stage3Scene, S, S, 14, 14, S - 28, S - 28, 252);
    outlineRect(stage3Scene, S, S, 14, 14, S - 28, S - 28, 4, 10);
    ellipse(stage3Scene, S, S, 72, 112, 42, 54, 10, 0);
    ellipse(stage3Scene, S, S, 72, 112, 38, 50, 252, 0);
    ellipse(stage3Scene, S, S, 312, 112, 42, 54, 10, 0);
    ellipse(stage3Scene, S, S, 312, 112, 38, 50, 252, 0);
    ellipse(stage3Scene, S, S, 192, 90, 48, 38, 10, 0);
    ellipse(stage3Scene, S, S, 192, 90, 44, 34, 252, 0);
    fillRect(stage3Scene, S, S, 162, 114, 7, 20, 252);
    fillRect(stage3Scene, S, S, 156, 178, 72, 76, 18); // 5472px > 4050px character hole

    const probIn = new Float32Array(N);
    const rimIn = new Float32Array(N);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const i = y * S + x;
        const inChar = x >= 156 && x < 228 && y >= 178 && y < 254;
        const inCorridorBand = x >= 122 && x < 262 && y >= 50 && y < 292;
        const dL = Math.hypot((x - 72) / 42, (y - 112) / 54);
        const dR = Math.hypot((x - 312) / 42, (y - 112) / 54);
        if (inChar) {
          probIn[i] = 0.08;
          rimIn[i] = 0.04;
        } else if (inCorridorBand || dL <= 1 || dR <= 1) {
          probIn[i] = 0.9;
          rimIn[i] = 0.25;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { stage3, fgOut } = runWasmStage3And4(wasm, stage3Scene, probIn, rimIn, null, S, 192, 90);
    assert.ok(stage3.cleanedSticker[216 * S + 192] < 0.15, 'large low-prob character silhouette must stay un-filled in Stage-3');
    assert.equal(fgOut[(216 * S + 192) * 4 + 3], 0, 'large low-prob character silhouette must stay alpha=0 in Stage-4');
    assert.equal(fgOut[(112 * S + 72) * 4 + 3], 0, 'left neighbor bubble must stay alpha=0');
    assert.equal(fgOut[(112 * S + 312) * 4 + 3], 0, 'right neighbor bubble must stay alpha=0');
  }

  // Part 3: Web R6 hard breakers (constants, pure predicates, and runR6StickerHopLoop rollback)
  assert.equal(R6_SECOND_HOP_MIN_ASPECT, 2.2);
  assert.equal(R6_MAX_AREA_GROWTH_RATIO, 2.35);
  assert.equal(R6_PANEL_SWALLOW_MAX_W_RATIO, 0.62);
  assert.equal(R6_PANEL_SWALLOW_MAX_H_RATIO, 0.42);
  assert.equal(canAttemptSecondR6Hop(2.19), false);
  assert.equal(canAttemptSecondR6Hop(2.2), true);
  assert.equal(canAttemptSecondR6Hop(Number.NaN), false);
  assert.equal(shouldAcceptR6ExpandedHop(10000, 23500, { w: 200, h: 200 }, 1000, 1400), true);
  assert.equal(shouldAcceptR6ExpandedHop(10000, 23501, { w: 200, h: 200 }, 1000, 1400), false);
  assert.equal(shouldAcceptR6ExpandedHop(10000, 15000, { w: 630, h: 600 }, 1000, 1400), false);
  assert.equal(shouldAcceptR6ExpandedHop(10000, 15000, { w: 630, h: 200 }, 1000, 1400), true, 'wide banner strip allowed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, 15000, { w: 200, h: 700 }, 1000, 1400), true, 'tall vertical strip allowed');
  // Nit-2 fail-closed: explicit NaN / Infinity in retryEffArea or retryTightRect.{w,h} must return false,
  // while undefined / null optional fields remain tolerated for lightweight tests.
  assert.equal(shouldAcceptR6ExpandedHop(10000, Number.NaN, { w: 200, h: 200 }, 1000, 1400), false, 'NaN retryEffArea must fail-closed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, Number.POSITIVE_INFINITY, { w: 200, h: 200 }, 1000, 1400), false, '+Inf retryEffArea must fail-closed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, Number.NEGATIVE_INFINITY, { w: 200, h: 200 }, 1000, 1400), false, '-Inf retryEffArea must fail-closed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, 15000, { w: Number.NaN, h: 200 }, 1000, 1400), false, 'NaN retryTightRect.w must fail-closed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, 15000, { w: 200, h: Number.POSITIVE_INFINITY }, 1000, 1400), false, '+Inf retryTightRect.h must fail-closed');
  assert.equal(shouldAcceptR6ExpandedHop(10000, undefined, null, 1000, 1400), true, 'omitted optional fields remain compatible');

  const mkRoi = (span) => ({
    roiX: 100,
    roiY: 100,
    roiSpan: span,
    hdX: 100,
    hdY: 100,
    hdW: span,
    hdH: span,
    tapModelX: 128,
    tapModelY: 128,
    modelSize: 384,
    pageWidth: 1000,
    pageHeight: 1400,
  });
  const mkSticker = (tag, w = 160, h = 160) => ({
    rgbaBuffer: new ArrayBuffer(4),
    width: tag,
    height: tag,
    tightWidth: tag,
    tightHeight: tag,
    padLeft: 0,
    padTop: 0,
    padRight: 0,
    padBottom: 0,
    tightNaturalRect: { x: 100, y: 100, w, h },
    usedNeuralModel: true,
  });

  // 3a: Area blowup > 2.35x on Hop 1 immediately rolls back to Hop 0!
  {
    const calls = [];
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        calls.push({ span: roi.roiSpan, allowExpand });
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 10000, stage3Aspect: 1.4, tightNaturalRect: { x: 100, y: 100, w: 120, h: 168 } };
        }
        if (roi.roiSpan === 284) {
          return { kind: 'rendered', sticker: mkSticker(284), stage3EffArea: 24000, stage3Aspect: 1.5, tightNaturalRect: { x: 100, y: 100, w: 200, h: 200 } };
        }
        return { kind: 'rendered', sticker: mkSticker(200), stage3EffArea: 10000, stage3Aspect: 1.4 };
      },
      () => false,
    );
    assert.equal(res?.width, 200, 'Hop 1 area blowup (>2.35x) must roll back to clean Hop 0 sticker');
    assert.deepEqual(calls, [
      { span: 200, allowExpand: true },
      { span: 284, allowExpand: true },
      { span: 200, allowExpand: false },
    ]);
  }

  // 3b: Half-panel swallow (>0.62W && >0.42H) on Hop 1 immediately rolls back to Hop 0!
  {
    const calls = [];
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        calls.push({ span: roi.roiSpan, allowExpand });
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 10000, stage3Aspect: 1.3, tightNaturalRect: { x: 100, y: 100, w: 130, h: 169 } };
        }
        if (roi.roiSpan === 284) {
          return {
            kind: 'expand',
            expandRoi: mkRoi(403),
            stage3EffArea: 18000,
            stage3Aspect: 1.05,
            tightNaturalRect: { x: 40, y: 100, w: 650, h: 620 }, // > 620 && > 588
          };
        }
        return { kind: 'rendered', sticker: mkSticker(200), stage3EffArea: 10000, stage3Aspect: 1.3 };
      },
      () => false,
    );
    assert.equal(res?.width, 200, 'Hop 1 half-panel swallow (>0.62W && >0.42H) must roll back to clean Hop 0 sticker');
    assert.deepEqual(calls, [
      { span: 200, allowExpand: true },
      { span: 284, allowExpand: true },
      { span: 200, allowExpand: false },
    ]);
  }

  // 3c: Non-elongated bubble (aspect < 2.2) stops at Hop 1 and renders Hop 1 cleanly (never runs Hop 2)!
  {
    const calls = [];
    const res = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        calls.push({ span: roi.roiSpan, allowExpand });
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 10000, stage3Aspect: 1.5, tightNaturalRect: { x: 100, y: 100, w: 120, h: 180 } };
        }
        if (roi.roiSpan === 284 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(403), stage3EffArea: 15000, stage3Aspect: 1.6, tightNaturalRect: { x: 100, y: 100, w: 150, h: 240 } };
        }
        return { kind: 'rendered', sticker: mkSticker(roi.roiSpan), stage3EffArea: 15000, stage3Aspect: 1.6 };
      },
      () => false,
    );
    assert.equal(res?.width, 284, 'non-elongated bubble (aspect < 2.2) must stop at Hop 1');
    assert.deepEqual(calls, [
      { span: 200, allowExpand: true },
      { span: 284, allowExpand: true },
      { span: 284, allowExpand: false },
    ]);
  }

  // 3d: Slender elongated strip (aspect >= 2.2) admits Hop 2, and final Hop 2 area blowup rolls back to Hop 1!
  {
    const okRes = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 9000, stage3Aspect: 2.4, tightNaturalRect: { x: 100, y: 100, w: 70, h: 168 } };
        }
        if (roi.roiSpan === 284 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(403), stage3EffArea: 14000, stage3Aspect: 2.8, tightNaturalRect: { x: 100, y: 100, w: 75, h: 210 } };
        }
        return { kind: 'rendered', sticker: mkSticker(403, 80, 260), stage3EffArea: 20000, stage3Aspect: 3.25 };
      },
      () => false,
    );
    assert.equal(okRes?.width, 403, 'slender elongated strip (aspect >= 2.2) must be admitted to Hop 2');

    const blownRes = await runR6StickerHopLoop(
      mkRoi(200),
      async (roi, allowExpand) => {
        if (roi.roiSpan === 200 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(284), stage3EffArea: 9000, stage3Aspect: 2.4, tightNaturalRect: { x: 100, y: 100, w: 70, h: 168 } };
        }
        if (roi.roiSpan === 284 && allowExpand) {
          return { kind: 'expand', expandRoi: mkRoi(403), stage3EffArea: 14000, stage3Aspect: 2.8, tightNaturalRect: { x: 100, y: 100, w: 75, h: 210 } };
        }
        if (roi.roiSpan === 403) {
          return { kind: 'rendered', sticker: mkSticker(403, 250, 300), stage3EffArea: 36000, stage3Aspect: 1.2 };
        }
        return { kind: 'rendered', sticker: mkSticker(284, 75, 210), stage3EffArea: 14000, stage3Aspect: 2.8 };
      },
      () => false,
    );
    assert.equal(blownRes?.width, 284, 'Hop 2 area blowup (>2.35x) must roll back to clean Hop 1 sticker');
  }

  // 3e: Verify Worker onmessage forwards stage3EffArea / stage3Aspect / tightNaturalRect into renderNaturalStickerForImage R6 loop
  {
    const {
      clearBubbleDetectionCache,
      renderNaturalStickerForImage,
      resetBubbleSessionCircuitBreakerForTests,
    } = await servicePromise;
    const origDoc = globalThis.document;
    const origWin = globalThis.window;
    const restoreHw = installMockHardwareGlobals();
    const workerMsgs = [];
    globalThis.window = { location: { origin: 'http://127.0.0.1:8080', pathname: '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0001' }, innerWidth: 1000, innerHeight: 1400 };
    globalThis.document = {
      createElement() {
        let cw = 0;
        let ch = 0;
        return {
          get width() { return cw; },
          set width(v) { cw = v; },
          get height() { return ch; },
          set height(v) { ch = v; },
          getContext() {
            return {
              fillStyle: '#ffffff',
              imageSmoothingEnabled: true,
              imageSmoothingQuality: 'high',
              fillRect() {},
              drawImage() {},
              getImageData(_x, _y, w, h) {
                return { data: new Uint8ClampedArray(w * h * 4) };
              },
            };
          },
        };
      },
    };
    globalThis.Worker = class R6BreakerWorker {
      postMessage(msg) {
        if (msg?.type !== 'renderSticker') return;
        workerMsgs.push({ allowExpand: msg.allowExpand, span: msg.roi.roiSpan });
        const callNo = workerMsgs.length;
        setTimeout(() => {
          if (callNo === 1) {
            this.onmessage?.({
              data: {
                id: msg.id,
                expandRoi: { ...msg.roi, roiSpan: Math.round(msg.roi.roiSpan * 1.42) },
                stage3EffArea: 10000,
                stage3Aspect: 1.4,
                tightNaturalRect: { x: 200, y: 200, w: 100, h: 140 },
              },
            });
          } else if (callNo === 2) {
            // Simulate Hop-1 area blowup (> 2.35x) via Worker message -> must trigger rollback to Hop 0!
            this.onmessage?.({
              data: {
                id: msg.id,
                sticker: mkSticker(999, 300, 300),
                stage3EffArea: 28000,
                stage3Aspect: 1.1,
                tightNaturalRect: { x: 150, y: 150, w: 300, h: 300 },
              },
            });
          } else {
            this.onmessage?.({
              data: {
                id: msg.id,
                sticker: mkSticker(111, 100, 140),
                stage3EffArea: 10000,
                stage3Aspect: 1.4,
                tightNaturalRect: { x: 200, y: 200, w: 100, h: 140 },
              },
            });
          }
        }, 0);
      }
      terminate() {}
    };
    try {
      clearBubbleDetectionCache();
      resetBubbleSessionCircuitBreakerForTests();
      const fakeImg = {
        complete: true,
        naturalWidth: 1000,
        naturalHeight: 1400,
        src: 'blob:r6-worker-breaker',
        currentSrc: 'blob:r6-worker-breaker',
        dataset: { readerPageSrc: '/pages/r6-breaker' },
        getAttribute: (k) => (k === 'src' ? 'blob:r6-worker-breaker' : null),
      };
      const out = await renderNaturalStickerForImage(fakeImg, {
        bubbleRect: { x: 200, y: 200, w: 120, h: 140 },
        tapPoint: { x: 260, y: 270 },
        bubbleKind: 'white',
        shadowEnabled: false,
      });
      assert.equal(out?.width, 111, 'Worker onmessage area blowup must roll back to clean Hop 0 sticker');
      assert.equal(workerMsgs.length, 3);
      assert.equal(workerMsgs[2].allowExpand, false);
    } finally {
      clearBubbleDetectionCache();
      resetBubbleSessionCircuitBreakerForTests();
      globalThis.document = origDoc;
      globalThis.window = origWin;
      restoreHw();
    }
  }

  assert.equal(wasm.heapUsedBytes(), heapBefore, 'Gate-BrokenBubbleNoPanelSwallow must leak 0 WASM heap bytes');
});

test('Gate-FramelessNoForeignBarAndInteriorRescue: WASM frameless zero bar/roof + bold kanji 0 pinholes + R8-c 0.34 interior rescue', async () => {
  const wasm = await getWasm();
  const { SINGLE_TAP_TIER2_RESCUE_MIN_SCORE, evaluateSingleTapTier2RescueCandidate } = await servicePromise;
  const heapBefore = wasm.heapUsedBytes();
  const S = 384;
  const N = S * S;
  const probIn = new Float32Array(N);
  const rimIn = new Float32Array(N);

  // Part A: Open frameless text between top black panel bar & bottom black roof -> FRAMELESS_TEXT, 0 foreign bar/roof px >= 64 alpha
  {
    const guide = createImage(S, S, 252);
    fillRect(guide, S, S, 0, 76, S, 11, 10);
    fillRect(guide, S, S, 0, 278, S, 78, 12);
    drawGateTextGrid(guide, S, 192, 182, 4, 5, 14, 16, 16, 8, 8);

    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const i = y * S + x;
        const ex = (x - 192) / 76;
        const ey = (y - 182) / 96;
        const inTextRegion = ex * ex + ey * ey <= 1 && y >= 87 && y <= 277;
        const inBarRoofSpill = x >= 132 && x <= 252 && ((y >= 74 && y < 87) || (y > 277 && y <= 298));
        if (inTextRegion) {
          probIn[i] = 0.9;
          rimIn[i] = 0.35;
        } else if (inBarRoofSpill) {
          probIn[i] = 0.8;
          rimIn[i] = 0.55;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { stage3, fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 192, 182);
    let maxFramelessRim = 0;
    for (let i = 0; i < N; i += 1) {
      if (stage3.cleanedRim[i] > maxFramelessRim) maxFramelessRim = stage3.cleanedRim[i];
    }
    let foreignDarkBarRoofPx = 0;
    for (let y = 0; y < S; y += 1) {
      const inForeignBarOrRoof = (y >= 76 && y <= 86) || (y >= 278 && y <= 356);
      if (!inForeignBarOrRoof) continue;
      for (let x = 0; x < S; x += 1) {
        if (fgOut[(y * S + x) * 4 + 3] >= 64) foreignDarkBarRoofPx += 1;
      }
    }
    assert.equal(maxFramelessRim, 0, `Gate-3A must classify as FRAMELESS_TEXT (all cleanedRim == 0), got ${maxFramelessRim}`);
    assert.equal(foreignDarkBarRoofPx, 0, `Gate-3A frameless text must have 0 pixels >= 64 alpha on bar/roof, got ${foreignDarkBarRoofPx}`);
    assert.equal(fgOut[(182 * S + 192) * 4 + 3], 255, 'Gate-3A frameless text center must stay opaque');
  }

  // Part B: Bold kanji crossed black ink core with heatmap dipping to 0.30 -> Stage-3 floor >= 0.75 & 0 transparent pinholes
  {
    const guide = createImage(S, S, 190);
    ellipse(guide, S, S, 192, 192, 98, 110, 12, 0);
    ellipse(guide, S, S, 192, 192, 94, 106, 252, 0);
    fillRect(guide, S, S, 166, 180, 52, 24, 10);
    fillRect(guide, S, S, 180, 166, 24, 52, 10);
    fillRect(guide, S, S, 174, 174, 36, 36, 10);

    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const dx = (x - 192) / 98;
        const dy = (y - 192) / 110;
        const i = y * S + x;
        const inOval = dx * dx + dy * dy <= 1;
        const inBoldCore = x >= 176 && x < 208 && y >= 176 && y < 208;
        if (inBoldCore) {
          probIn[i] = 0.3;
          rimIn[i] = 0.08;
        } else if (inOval) {
          probIn[i] = 0.92;
          rimIn[i] = dx * dx + dy * dy >= 0.85 ? 0.65 : 0.12;
        } else {
          probIn[i] = 0.02;
          rimIn[i] = 0.02;
        }
      }
    }
    const { stage3, fgOut } = runWasmStage3And4(wasm, guide, probIn, rimIn, null, S, 192, 130);
    let minKanjiStage3Prob = 1;
    let pinholeCount = 0;
    for (let y = 178; y < 206; y += 1) {
      for (let x = 178; x < 206; x += 1) {
        const i = y * S + x;
        if (stage3.cleanedSticker[i] < minKanjiStage3Prob) minKanjiStage3Prob = stage3.cleanedSticker[i];
        if (fgOut[i * 4 + 3] !== 255) pinholeCount += 1;
      }
    }
    assert.ok(
      minKanjiStage3Prob >= 0.75,
      `Gate-3B Stage-3 bounded hole fill must floor bold kanji core prob >= 0.75, got ${minKanjiStage3Prob.toFixed(3)}`,
    );
    assert.equal(pinholeCount, 0, `Gate-3B bold kanji core must have 0 transparent pinholes, got ${pinholeCount}`);
  }

  // Part C: Web R8-c Tier-2 strict interior rescue (score >= 0.34, borderDistance <= 0)
  assert.equal(SINGLE_TAP_TIER2_RESCUE_MIN_SCORE, 0.34);
  const gate = { displayStyle: 'natural_sticker', wasmReady: true, unetReady: true, circuitBroken: false, toleranceNatural: 24 };
  const cand033 = { rect: { x: 100, y: 100, w: 120, h: 80 }, kind: 'local', score: 0.33, textDensity: 0 };
  const cand034 = { rect: { x: 100, y: 100, w: 120, h: 80 }, kind: 'local', score: 0.34, textDensity: 0 };
  assert.equal(evaluateSingleTapTier2RescueCandidate(cand033, 160, 140, gate), null, 'score=0.33 must return null');
  assert.equal(evaluateSingleTapTier2RescueCandidate(cand034, 98, 140, gate), null, 'borderDistance=2px must return null');
  assert.equal(evaluateSingleTapTier2RescueCandidate(cand034, 160, 140, gate), cand034, 'score=0.34 interior must return candidate');
  assert.equal(evaluateSingleTapTier2RescueCandidate(cand034, 100, 140, gate), cand034, 'score=0.34 exact border must return candidate');

  assert.equal(wasm.heapUsedBytes(), heapBefore, 'Gate-FramelessNoForeignBarAndInteriorRescue must leak 0 WASM heap bytes');
});

test('4A long-press / right-click blank pass-through: evaluateLongPressLocalCandidate, probeLocalBubbleCandidateSync, and ReaderBubbleMagnifier source contract', async () => {
  const wasm = await getWasm();
  const {
    LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE,
    SINGLE_TAP_TIER2_RESCUE_MIN_SCORE,
    clearBubbleDetectionCache,
    evaluateLongPressLocalCandidate,
    probeLocalBubbleCandidateSync,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
    tripBubbleSessionCircuitBreaker,
  } = await servicePromise;

  // Part 1: Pure evaluateLongPressLocalCandidate predicate (strict > 0.20, 24px tolerance, NaN fail-closed, independent from R8-c 0.34).
  assert.equal(LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE, 0.20);
  assert.equal(SINGLE_TAP_TIER2_RESCUE_MIN_SCORE, 0.34);

  const mkCand = (score) => ({
    rect: { x: 100, y: 100, w: 120, h: 80 },
    kind: 'local',
    score,
    textDensity: 0,
  });

  assert.equal(evaluateLongPressLocalCandidate(null, 160, 140), null, 'null candidate returns null');
  assert.equal(evaluateLongPressLocalCandidate(undefined, 160, 140), null, 'undefined candidate returns null');
  assert.equal(
    evaluateLongPressLocalCandidate(mkCand(0.20), 160, 140),
    null,
    'synthetic 0.20 Tier-3 fallback box must be strictly rejected',
  );
  assert.equal(evaluateLongPressLocalCandidate(mkCand(0.19), 160, 140), null, 'score < 0.20 returns null');
  assert.equal(evaluateLongPressLocalCandidate(mkCand(0), 160, 140), null, 'score 0 returns null');
  assert.equal(evaluateLongPressLocalCandidate(mkCand(Number.NaN), 160, 140), null, 'NaN score must fail-closed');
  assert.equal(
    evaluateLongPressLocalCandidate(mkCand(Number.POSITIVE_INFINITY), 160, 140),
    null,
    '+Infinity score must fail-closed',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(mkCand(Number.NEGATIVE_INFINITY), 160, 140),
    null,
    '-Infinity score must fail-closed',
  );

  const validCand = mkCand(0.25);
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, 160, 140),
    validCand,
    'score > 0.20 inside rect returns candidate',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, 100, 100),
    validCand,
    'score > 0.20 on rect border returns candidate',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, 76, 140),
    validCand,
    'score > 0.20 within 24px tolerance returns candidate',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, 75, 140),
    null,
    'score > 0.20 beyond 24px tolerance returns null',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, Number.NaN, 140),
    null,
    'NaN tap coordinate must fail-closed',
  );
  assert.equal(
    evaluateLongPressLocalCandidate(validCand, 160, Number.NaN),
    null,
    'NaN tapY coordinate must fail-closed',
  );

  // Part 2: probeLocalBubbleCandidateSync with real bubble_core.wasm (blank -> null, real bubble -> candidate, Tier-2 floating text -> candidate).
  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const restoreHardware = installMockHardwareGlobals();
  const heapBefore = wasm.heapUsedBytes();

  const pagesByImg = new Map();
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      let canvasW = 0;
      let canvasH = 0;
      let buffer = new Uint8ClampedArray(0);
      return {
        get width() { return canvasW; },
        set width(v) { canvasW = v; buffer = new Uint8ClampedArray(canvasW * canvasH * 4); },
        get height() { return canvasH; },
        set height(v) { canvasH = v; buffer = new Uint8ClampedArray(canvasW * canvasH * 4); },
        getContext() {
          return {
            fillStyle: '#ffffff',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect(rx, ry, rw, rh) {
              for (let y = Math.max(0, ry); y < Math.min(canvasH, ry + rh); y += 1) {
                for (let x = Math.max(0, rx); x < Math.min(canvasW, rx + rw); x += 1) {
                  const p = (y * canvasW + x) * 4;
                  buffer[p] = 255;
                  buffer[p + 1] = 255;
                  buffer[p + 2] = 255;
                  buffer[p + 3] = 255;
                }
              }
            },
            drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) {
              const src = pagesByImg.get(img);
              assert.ok(src, 'unexpected img passed to canvas.drawImage');
              for (let y = 0; y < dh; y += 1) {
                const srcY = Math.min(src.height - 1, Math.max(0, Math.floor(sy + ((y + 0.5) * sh) / dh)));
                for (let x = 0; x < dw; x += 1) {
                  const srcX = Math.min(src.width - 1, Math.max(0, Math.floor(sx + ((x + 0.5) * sw) / dw)));
                  const sp = (srcY * src.width + srcX) * 4;
                  const dp = ((dy + y) * canvasW + (dx + x)) * 4;
                  buffer[dp] = src.rgba[sp];
                  buffer[dp + 1] = src.rgba[sp + 1];
                  buffer[dp + 2] = src.rgba[sp + 2];
                  buffer[dp + 3] = src.rgba[sp + 3];
                }
              }
            },
            getImageData(_x, _y, w, h) {
              return { data: new Uint8ClampedArray(buffer.subarray(0, w * h * 4)) };
            },
          };
        },
      };
    },
  };
  globalThis.window = {
    innerWidth: 800,
    innerHeight: 1000,
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;

  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);

    const width = 600;
    const height = 800;
    const rgba = createImage(width, height, 185);
    // Outlined white bubble at (300, 140, 160, 130) centered at (380, 205).
    fillRect(rgba, width, height, 300, 140, 160, 130, 252);
    outlineRect(rgba, width, height, 296, 136, 168, 138, 4, 10);
    drawText(rgba, width, height, 380, 205, 4, 3, 10);
    // Open frameless text cluster on white paper at bottom half (no outline border -> Stage-1 misses, Step 4 Tier-2 hits).
    fillRect(rgba, width, height, 60, 520, 480, 220, 250);
    drawText(rgba, width, height, 300, 630, 6, 2, 10);

    const pageImg = {
      complete: true,
      naturalWidth: width,
      naturalHeight: height,
      src: 'blob:4a-probe-page',
      currentSrc: 'blob:4a-probe-page',
      dataset: { readerPageSrc: '/pages/4a-probe' },
      getAttribute: (name) => (name === 'src' ? 'blob:4a-probe-page' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width, height }),
    };
    pagesByImg.set(pageImg, { width, height, rgba });

    // Blank gray background -> must return null (zero synthetic 0.20 fallback).
    assert.equal(
      probeLocalBubbleCandidateSync(pageImg, 120, 320, 'rtl'),
      null,
      'probeLocalBubbleCandidateSync must return null on blank artwork area',
    );
    // Blank white margin far from frameless text -> must return null.
    assert.equal(
      probeLocalBubbleCandidateSync(pageImg, 90, 540, 'rtl'),
      null,
      'probeLocalBubbleCandidateSync must return null on empty white margin',
    );
    // Genuine outlined speech bubble -> returns candidate with score > 0.20.
    const bubbleHit = probeLocalBubbleCandidateSync(pageImg, 380, 205, 'rtl');
    assert.ok(bubbleHit && bubbleHit.score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE, `expected genuine bubble hit, got ${JSON.stringify(bubbleHit)}`);
    assert.ok(iou(bubbleHit.rect, { x: 300, y: 140, w: 160, h: 130 }) > 0.6, `unexpected bubble rect: ${JSON.stringify(bubbleHit.rect)}`);
    // Frameless floating text cluster -> Stage-4 local seed returns candidate with score > 0.20.
    const framelessHit = probeLocalBubbleCandidateSync(pageImg, 300, 630, 'rtl');
    assert.ok(
      framelessHit && framelessHit.score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE,
      `expected Tier-2 local seed hit on frameless text, got ${JSON.stringify(framelessHit)}`,
    );

    // Circuit breaker tripped -> must fail closed and return null.
    tripBubbleSessionCircuitBreaker('test-4a-cb');
    assert.equal(
      probeLocalBubbleCandidateSync(pageImg, 380, 205, 'rtl'),
      null,
      'probeLocalBubbleCandidateSync must return null when circuit breaker is tripped',
    );
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(null);
    assert.equal(
      probeLocalBubbleCandidateSync(pageImg, 380, 205, 'rtl'),
      null,
      'probeLocalBubbleCandidateSync must return null when mainThreadWasm is not warmed up',
    );
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
    await new Promise((r) => setImmediate(r));
  }
  assert.equal(wasm.heapUsedBytes(), heapBefore, '4A probeLocalBubbleCandidateSync must leak 0 WASM heap bytes');

  // Part 3: Source-level verification of ReaderBubbleMagnifier.tsx 4A contract.
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');
  const extractBlock = (src, startIdx) => {
    const arrowIdx = src.indexOf('=>', startIdx);
    const braceStart = src.indexOf('{', arrowIdx >= 0 ? arrowIdx : startIdx);
    assert.ok(braceStart >= 0, 'expected opening brace');
    let depth = 0;
    for (let i = braceStart; i < src.length; i += 1) {
      if (src[i] === '{') depth += 1;
      else if (src[i] === '}') {
        depth -= 1;
        if (depth === 0) return src.slice(braceStart, i + 1);
      }
    }
    return null;
  };

  const openLocalIdx = magnifierSrc.indexOf('const openLocalAt = useCallback(');
  assert.ok(openLocalIdx >= 0, 'ReaderBubbleMagnifier.tsx must define openLocalAt');
  const openLocalBody = extractBlock(magnifierSrc, openLocalIdx);
  assert.ok(openLocalBody, 'openLocalAt must have balanced braces');
  assert.match(
    openLocalBody,
    /const\s+allowFallback\s*=\s*options\?\.allowFallback\s*===\s*true\s*;/,
    'openLocalAt must default allowFallback to false (options?.allowFallback === true)',
  );
  assert.match(
    openLocalBody,
    /detectLocalForImage\([\s\S]{0,250}?allowFallback\s*,?\s*\}/,
    'openLocalAt must pass allowFallback to detectLocalForImage',
  );
  assert.match(
    openLocalBody,
    /!allowFallback\s*&&[\s\S]{0,120}?!Number\.isFinite\(\s*bubble\.score\s*\)\s*\|\|\s*bubble\.score\s*<=\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/,
    'openLocalAt must guard non-fallback local bubbles against <= LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE',
  );
  assert.equal(
    /allowFallback\s*:\s*true/.test(openLocalBody),
    false,
    'openLocalAt must never hardcode allowFallback: true',
  );

  // Only toggleAtViewportCenter (q hotkey) may pass allowFallback: true.
  const toggleCenterIdx = magnifierSrc.indexOf('const toggleAtViewportCenter = useCallback(');
  assert.ok(toggleCenterIdx >= 0, 'ReaderBubbleMagnifier.tsx must define toggleAtViewportCenter');
  const toggleCenterBody = extractBlock(magnifierSrc, toggleCenterIdx);
  assert.ok(toggleCenterBody, 'toggleAtViewportCenter must have balanced braces');
  assert.match(
    toggleCenterBody,
    /openLocalAt\(\s*x\s*,\s*y\s*,\s*\{\s*allowFallback:\s*true\s*\}\s*\)/,
    'toggleAtViewportCenter (q hotkey) must pass { allowFallback: true }',
  );
  const allowFallbackTrueMatches = magnifierSrc.match(/allowFallback\s*:\s*true\b/g) || [];
  assert.equal(
    allowFallbackTrueMatches.length,
    1,
    `only toggleAtViewportCenter (q hotkey) may pass allowFallback: true, found ${allowFallbackTrueMatches.length}`,
  );

  // handleTouchStart passes allowFallback: false.
  const touchStartIdx = magnifierSrc.indexOf('const handleTouchStart =');
  assert.ok(touchStartIdx >= 0, 'ReaderBubbleMagnifier.tsx must define handleTouchStart');
  const touchStartBody = extractBlock(magnifierSrc, touchStartIdx);
  assert.ok(touchStartBody, 'handleTouchStart must have balanced braces');
  assert.match(
    touchStartBody,
    /openLocalAt\(\s*start\.x\s*,\s*start\.y\s*,\s*\{\s*allowFallback:\s*false\s*\}\s*\)/,
    'handleTouchStart 520ms long-press must pass { allowFallback: false }',
  );

  // handleTouchEnd keeps both suppressBubbleClickFor and suppressBubbleSwipeFor when wasFired.
  const touchEndIdx = magnifierSrc.indexOf('const handleTouchEnd =');
  assert.ok(touchEndIdx >= 0, 'ReaderBubbleMagnifier.tsx must define handleTouchEnd');
  const touchEndBody = extractBlock(magnifierSrc, touchEndIdx);
  assert.ok(touchEndBody, 'handleTouchEnd must have balanced braces');
  assert.match(
    touchEndBody,
    /if\s*\(\s*wasFired\s*\)\s*\{[\s\S]*?suppressBubbleClickFor\(\s*800\s*\)[\s\S]*?suppressBubbleSwipeFor\(\s*900\s*\)/,
    'handleTouchEnd must maintain both suppressBubbleClickFor(800) and suppressBubbleSwipeFor(900) when wasFired',
  );

  // handleContextMenu probes synchronously and returns without preventDefault() on !hit.
  const ctxMenuIdx = magnifierSrc.indexOf('const handleContextMenu =');
  assert.ok(ctxMenuIdx >= 0, 'ReaderBubbleMagnifier.tsx must define handleContextMenu');
  const ctxMenuBody = extractBlock(magnifierSrc, ctxMenuIdx);
  assert.ok(ctxMenuBody, 'handleContextMenu must have balanced braces');
  assert.match(
    ctxMenuBody,
    /if\s*\(\s*!settingsRef\.current\.enabled\s*\|\|\s*overlayVisibleRef\.current\s*\|\|\s*hasBlockingModal\(\)\s*\)\s*return;/,
    'handleContextMenu must pass through when disabled, overlay visible, or blocking modal active',
  );
  assert.match(
    ctxMenuBody,
    /probeLocalBubbleCandidateSync\(/,
    'handleContextMenu must synchronously probe via probeLocalBubbleCandidateSync',
  );
  const notHitReturnPos = ctxMenuBody.search(/if\s*\(\s*!hit\s*\)\s*return;/);
  const preventDefaultPos = ctxMenuBody.indexOf('event.preventDefault()');
  assert.ok(
    notHitReturnPos >= 0 && preventDefaultPos > notHitReturnPos,
    'handleContextMenu must return on !hit BEFORE calling event.preventDefault() so native menu passes through',
  );
  assert.match(
    ctxMenuBody,
    /if\s*\(\s*!openRef\.current\s*\)\s*\{\s*void\s+openLocalAt\(\s*event\.clientX\s*,\s*event\.clientY\s*,\s*\{\s*allowFallback:\s*false\s*\}\s*\);/,
    'handleContextMenu must open local magnifier with { allowFallback: false } only when !openRef.current',
  );
});

test('v4.5.2 4-P1-1: baked-invert page without unfiltered bitmap propagates invertLuma, black ROI padColor, and |inv:1 cacheKey end-to-end', async () => {
  const {
    detectForImage,
    renderNaturalStickerForImage,
    registerUnfilteredPageSource,
    clearBubbleDetectionCache,
    setBubbleMagnifierEnabled,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { renderNaturalBubbleSticker } = await stickerPromise;
  const { resetBubbleModelAssetLoaderForTests } = await loaderPromise;
  const wasm = await getWasm();
  const restoreHardware = installMockHardwareGlobals();

  const width = 400;
  const height = 320;
  const origRgba = createImage(width, height, 246);
  ellipse(origRgba, width, height, 200, 160, 95, 72, 12, 6);
  drawText(origRgba, width, height, 200, 160, 4, 3, 12);

  // Simulate a mid-session baked-invert page where the displayed <img> is already inverted
  // and SpinnerImage has not captured an unfilteredBitmap yet.
  const invertedRgba = new Uint8ClampedArray(origRgba.length);
  for (let i = 0; i < origRgba.length; i += 4) {
    invertedRgba[i] = 255 - origRgba[i];
    invertedRgba[i + 1] = 255 - origRgba[i + 1];
    invertedRgba[i + 2] = 255 - origRgba[i + 2];
    invertedRgba[i + 3] = 255;
  }

  const capturedPadColors = [];
  const capturedWorkerDetectOpts = [];
  const capturedWorkerStickerReqs = [];
  let forceWorkerStickerError = false;

  const { document: originalDocument, Worker: originalWorker, window: originalWindow, fetch: originalFetch } = globalThis;
  globalThis.window = { location: { origin: 'https://reader.example', href: 'https://reader.example/reader/' } };
  globalThis.fetch = async () => ({ ok: false, status: 404 });
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      const canvas = { width: 0, height: 0 };
      let pixels = new Uint8ClampedArray(0);
      let fillStyle = '#000000';
      canvas.getContext = () => ({
        get fillStyle() {
          return fillStyle;
        },
        set fillStyle(val) {
          fillStyle = String(val);
        },
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {
          const w = Math.max(1, canvas.width);
          const h = Math.max(1, canvas.height);
          pixels = new Uint8ClampedArray(w * h * 4);
          const v = fillStyle.toLowerCase() === '#000000' ? 0 : 255;
          if (w === h && (w === 256 || w === 320 || w === 384)) {
            capturedPadColors.push(fillStyle.toLowerCase());
          }
          for (let i = 0; i < w * h * 4; i += 4) {
            pixels[i] = v;
            pixels[i + 1] = v;
            pixels[i + 2] = v;
            pixels[i + 3] = 255;
          }
        },
        drawImage(src, sx, sy, sw, sh, dx, dy, dw, dh) {
          const w = Math.max(1, canvas.width);
          const h = Math.max(1, canvas.height);
          if (pixels.length !== w * h * 4) {
            pixels = new Uint8ClampedArray(w * h * 4);
          }
          const srcData = src._rgba;
          const srcW = src.naturalWidth;
          const srcH = src.naturalHeight;
          const x0 = Math.max(0, Math.floor(dx));
          const y0 = Math.max(0, Math.floor(dy));
          const x1 = Math.min(w, Math.ceil(dx + dw));
          const y1 = Math.min(h, Math.ceil(dy + dh));
          for (let y = y0; y < y1; y += 1) {
            const sampleY = Math.min(srcH - 1, Math.max(0, Math.floor(sy + ((y - dy) / Math.max(1, dh)) * sh)));
            for (let x = x0; x < x1; x += 1) {
              const sampleX = Math.min(srcW - 1, Math.max(0, Math.floor(sx + ((x - dx) / Math.max(1, dw)) * sw)));
              const sp = (sampleY * srcW + sampleX) * 4;
              const dp = (y * w + x) * 4;
              pixels[dp] = srcData[sp];
              pixels[dp + 1] = srcData[sp + 1];
              pixels[dp + 2] = srcData[sp + 2];
              pixels[dp + 3] = 255;
            }
          }
        },
        getImageData() {
          return { data: new Uint8ClampedArray(pixels) };
        },
      });
      return canvas;
    },
  };

  globalThis.Worker = class BakedInvertMockWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (msg.type === 'initWasm' || msg.type === 'initModel' || msg.type === 'releaseArena') return;
      queueMicrotask(() => {
        if (msg.type === 'renderSticker') {
          capturedWorkerStickerReqs.push({
            cacheKey: msg.cacheKey,
            invertLuma: msg.invertLuma,
          });
          if (forceWorkerStickerError) {
            this.onmessage?.({ data: { id: msg.id, error: 'transient sticker worker crash' } });
            return;
          }
          const rendered = renderNaturalBubbleSticker(
            {
              modelRgba: new Uint8ClampedArray(msg.modelRgbaBuffer),
              hdRgba: new Uint8ClampedArray(msg.hdRgbaBuffer),
              hdPixelWidth: msg.hdPixelWidth,
              hdPixelHeight: msg.hdPixelHeight,
              roi: msg.roi,
              bubbleKind: msg.bubbleKind,
              colorFilter: msg.colorFilter,
              rgbaTint: msg.rgbaTint,
              shadowEnabled: msg.shadowEnabled,
              allowExpand: msg.allowExpand,
              allowManualFallback: msg.allowManualFallback,
              invertLuma: msg.invertLuma === true,
            },
            wasm,
          );
          if (!rendered) {
            this.onmessage?.({ data: { id: msg.id, rejected: true } });
            return;
          }
          if (rendered.expandRoi) {
            this.onmessage?.({
              data: {
                id: msg.id,
                expandRoi: rendered.expandRoi,
                stage3EffArea: rendered.stage3EffArea,
                stage3Aspect: rendered.stage3Aspect,
                tightNaturalRect: rendered.tightNaturalRect,
              },
            });
            return;
          }
          this.onmessage?.({
            data: {
              id: msg.id,
              sticker: {
                rgbaBuffer: rendered.rgbaBuffer,
                width: rendered.width,
                height: rendered.height,
                tightWidth: rendered.tightWidth,
                tightHeight: rendered.tightHeight,
                padLeft: rendered.padLeft,
                padTop: rendered.padTop,
                padRight: rendered.padRight,
                padBottom: rendered.padBottom,
                tightNaturalRect: rendered.tightNaturalRect,
                usedNeuralModel: rendered.usedNeuralModel,
              },
              stage3EffArea: rendered.stage3EffArea,
              stage3Aspect: rendered.stage3Aspect,
              tightNaturalRect: rendered.tightNaturalRect,
            },
          });
          return;
        }
        capturedWorkerDetectOpts.push(msg.options);
        const bubbles = wasm.detectBubblesRgba(
          new Uint8ClampedArray(msg.rgbaBuffer),
          msg.width,
          msg.height,
          msg.options,
        );
        this.onmessage?.({ data: { id: msg.id, bubbles } });
      });
    }
    terminate() {}
  };

  const bakedImg = {
    currentSrc: 'blob:baked-invert-page',
    src: 'blob:baked-invert-page',
    naturalWidth: width,
    naturalHeight: height,
    complete: true,
    dataset: { readerHasInvert: 'true' },
    _rgba: invertedRgba,
  };
  const normalImg = {
    currentSrc: 'https://reader.example/page/normal.png',
    src: 'https://reader.example/page/normal.png',
    naturalWidth: width,
    naturalHeight: height,
    complete: true,
    dataset: {},
    _rgba: origRgba,
  };

  try {
    resetBubbleSessionCircuitBreakerForTests();
    resetBubbleModelAssetLoaderForTests();
    setBubbleMagnifierEnabled(true);
    setMainThreadWasmForTests(wasm);
    clearBubbleDetectionCache();

    registerUnfilteredPageSource(bakedImg, {
      unfilteredSrc: '',
      unfilteredBitmap: null,
      naturalWidth: width,
      naturalHeight: height,
      hasBakedOverride: true,
      hasInvert: true,
    });

    const bubbles = await detectForImage(bakedImg, { priority: 'high', longSide: 800 });
    assert.ok(capturedWorkerDetectOpts.length >= 1, 'full-page detection must invoke worker');
    assert.equal(
      capturedWorkerDetectOpts.every((opt) => opt?.invertLuma === true),
      true,
      'runFullPageDetection must propagate invertLuma: true for baked-invert pages without unfiltered override',
    );
    assert.ok(bubbles.length >= 1, 'full-page detection with invertLuma must detect bubble on baked-invert page');
    assert.ok(
      iou(bubbles[0].rect, { x: 105, y: 88, w: 190, h: 144 }) > 0.65,
      `detected bubble rect mismatch: ${JSON.stringify(bubbles[0].rect)}`,
    );

    const sticker = await renderNaturalStickerForImage(bakedImg, {
      bubbleRect: bubbles[0].rect,
      tapPoint: { x: 200, y: 160 },
      bubbleKind: 'white',
      targetPixelScale: 1,
      colorFilter: { invert: true },
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.ok(sticker, 'worker sticker render must succeed on baked-invert page');
    assert.ok(capturedWorkerStickerReqs.length >= 1);
    assert.equal(
      capturedWorkerStickerReqs.every((r) => r.invertLuma === true && r.cacheKey.endsWith('|inv:1')),
      true,
      `worker sticker requests must carry invertLuma: true and |inv:1 cacheKey, got ${JSON.stringify(capturedWorkerStickerReqs)}`,
    );
    assert.equal(
      capturedPadColors.every((c) => c === '#000000'),
      true,
      `readSquareModelRoi must pad baked-invert ROI with #000000, got ${JSON.stringify(capturedPadColors)}`,
    );
    assert.ok(
      iou(sticker.tightNaturalRect, { x: 105, y: 88, w: 190, h: 144 }) > 0.6,
      `baked-invert sticker tight rect IoU too low: ${JSON.stringify(sticker.tightNaturalRect)}`,
    );

    // Exercise main-thread fallback with transient worker error.
    capturedPadColors.length = 0;
    forceWorkerStickerError = true;
    const fallbackSticker = await renderNaturalStickerForImage(bakedImg, {
      bubbleRect: bubbles[0].rect,
      tapPoint: { x: 200, y: 160 },
      bubbleKind: 'white',
      targetPixelScale: 1,
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.ok(fallbackSticker, 'main-thread fallback sticker must succeed with invertLuma: true');
    assert.equal(
      capturedPadColors.every((c) => c === '#000000'),
      true,
      'fallback readSquareModelRoi must also pad baked-invert ROI with #000000',
    );

    // Non-inverted control image keeps #ffffff padColor, |inv:0 cacheKey, and invertLuma: false.
    forceWorkerStickerError = false;
    capturedPadColors.length = 0;
    capturedWorkerStickerReqs.length = 0;
    const normalSticker = await renderNaturalStickerForImage(normalImg, {
      bubbleRect: { x: 105, y: 88, w: 190, h: 144 },
      tapPoint: { x: 200, y: 160 },
      bubbleKind: 'white',
      targetPixelScale: 1,
      shadowEnabled: false,
      devicePixelRatio: 1,
    });
    assert.ok(normalSticker, 'control normal sticker must render');
    assert.equal(
      capturedWorkerStickerReqs.every((r) => r.invertLuma === false && r.cacheKey.endsWith('|inv:0')),
      true,
      `normal sticker requests must carry invertLuma: false and |inv:0, got ${JSON.stringify(capturedWorkerStickerReqs)}`,
    );
    assert.equal(
      capturedPadColors.every((c) => c === '#ffffff'),
      true,
      `normal ROI must pad with #ffffff, got ${JSON.stringify(capturedPadColors)}`,
    );
  } finally {
    setMainThreadWasmForTests(null);
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    resetBubbleModelAssetLoaderForTests();
    Object.assign(globalThis, { document: originalDocument, Worker: originalWorker, window: originalWindow, fetch: originalFetch });
    restoreHardware();
  }
});

test('v4.5.2 4-P1-3: WASM NaN propagation triggers automatic classic 256 CV fallback with zero heap leak', async () => {
  const { renderNaturalBubbleSticker, computeNaturalStickerRoi } = await stickerPromise;
  const wasm = await getWasmWithModel();
  wasm.freeArena();
  const heapBefore = wasm.heapUsedBytes();

  // 1. Real bubble_core.wasm forwardV4 must propagate NaN from poisoned input (never wash to 0/1/80).
  const gridSize = wasm.modelInputSize();
  const inCh = wasm.modelInChannels();
  const poisonedTensor = new Float32Array(inCh * gridSize * gridSize);
  poisonedTensor[0] = Number.NaN;
  const nanOut = wasm.forwardV4(poisonedTensor);
  let foundNan = false;
  for (let i = 0; i < nanOut.sticker.length; i += 1) {
    if (Number.isNaN(nanOut.sticker[i])) {
      foundNan = true;
      break;
    }
  }
  assert.equal(foundNan, true, 'real bubble_core.wasm forwardV4 must preserve NaN from non-finite input');
  wasm.freeArena();
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'forwardV4 NaN path must leak 0 bytes on WASM heap');

  // 2. When forwardV4 emits NaN (e.g., MHSA Softmax overflow), renderNaturalBubbleSticker must
  //    automatically degrade via hasOnlyFiniteValues to classic 256 CV fallback cleanly.
  const pageW = 400;
  const pageH = 320;
  const pageRgba = createImage(pageW, pageH, 245);
  ellipse(pageRgba, pageW, pageH, 200, 160, 90, 68, 12, 6);
  drawText(pageRgba, pageW, pageH, 200, 160, 4, 3, 12);

  const roi = computeNaturalStickerRoi(
    { x: 110, y: 92, w: 180, h: 136 },
    pageW,
    pageH,
    { x: 200, y: 160 },
    1.48,
    gridSize,
  );
  const modelRgba = buildModelRgbaFromPage({ width: pageW, height: pageH, rgba: pageRgba }, roi, gridSize);
  const hdRgba = new Uint8ClampedArray(roi.hdW * roi.hdH * 4);
  for (let y = 0; y < roi.hdH; y += 1) {
    for (let x = 0; x < roi.hdW; x += 1) {
      const sp = ((roi.hdY + y) * pageW + (roi.hdX + x)) * 4;
      const dp = (y * roi.hdW + x) * 4;
      hdRgba[dp] = pageRgba[sp];
      hdRgba[dp + 1] = pageRgba[sp + 1];
      hdRgba[dp + 2] = pageRgba[sp + 2];
      hdRgba[dp + 3] = 255;
    }
  }

  let forwardV4Called = false;
  let classicFallbackCalled = false;
  const nanProxyWasm = new Proxy(wasm, {
    get(target, prop, receiver) {
      if (prop === 'forwardV4') {
        return () => {
          forwardV4Called = true;
          const sticker = new Float32Array(gridSize * gridSize);
          sticker.fill(0.5);
          sticker[0] = Number.NaN;
          return { sticker, ownRim: null, neckWall: null };
        };
      }
      if (prop === 'classicFallbackMaskClipped') {
        return (...args) => {
          classicFallbackCalled = true;
          return target.classicFallbackMaskClipped(...args);
        };
      }
      const val = Reflect.get(target, prop, receiver);
      return typeof val === 'function' ? val.bind(target) : val;
    },
  });

  const degraded = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba,
      hdPixelWidth: roi.hdW,
      hdPixelHeight: roi.hdH,
      roi,
      bubbleKind: 'white',
      shadowEnabled: false,
      allowExpand: false,
    },
    nanProxyWasm,
  );
  assert.equal(forwardV4Called, true);
  assert.equal(classicFallbackCalled, true, 'NaN neural output must trigger classic 256 CV fallback');
  assert.ok(degraded, 'classic 256 CV fallback must produce a valid sticker');
  assert.equal(degraded.usedNeuralModel, false);
  assert.equal(degraded.gridSize, 256);
  wasm.freeArena();
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'WASM heap must remain 0 B leaked after NaN fallback');
});

test('v4.5.2 4-P2-5: loadBubbleCoreWasmFromUrl enforces strict same-origin with location and http(s) suffix in pure Node', async () => {
  const { loadBubbleCoreWasmFromUrl } = await wasmPromise;
  const wasmBuf = fs.readFileSync(WASM_PATH);
  const originalWindow = globalThis.window;
  const originalSelf = globalThis.self;
  const originalLocation = globalThis.location;
  const originalFetch = globalThis.fetch;

  const fetched = [];
  globalThis.fetch = async (url) => {
    fetched.push(String(url));
    return {
      ok: true,
      arrayBuffer: async () => wasmBuf.buffer.slice(wasmBuf.byteOffset, wasmBuf.byteOffset + wasmBuf.byteLength),
    };
  };

  try {
    // 1. Browser/Worker context with location: strict same-origin + exact suffix + no query/hash + no opaque origin.
    globalThis.window = {
      location: { origin: 'https://reader.example', href: 'https://reader.example/reader/series/1/book/2' },
    };
    globalThis.self = undefined;
    globalThis.location = undefined;

    const okAbs = await loadBubbleCoreWasmFromUrl('https://reader.example/reader/models/bubble_core.wasm');
    assert.ok(okAbs.abiVersion() >= 2);
    const okRel = await loadBubbleCoreWasmFromUrl('./models/bubble_core.wasm');
    assert.ok(okRel.abiVersion() >= 2);
    assert.deepEqual(fetched, [
      'https://reader.example/reader/models/bubble_core.wasm',
      'https://reader.example/reader/series/1/book/models/bubble_core.wasm',
    ]);

    for (const badUrl of [
      'https://evil.example/reader/models/bubble_core.wasm',
      'http://reader.example/reader/models/bubble_core.wasm',
      'https://reader.example/reader/models/bubble_core.wasm?cb=1',
      'https://reader.example/reader/models/bubble_core.wasm#frag',
      'https://reader.example/reader/models/other.wasm',
      'javascript:alert(1)//models/bubble_core.wasm',
      '',
    ]) {
      await assert.rejects(
        () => loadBubbleCoreWasmFromUrl(badUrl),
        /Rejected non-allowlisted bubble WASM URL/,
        `expected rejection for ${badUrl}`,
      );
    }

    // Opaque origin ('null') must always be rejected.
    globalThis.window = { location: { origin: 'null', href: 'null' } };
    await assert.rejects(
      () => loadBubbleCoreWasmFromUrl('https://reader.example/models/bubble_core.wasm'),
      /Rejected non-allowlisted bubble WASM URL/,
      'opaque origin="null" must be rejected',
    );

    // 2. Pure Node context (no window/self/globalThis.location): only http:/https: + suffix + no query/hash.
    globalThis.window = undefined;
    globalThis.self = undefined;
    globalThis.location = undefined;

    const nodeHttps = await loadBubbleCoreWasmFromUrl('https://reader.example/reader/models/bubble_core.wasm');
    assert.ok(nodeHttps.abiVersion() >= 2);
    const nodeHttp = await loadBubbleCoreWasmFromUrl('http://127.0.0.1:8080/models/bubble_core.wasm');
    assert.ok(nodeHttp.abiVersion() >= 2);

    for (const badNodeUrl of [
      'file:///tmp/models/bubble_core.wasm',
      'data:application/wasm,/models/bubble_core.wasm',
      'https://reader.example/models/bubble_core.wasm?v=1',
      'https://reader.example/models/bubble_core.wasm#h',
      '/models/bubble_core.wasm',
    ]) {
      await assert.rejects(
        () => loadBubbleCoreWasmFromUrl(badNodeUrl),
        /Rejected non-allowlisted bubble WASM URL/,
        `expected pure-Node rejection for ${badNodeUrl}`,
      );
    }
  } finally {
    globalThis.window = originalWindow;
    globalThis.self = originalSelf;
    globalThis.location = originalLocation;
    globalThis.fetch = originalFetch;
  }
});

test('v4.5.2 4-P2-5: BubbleDetectorWorker decouples wasmInitPromise from model loading and attributes model OOM to oom:true', async () => {
  const vm = require('node:vm');
  const { WasmOomError, isWasmOomError } = await wasmPromise;
  const workerRawTs = fs.readFileSync(path.join(hostDir, 'BubbleDetectorWorker.ts'), 'utf8');
  const workerStripped =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(workerRawTs)
      : workerRawTs;
  // Strip ES import/export statements so we can run BubbleDetectorWorker logic with injected mocks in a VM.
  const workerBody = workerStripped
    .replace(/^import\s+[\s\S]*?from\s+['"][^'"]+['"];\s*$/gm, '')
    .replace(/^export\s+/gm, '');

  function createWorkerHarness({ instantiateImpl, loadUrlImpl, renderStickerImpl }) {
    const posted = [];
    const scope = {
      onmessage: null,
      postMessage(msg) {
        posted.push(msg);
      },
    };
    const sandbox = {
      self: scope,
      ArrayBuffer,
      Uint8ClampedArray,
      Float32Array,
      Map,
      Error,
      Promise,
      Math,
      instantiateBubbleCoreWasmFromBytes: instantiateImpl,
      loadBubbleCoreWasmFromUrl: loadUrlImpl,
      isWasmOomError,
      renderNaturalBubbleSticker: renderStickerImpl,
    };
    vm.runInNewContext(workerBody, sandbox);
    assert.equal(typeof scope.onmessage, 'function');
    return {
      posted,
      async send(data) {
        scope.onmessage({ data });
        // Drain microtask queue for serialChain.
        for (let i = 0; i < 8; i += 1) {
          await Promise.resolve();
        }
      },
    };
  }

  // Scenario A: initWasm succeeds, then initModel hits WasmOomError -> deferred to next request with id as oom:true (NOT wasmLoadFailed).
  {
    let instantiateCalls = 0;
    const fakeWasm = {
      loadModel() {
        throw new WasmOomError('model weights OOM');
      },
      detectBubblesRgba() {
        return [];
      },
      freeArena() {},
    };
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      loadUrlImpl: async () => fakeWasm,
      renderStickerImpl: () => null,
    });
    await h.send({ type: 'initWasm', wasmBuffer: new ArrayBuffer(16) });
    await h.send({ type: 'initModel', modelBuffer: new ArrayBuffer(64) });
    assert.equal(h.posted.length, 0, 'initWasm/initModel without id must not post unsolicited messages');
    await h.send({
      type: 'renderSticker',
      id: 11,
      modelRgbaBuffer: new ArrayBuffer(16),
      hdRgbaBuffer: new ArrayBuffer(16),
      hdPixelWidth: 2,
      hdPixelHeight: 2,
      roi: {},
    });
    assert.equal(h.posted.length, 1);
    assert.equal(h.posted[0].id, 11);
    assert.equal(h.posted[0].oom, true, 'initModel OOM must be reported as oom: true');
    assert.notEqual(h.posted[0].wasmLoadFailed, true, 'initModel OOM must NOT be misattributed as wasmLoadFailed');
    assert.equal(instantiateCalls, 1, 'wasmInstance must remain intact after model OOM');
  }

  // Scenario B: initModel arrives BEFORE WASM init, deferred loadPendingModelIntoWasm throws WasmOomError
  // during renderSticker -> oom:true AND wasmInitPromise is NOT clobbered for subsequent detect.
  {
    let instantiateCalls = 0;
    let modelLoadCalls = 0;
    const fakeWasm = {
      loadModel() {
        modelLoadCalls += 1;
        throw new WasmOomError('deferred model OOM');
      },
      detectBubblesRgba() {
        return [{ id: 'b1', kind: 'white', score: 0.9, rect: { x: 1, y: 1, w: 10, h: 10 } }];
      },
      freeArena() {},
    };
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      loadUrlImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      renderStickerImpl: () => null,
    });
    await h.send({ type: 'initModel', modelBuffer: new ArrayBuffer(64) });
    await h.send({
      type: 'renderSticker',
      id: 21,
      wasmUrl: 'https://reader.example/models/bubble_core.wasm',
      modelRgbaBuffer: new ArrayBuffer(16),
      hdRgbaBuffer: new ArrayBuffer(16),
      hdPixelWidth: 2,
      hdPixelHeight: 2,
      roi: {},
    });
    assert.equal(instantiateCalls, 1);
    assert.equal(modelLoadCalls, 1);
    assert.equal(h.posted[0].id, 21);
    assert.equal(h.posted[0].oom, true);
    assert.notEqual(h.posted[0].wasmLoadFailed, true);

    // Subsequent detect must reuse the already-initialized wasmInstance without re-instantiating.
    await h.send({
      type: 'detect',
      id: 22,
      width: 2,
      height: 2,
      rgbaBuffer: new ArrayBuffer(16),
      options: {},
    });
    assert.equal(instantiateCalls, 1, 'wasmInitPromise must remain decoupled from model load OOM');
    assert.equal(h.posted[1].id, 22);
    assert.equal(h.posted[1].bubbles.length, 1);
  }

  // Scenario C: Non-OOM WASM load failure reports wasmLoadFailed:true (not oom:true).
  {
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        throw new Error('network failed');
      },
      loadUrlImpl: async () => {
        throw new Error('HTTP 503');
      },
      renderStickerImpl: () => null,
    });
    await h.send({
      type: 'detect',
      id: 31,
      width: 2,
      height: 2,
      rgbaBuffer: new ArrayBuffer(16),
      wasmUrl: 'https://reader.example/models/bubble_core.wasm',
      options: {},
    });
    assert.equal(h.posted[0].id, 31);
    assert.equal(h.posted[0].wasmLoadFailed, true);
    assert.notEqual(h.posted[0].oom, true);
  }

  // Scenario D (R2-P2): initWasm instantiation throws WasmOomError -> subsequent renderSticker / detect
  // (both without wasmUrl and with wasmUrl) must immediately report oom:true (NOT wasmLoadFailed)
  // and NEVER trigger a second .wasm fetch/instantiation (§6.14 wasmFetches <= 1).
  const r2p2Cases = [
    { name: 'url_init_then_renderSticker_no_url', initVia: 'url', op: 'renderSticker', withOpUrl: false },
    { name: 'url_init_then_renderSticker_with_url', initVia: 'url', op: 'renderSticker', withOpUrl: true },
    { name: 'url_init_then_detect_no_url', initVia: 'url', op: 'detect', withOpUrl: false },
    { name: 'url_init_then_detect_with_url', initVia: 'url', op: 'detect', withOpUrl: true },
    { name: 'bytes_init_then_renderSticker_with_url', initVia: 'bytes', op: 'renderSticker', withOpUrl: true },
    { name: 'bytes_init_then_detect_with_url', initVia: 'bytes', op: 'detect', withOpUrl: true },
  ];
  for (let idx = 0; idx < r2p2Cases.length; idx += 1) {
    const tc = r2p2Cases[idx];
    let instantiateCalls = 0;
    let loadUrlCalls = 0;
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        throw new WasmOomError(`wasm bytes OOM (${tc.name})`);
      },
      loadUrlImpl: async () => {
        loadUrlCalls += 1;
        throw new WasmOomError(`wasm url OOM (${tc.name})`);
      },
      renderStickerImpl: () => null,
    });

    if (tc.initVia === 'url') {
      await h.send({ type: 'initWasm', wasmUrl: 'https://reader.example/models/bubble_core.wasm' });
    } else {
      await h.send({ type: 'initWasm', wasmBuffer: new ArrayBuffer(16) });
    }
    assert.equal(h.posted.length, 0, `${tc.name}: initWasm OOM must defer until next request with id`);

    const reqId = 100 + idx;
    const urlField = tc.withOpUrl ? { wasmUrl: 'https://reader.example/models/bubble_core.wasm' } : {};
    if (tc.op === 'renderSticker') {
      await h.send({
        type: 'renderSticker',
        id: reqId,
        ...urlField,
        modelRgbaBuffer: new ArrayBuffer(16),
        hdRgbaBuffer: new ArrayBuffer(16),
        hdPixelWidth: 2,
        hdPixelHeight: 2,
        roi: {},
      });
    } else {
      await h.send({
        type: 'detect',
        id: reqId,
        ...urlField,
        width: 2,
        height: 2,
        rgbaBuffer: new ArrayBuffer(16),
        options: {},
      });
    }

    assert.equal(h.posted.length, 1, `${tc.name}: expected exactly one response`);
    assert.equal(h.posted[0].id, reqId, `${tc.name}: response id mismatch`);
    assert.equal(h.posted[0].oom, true, `${tc.name}: initWasm OOM must report oom: true`);
    assert.notEqual(
      h.posted[0].wasmLoadFailed,
      true,
      `${tc.name}: initWasm OOM must NOT be masked as wasmLoadFailed`,
    );
    if (tc.initVia === 'url') {
      assert.equal(loadUrlCalls, 1, `${tc.name}: must NOT trigger a second .wasm fetch`);
      assert.equal(instantiateCalls, 0, `${tc.name}: unexpected bytes instantiation`);
    } else {
      assert.equal(instantiateCalls, 1, `${tc.name}: must NOT trigger a second bytes instantiation`);
      assert.equal(loadUrlCalls, 0, `${tc.name}: must NOT trigger any .wasm URL fetch after bytes OOM`);
    }
  }
});

test('PC right-click overlay piercing, cold-WASM warmup handoff, and blank-area native menu pass-through', async () => {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  // 1. Source contract: handleContextMenu and handleMove pierce overlays via findPageImageAt (zero nearestPageImageFromTarget).
  assert.equal(
    magnifierSrc.includes('nearestPageImageFromTarget'),
    false,
    'ReaderBubbleMagnifier.tsx must replace nearestPageImageFromTarget with findPageImageAt everywhere',
  );
  const extractBlock = (src, anchor) => {
    const idx = src.indexOf(anchor);
    assert.ok(idx >= 0, `expected ${anchor}`);
    const arrow = src.indexOf('=>', idx);
    const start = src.indexOf('{', arrow >= 0 ? arrow : idx);
    let depth = 0;
    for (let i = start; i < src.length; i += 1) {
      if (src[i] === '{') depth += 1;
      else if (src[i] === '}') {
        depth -= 1;
        if (depth === 0) return src.slice(start, i + 1);
      }
    }
    return '';
  };
  const ctxBody = extractBlock(magnifierSrc, 'const handleContextMenu =');
  assert.match(ctxBody, /findPageImageAt\(\s*event\.clientX\s*,\s*event\.clientY\s*\)/);
  assert.match(ctxBody, /isMainThreadWasmReady\(\)/);
  assert.match(ctxBody, /runColdWasmContextMenuProbe\(/);
  const ptrBody = extractBlock(magnifierSrc, 'const handlePointerDown =');
  assert.match(ptrBody, /warmMainThreadWasm\(\)/);
  const moveBody = extractBlock(magnifierSrc, 'const handleMove =');
  assert.match(moveBody, /findPageImageAt\(\s*event\.clientX\s*,\s*event\.clientY\s*\)/);

  // 2. Execute REAL exported findPageImageAt & runColdWasmContextMenuProbe from ReaderBubbleMagnifier.tsx.
  const extractExportedFn = (src, signaturePrefix) => {
    const start = src.indexOf(signaturePrefix);
    assert.ok(start >= 0, `expected ${signaturePrefix}`);
    const bodyStart = src.indexOf('{', src.indexOf(')', start));
    assert.ok(bodyStart >= 0, `expected body for ${signaturePrefix}`);
    let depth = 0;
    for (let i = bodyStart; i < src.length; i += 1) {
      if (src[i] === '{') depth += 1;
      else if (src[i] === '}') {
        depth -= 1;
        if (depth === 0) return src.slice(start, i + 1).replace(/^export\s+/, '');
      }
    }
    throw new Error(`unbalanced braces in ${signaturePrefix}`);
  };
  const findPageImageAtJs = moduleApi.stripTypeScriptTypes(
    extractExportedFn(magnifierSrc, 'export function findPageImageAt('),
  );
  const runColdProbeJs = moduleApi.stripTypeScriptTypes(
    extractExportedFn(magnifierSrc, 'export async function runColdWasmContextMenuProbe('),
  );
  const findPageImageAtReal = new Function(`${findPageImageAtJs}\nreturn findPageImageAt;`)();
  const runColdWasmContextMenuProbeReal = new Function(`${runColdProbeJs}\nreturn runColdWasmContextMenuProbe;`)();

  const overlayEl = { tagName: 'DIV', dataset: {}, closest: () => null };
  const edgeMaskEl = { tagName: 'DIV', dataset: {}, closest: () => null };
  const pageImgEl = { tagName: 'IMG', dataset: { readerPageImage: 'true' }, closest: () => null };
  const originalDocument = globalThis.document;
  try {
    globalThis.document = {
      elementsFromPoint: (x, y) => (x >= 100 && y >= 100 ? [overlayEl, edgeMaskEl, pageImgEl] : [overlayEl]),
      elementFromPoint: () => overlayEl,
    };
    assert.equal(
      findPageImageAtReal(240, 320),
      pageImgEl,
      'REAL findPageImageAt must pierce transparent overlay & edge mask to find underlying page <img>',
    );
    assert.equal(
      findPageImageAtReal(20, 20),
      null,
      'REAL findPageImageAt must return null when no page image lies under cursor',
    );
  } finally {
    globalThis.document = originalDocument;
  }

  // 2b. Behavioral verification of REAL runColdWasmContextMenuProbe (hit, blank pass-through, stale abort).
  let openCalls = 0;
  const hitOutcome = await runColdWasmContextMenuProbeReal({
    warmWasm: async () => ({ ok: true }),
    isStillValid: () => true,
    probeSync: () => ({ rect: { x: 10, y: 10, w: 80, h: 60 }, score: 0.85, kind: 'white', textDensity: 0 }),
    openLocal: () => {
      openCalls += 1;
    },
    displayStyle: 'natural_sticker',
  });
  assert.equal(hitOutcome, 'opened-sync-hit');
  assert.equal(openCalls, 1, 'cold-WASM right-click hitting bubble after warmup must open local magnifier');

  // Stale session (page turned / overlay opened while WASM was warming) -> aborts cleanly with 0 opens.
  const staleOutcome = await runColdWasmContextMenuProbeReal({
    warmWasm: async () => ({ ok: true }),
    isStillValid: () => false,
    probeSync: () => ({ rect: { x: 10, y: 10, w: 80, h: 60 }, score: 0.85, kind: 'white', textDensity: 0 }),
    openLocal: () => {
      openCalls += 1;
    },
    displayStyle: 'natural_sticker',
  });
  assert.equal(staleOutcome, 'aborted');
  assert.equal(openCalls, 1, 'stale cold-WASM handoff must never open ghost popup');

  // Blank miss in classic_card mode after warmup -> does not open popup.
  const classicMiss = await runColdWasmContextMenuProbeReal({
    warmWasm: async () => ({ ok: true }),
    isStillValid: () => true,
    probeSync: () => null,
    openLocal: () => {
      openCalls += 1;
    },
    displayStyle: 'classic_card',
  });
  assert.equal(classicMiss, 'miss');
  assert.equal(openCalls, 1, 'blank right-click in classic_card must stay closed');

  // Natural sticker mode miss on CV after warmup -> delegates once to openLocal (strictly neural-gated).
  const neuralAttempt = await runColdWasmContextMenuProbeReal({
    warmWasm: async () => ({ ok: true }),
    isStillValid: () => true,
    probeSync: () => null,
    openLocal: () => {
      openCalls += 1;
    },
    displayStyle: 'natural_sticker',
  });
  assert.equal(neuralAttempt, 'attempted-neural');
  assert.equal(openCalls, 2);

  // 3. Behavioral verification of cold-WASM warmup & warmMainThreadWasm/isMainThreadWasmReady exports in BubbleDetectionService.
  const {
    isMainThreadWasmReady,
    warmMainThreadWasm,
    setMainThreadWasmForTests,
    resetBubbleSessionCircuitBreakerForTests,
  } = await servicePromise;
  const wasm = await getWasm();
  const restoreHardware = installMockHardwareGlobals();
  try {
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(null);
    assert.equal(isMainThreadWasmReady(), false, 'cold mainThreadWasm must report ready=false');
    setMainThreadWasmForTests(wasm);
    assert.equal(isMainThreadWasmReady(), true, 'warm mainThreadWasm must report ready=true');
    assert.equal(await warmMainThreadWasm(), wasm, 'warmMainThreadWasm must resolve existing ready instance');
  } finally {
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    restoreHardware();
  }
});

test('3A unified tap-centered 384px local neural fallback on oversized CV reject / half-panel swallow and CV miss', async () => {
  const { computeTapCenteredLocalRoi } = await geometryPromise;
  const {
    isOversizedBubbleRect,
    isHalfPanelSwallowRect,
    renderNaturalStickerForImage,
    probeTapCenteredNeuralBubble,
    clearBubbleDetectionCache,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { loadBubbleModelAsset, getLoadedBubbleModelHeader, resetBubbleModelAssetLoaderForTests } = await loaderPromise;
  const restoreHardware = installMockHardwareGlobals();

  // 1. Pure ROI geometry parity with Android BubbleGeometry.computeTapCenteredFallbackRoi.
  const roi384 = computeTapCenteredLocalRoi({ x: 500, y: 700 }, 1000, 1500, 384);
  assert.ok(roi384, 'computeTapCenteredLocalRoi must return valid ROI');
  assert.equal(roi384.roiSpan, 450, 'span = round(0.45 * 1000) = 450');
  assert.equal(roi384.modelSize, 384);
  assert.ok(Math.abs(roi384.tapModelX - 192) <= 1, `tap must land dead-center X on 384 grid, got ${roi384.tapModelX}`);
  assert.ok(Math.abs(roi384.tapModelY - 192) <= 1, `tap must land dead-center Y on 384 grid, got ${roi384.tapModelY}`);
  assert.equal(computeTapCenteredLocalRoi({ x: Number.NaN, y: 100 }, 1000, 1500, 384), null);
  assert.equal(isOversizedBubbleRect({ w: 800, h: 900 }, 1000, 1500), true);
  assert.equal(isOversizedBubbleRect({ w: 200, h: 180 }, 1000, 1500), false);
  assert.equal(isHalfPanelSwallowRect({ w: 650, h: 660 }, 1000, 1500), true);
  assert.equal(isHalfPanelSwallowRect({ w: 700, h: 300 }, 1000, 1500), false);

  // 2. End-to-end Worker harness verifying:
  //    (a) Oversized CV box returning Stage-3 rejected triggers ONE tap-centered 384px neural rescue pass.
  //    (b) Oversized CV box returning half-panel swallow triggers ONE tap-centered 384px neural rescue pass,
  //        and returns null if neural rescue also rejects (never leaks half-panel swallow).
  //    (c) probeTapCenteredNeuralBubble returns tight neural candidate when neural succeeds and null on blank.
  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const seenStickerRois = [];
  let workerMode = 'reject_then_rescue';
  const mabmBytes = fs.readFileSync(MABM_PATH);
  const wasmBytes = fs.readFileSync(WASM_PATH);

  globalThis.window = {
    innerWidth: 1000,
    innerHeight: 1500,
    location: { origin: 'https://reader.example', href: 'https://reader.example/reader/', pathname: '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0001' },
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;
  globalThis.fetch = async (url) => {
    const s = String(url);
    if (s.endsWith('/models/bubble_micro_unet_v2.mabm')) {
      return { ok: true, arrayBuffer: async () => mabmBytes.buffer.slice(mabmBytes.byteOffset, mabmBytes.byteOffset + mabmBytes.byteLength) };
    }
    if (s.endsWith('/models/bubble_core.wasm')) {
      return { ok: true, arrayBuffer: async () => wasmBytes.buffer.slice(wasmBytes.byteOffset, wasmBytes.byteOffset + wasmBytes.byteLength) };
    }
    return { ok: false, arrayBuffer: async () => new ArrayBuffer(0) };
  };
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        fillStyle: '#ffffff',
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {},
        drawImage() {},
        getImageData: (_x, _y, w, h) => ({ data: new Uint8ClampedArray(Math.max(1, w) * Math.max(1, h) * 4) }),
      });
      return c;
    },
  };
  globalThis.Worker = class MockNeuralFallbackWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (!msg || (msg.type !== 'renderSticker' && msg.type !== 'probeStage3')) return;
      if (msg.type === 'probeStage3') {
        assert.equal(msg.hdRgbaBuffer, undefined, 'probeStage3 must not transfer HD RGBA buffer');
      }
      seenStickerRois.push(msg.roi);
      const callIdx = seenStickerRois.length;
      queueMicrotask(() => {
        if (!this.onmessage) return;
        const makeStickerPayload = (tightRect, usedNeuralModel) => ({
          type: 'stickerResult',
          id: msg.id,
          sticker: {
            rgbaBuffer: new ArrayBuffer(16),
            width: 2,
            height: 2,
            tightWidth: 2,
            tightHeight: 2,
            padLeft: 0,
            padTop: 0,
            padRight: 0,
            padBottom: 0,
            tightNaturalRect: tightRect,
            usedNeuralModel,
          },
          stage3EffArea: tightRect.w * tightRect.h,
          stage3Aspect: Math.max(tightRect.w / tightRect.h, tightRect.h / tightRect.w),
          tightNaturalRect: tightRect,
        });
        const makeStage3Payload = (tightRect, usedNeuralModel) => ({
          type: 'stage3ProbeResult',
          id: msg.id,
          stage3Valid: true,
          tightNaturalRect: tightRect,
          usedNeuralModel,
          stage3EffArea: tightRect.w * tightRect.h,
          stage3Aspect: Math.max(tightRect.w / tightRect.h, tightRect.h / tightRect.w),
        });
        if (msg.type === 'probeStage3') {
          if (workerMode === 'direct_neural_hit') {
            this.onmessage({ data: makeStage3Payload({ x: 435, y: 635, w: 130, h: 135 }, true) });
          } else {
            this.onmessage({ data: { type: 'stage3ProbeResult', id: msg.id, stage3Valid: false, rejected: true } });
          }
          return;
        }
        if (workerMode === 'reject_then_rescue') {
          if (callIdx === 1) {
            this.onmessage({ data: { type: 'stickerResult', id: msg.id, sticker: null } });
          } else {
            this.onmessage({ data: makeStickerPayload({ x: 430, y: 630, w: 140, h: 140 }, true) });
          }
        } else if (workerMode === 'swallow_then_rescue') {
          if (callIdx === 1) {
            this.onmessage({ data: makeStickerPayload({ x: 50, y: 100, w: 720, h: 720 }, true) });
          } else {
            this.onmessage({ data: makeStickerPayload({ x: 440, y: 640, w: 120, h: 130 }, true) });
          }
        } else if (workerMode === 'swallow_then_reject') {
          if (callIdx === 1) {
            this.onmessage({ data: makeStickerPayload({ x: 50, y: 100, w: 720, h: 720 }, true) });
          } else {
            this.onmessage({ data: { type: 'stickerResult', id: msg.id, sticker: null } });
          }
        } else if (workerMode === 'direct_neural_hit') {
          this.onmessage({ data: makeStickerPayload({ x: 435, y: 635, w: 130, h: 135 }, true) });
        } else {
          this.onmessage({ data: { type: 'stickerResult', id: msg.id, sticker: null } });
        }
      });
    }
    terminate() {}
  };

  try {
    resetBubbleModelAssetLoaderForTests();
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(null);
    const loadedModel = await loadBubbleModelAsset();
    assert.ok(loadedModel, 'bundled arch=4 384x384 .mabm must load via BubbleModelAssetLoader');
    const activeInputSize = getLoadedBubbleModelHeader()?.inputSize ?? 256;

    const fakeImg = {
      complete: true,
      naturalWidth: 1000,
      naturalHeight: 1500,
      src: 'blob:3a-tap-fallback',
      currentSrc: 'blob:3a-tap-fallback',
      dataset: { readerPageSrc: '/pages/3a-tap-fallback' },
      getAttribute: (n) => (n === 'src' ? 'blob:3a-tap-fallback' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 1000, height: 1500 }),
    };

    // (a) Oversized CV box Stage-3 reject -> rescued via tap-centered local neural ROI.
    seenStickerRois.length = 0;
    workerMode = 'reject_then_rescue';
    const rescuedA = await renderNaturalStickerForImage(fakeImg, {
      bubbleRect: { x: 40, y: 80, w: 820, h: 900 },
      tapPoint: { x: 500, y: 700 },
      allowManualFallback: false,
    });
    assert.ok(rescuedA && rescuedA.usedNeuralModel, 'expected tap-centered neural rescue on Stage-3 reject');
    assert.equal(seenStickerRois.length, 2, 'must run initial ROI + 1 tap-centered rescue pass');
    assert.equal(seenStickerRois[1].roiSpan, 450);
    assert.equal(seenStickerRois[1].modelSize, activeInputSize);
    assert.equal(rescuedA.tightNaturalRect.w, 140);

    // (b) Oversized CV box half-panel swallow -> rescued via tap-centered neural ROI.
    seenStickerRois.length = 0;
    workerMode = 'swallow_then_rescue';
    const rescuedB = await renderNaturalStickerForImage(fakeImg, {
      bubbleRect: { x: 40, y: 80, w: 820, h: 900 },
      tapPoint: { x: 500, y: 700 },
      allowManualFallback: false,
    });
    assert.ok(rescuedB && rescuedB.tightNaturalRect.w === 120, 'expected clean rescued bubble instead of half-panel swallow');
    assert.equal(seenStickerRois.length, 2);

    // (c) Half-panel swallow whose neural rescue also rejects -> must return null (zero swallow leak).
    seenStickerRois.length = 0;
    workerMode = 'swallow_then_reject';
    const rejectedC = await renderNaturalStickerForImage(fakeImg, {
      bubbleRect: { x: 40, y: 80, w: 820, h: 900 },
      tapPoint: { x: 500, y: 700 },
      allowManualFallback: false,
    });
    assert.equal(rejectedC, null, 'must return null when both oversized box and tap-centered rescue fail');

    // (d) probeTapCenteredNeuralBubble: neural hit returns score 0.50 tight candidate; blank returns null.
    seenStickerRois.length = 0;
    workerMode = 'direct_neural_hit';
    const neuralHit = await probeTapCenteredNeuralBubble(fakeImg, 500, 700);
    assert.ok(neuralHit && neuralHit.score === 0.5 && neuralHit.rect.w === 130, 'expected tight neural bubble hit');
    assert.equal(seenStickerRois.length, 1, 'probeTapCenteredNeuralBubble must execute exactly 1 bounded pass');

    seenStickerRois.length = 0;
    workerMode = 'blank_reject';
    const blankMiss = await probeTapCenteredNeuralBubble(fakeImg, 500, 700);
    assert.equal(blankMiss, null, 'probeTapCenteredNeuralBubble must return null on blank negative');
  } finally {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    resetBubbleModelAssetLoaderForTests();
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
  }
});

test('3A WASM post-processing regressions: c02 bold kanji no hollow holes, c41 conjoined right-lobe at S=384, C4/C6 hair & woods zero false hits', async () => {
  const wasm = await getWasm();
  const {
    probeLocalBubbleCandidateSync,
    clearBubbleDetectionCache,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const restoreHardware = installMockHardwareGlobals();
  const heapBefore = wasm.heapUsedBytes();

  // 1. c02/c21: interior 26x30 bold black kanji inside white bubble keeps 0 hollow transparent pixels.
  {
    const S = 256;
    const hd = createImage(S, S, 185);
    fillRect(hd, S, S, 28, 108, 30, 40, 10); // external dark hair overhang
    ellipse(hd, S, S, 128, 128, 74, 74, 12, 0);
    ellipse(hd, S, S, 128, 128, 70, 70, 252, 0);
    fillRect(hd, S, S, 115, 113, 26, 30, 8); // thick bold black interior kanji
    const prob = new Float32Array(S * S);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const dx = (x - 128) / 72;
        const dy = (y - 128) / 72;
        const inBubble = dx * dx + dy * dy <= 1.0;
        const inHair = x >= 44 && x < 58 && y >= 114 && y < 142;
        prob[y * S + x] = inBubble || inHair ? 0.92 : 0.02;
      }
    }
    const out = wasm.applyGuidedStickerCutoutDualClipped({
      srcRgba: hd,
      srcW: S,
      srcH: S,
      probSticker: prob,
      probRim: null,
      gridSize: S,
      roiX: 0,
      roiY: 0,
      roiSpan: S,
      cropX: 0,
      cropY: 0,
      cropW: S,
      cropH: S,
      isDarkBubble: false,
      dropShadow: false,
      invertLuma: false,
    });
    assert.ok(out && out.length === S * S * 4, 'c02 WASM cutout must succeed');
    let hollow = 0;
    for (let y = 115; y < 141; y += 1) {
      for (let x = 117; x < 139; x += 1) {
        if (out[(y * S + x) * 4 + 3] < 200) hollow += 1;
      }
    }
    assert.equal(hollow, 0, `c02 WASM interior bold kanji must have 0 hollow alpha pixels, got ${hollow}`);
  }

  // 2. c41: conjoined twin-lobe bubble at S=384 with noisy pNeck=0.56 over bright open waist preserves right lobe.
  {
    const S = 384;
    const guide = createImage(S, S, 180);
    ellipse(guide, S, S, 130, 192, 68, 76, 12, 0);
    ellipse(guide, S, S, 254, 192, 68, 76, 12, 0);
    ellipse(guide, S, S, 130, 192, 64, 72, 252, 0);
    ellipse(guide, S, S, 254, 192, 64, 72, 252, 0);
    fillRect(guide, S, S, 184, 189, 17, 7, 252);
    const prob = new Float32Array(S * S);
    const neckNoisy = new Float32Array(S * S);
    const neckStrong = new Float32Array(S * S);
    for (let y = 0; y < S; y += 1) {
      for (let x = 0; x < S; x += 1) {
        const i = y * S + x;
        const d1x = (x - 130) / 65;
        const d1y = (y - 192) / 73;
        const d2x = (x - 254) / 65;
        const d2y = (y - 192) / 73;
        const inL1 = d1x * d1x + d1y * d1y <= 1.0;
        const inL2 = d2x * d2x + d2y * d2y <= 1.0;
        const inWaist = x >= 184 && x < 201 && y >= 189 && y < 196;
        prob[i] = inL1 || inL2 || inWaist ? 0.90 : 0.02;
        const atSeam = x >= 190 && x <= 194 && y >= 160 && y <= 224;
        neckNoisy[i] = atSeam ? 0.56 : 0.02;
        neckStrong[i] = atSeam ? 0.90 : 0.02;
      }
    }
    const openRes = wasm.extractTightBoundsV4({
      probSticker: prob,
      probNeckWall: neckNoisy,
      guideRgba: guide,
      size: S,
      isDarkBubble: 0,
      tapX: 130,
      tapY: 192,
      validX0: 0,
      validY0: 0,
      validX1: S,
      validY1: S,
    });
    assert.ok(openRes && openRes.maxX >= 310, `c41 WASM must preserve right lobe across bright waist, got ${JSON.stringify(openRes && { minX: openRes.minX, maxX: openRes.maxX })}`);
    const cutRes = wasm.extractTightBoundsV4({
      probSticker: prob,
      probNeckWall: neckStrong,
      guideRgba: guide,
      size: S,
      isDarkBubble: 0,
      tapX: 130,
      tapY: 192,
      validX0: 0,
      validY0: 0,
      validX1: S,
      validY1: S,
    });
    assert.ok(cutRes && cutRes.maxX <= 202, `c41 WASM strong seam pNeck=0.90 must still cut cleanly, got ${JSON.stringify(cutRes && { minX: cutRes.minX, maxX: cutRes.maxX })}`);
  }

  // 3. C4/C6: black hair specular shine ribbons & scattered woods/twigs return null on probeLocalBubbleCandidateSync.
  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const pagesByImg = new Map();
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      let data = new Uint8ClampedArray(0);
      c.getContext = () => ({
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        drawImage(src, sx, sy, sw, sh, dx, dy, dw, dh) {
          const entry = pagesByImg.get(src);
          const outW = Math.max(1, Math.round(dw));
          const outH = Math.max(1, Math.round(dh));
          data = new Uint8ClampedArray(outW * outH * 4);
          for (let y = 0; y < outH; y += 1) {
            const srcY = Math.min(entry.height - 1, Math.max(0, Math.floor(sy + ((y + 0.5) * sh) / outH)));
            for (let x = 0; x < outW; x += 1) {
              const srcX = Math.min(entry.width - 1, Math.max(0, Math.floor(sx + ((x + 0.5) * sw) / outW)));
              const sIdx = (srcY * entry.width + srcX) * 4;
              const dIdx = (y * outW + x) * 4;
              data[dIdx] = entry.rgba[sIdx];
              data[dIdx + 1] = entry.rgba[sIdx + 1];
              data[dIdx + 2] = entry.rgba[sIdx + 2];
              data[dIdx + 3] = 255;
            }
          }
        },
        getImageData: () => ({ data }),
      });
      return c;
    },
  };
  globalThis.window = {
    innerWidth: 640,
    innerHeight: 800,
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;

  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);

    const w = 640;
    const h = 800;
    const hairRgba = createImage(w, h, 248);
    ellipse(hairRgba, w, h, 320, 400, 120, 140, 14, 0);
    fillRect(hairRgba, w, h, 250, 340, 22, 3, 245);
    fillRect(hairRgba, w, h, 300, 360, 24, 3, 245);
    fillRect(hairRgba, w, h, 280, 395, 21, 3, 245);
    fillRect(hairRgba, w, h, 330, 420, 23, 3, 245);
    fillRect(hairRgba, w, h, 265, 450, 20, 3, 245);
    const hairImg = {
      complete: true,
      naturalWidth: w,
      naturalHeight: h,
      src: 'blob:c6-hair',
      currentSrc: 'blob:c6-hair',
      dataset: { readerPageSrc: '/pages/c6-hair' },
      getAttribute: (n) => (n === 'src' ? 'blob:c6-hair' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: w, height: h }),
    };
    pagesByImg.set(hairImg, { width: w, height: h, rgba: hairRgba });
    assert.equal(
      probeLocalBubbleCandidateSync(hairImg, 320, 400, 'rtl'),
      null,
      'C4/C6 black hair specular shine must return null (never swallow native contextmenu)',
    );

    const woodsRgba = createImage(w, h, 248);
    fillRect(woodsRgba, w, h, 252, 336, 3, 28, 15);
    fillRect(woodsRgba, w, h, 274, 342, 4, 4, 15);
    fillRect(woodsRgba, w, h, 362, 345, 3, 32, 15);
    fillRect(woodsRgba, w, h, 378, 360, 4, 5, 15);
    fillRect(woodsRgba, w, h, 256, 444, 5, 4, 15);
    fillRect(woodsRgba, w, h, 370, 448, 3, 26, 15);
    const woodsImg = {
      complete: true,
      naturalWidth: w,
      naturalHeight: h,
      src: 'blob:c6-woods',
      currentSrc: 'blob:c6-woods',
      dataset: { readerPageSrc: '/pages/c6-woods' },
      getAttribute: (n) => (n === 'src' ? 'blob:c6-woods' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: w, height: h }),
    };
    pagesByImg.set(woodsImg, { width: w, height: h, rgba: woodsRgba });
    assert.equal(
      probeLocalBubbleCandidateSync(woodsImg, 320, 400, 'rtl'),
      null,
      'C4/C6 scattered woods/twigs on bright sky must return null (never swallow native contextmenu)',
    );
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
    await new Promise((r) => setImmediate(r));
  }
  assert.equal(wasm.heapUsedBytes(), heapBefore, '3A WASM post-processing regressions must leak 0 heap bytes');
});

test('Wave A2: sanitizeStage1CandidateForTapRoi clamps bloated boxes with 1:1 Android parity and respects Rev441-P1-3 stale-tap guard', async () => {
  const { sanitizeStage1CandidateForTapRoi, computeNaturalStickerRoi } = await stickerPromise;

  // 1. Normal box (below all bloated thresholds) -> untouched, lockSeedToExactTap === false.
  const normalRect = { x: 200, y: 300, w: 200, h: 160 };
  const normalRes = sanitizeStage1CandidateForTapRoi({
    rect: normalRect,
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 250,
    tapY: 350,
  });
  assert.equal(normalRes.isBloated, false);
  assert.equal(normalRes.lockSeedToExactTap, false);
  assert.deepEqual(normalRes.effectiveRect, normalRect);

  // Exact non-bloated boundary: w = 0.42 * 1000 = 420, h = 460 <= 504, area = 0.138 <= 0.14.
  const boundaryRect = { x: 200, y: 200, w: 420, h: 460 };
  const boundaryRes = sanitizeStage1CandidateForTapRoi({
    rect: boundaryRect,
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 300,
    tapY: 300,
  });
  assert.equal(boundaryRes.isBloated, false);
  assert.equal(boundaryRes.lockSeedToExactTap, false);

  // 2. Bloated width (> 0.42 * pageWidth) -> clamped to localSide = 280 around tap, lockSeedToExactTap === true.
  const wideRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 100, y: 300, w: 430, h: 200 },
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 260,
    tapY: 400,
  });
  assert.equal(wideRes.isBloated, true);
  assert.equal(wideRes.lockSeedToExactTap, true);
  assert.deepEqual(wideRes.effectiveRect, { x: 120, y: 300, w: 280, h: 200 });

  // 3. Bloated height (> 0.36 * pageHeight) -> clamped around tap.
  const tallRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 200, y: 100, w: 200, h: 520 },
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 300,
    tapY: 350,
  });
  assert.equal(tallRes.isBloated, true);
  assert.equal(tallRes.lockSeedToExactTap, true);
  assert.deepEqual(tallRes.effectiveRect, { x: 200, y: 210, w: 200, h: 280 });

  // 4. Bloated area (> 0.14) while w <= 0.42*W && h <= 0.36*H (410 * 490 / 1,400,000 = 0.1435).
  const areaRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 200, y: 200, w: 410, h: 490 },
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 380,
    tapY: 420,
  });
  assert.equal(areaRes.isBloated, true);
  assert.equal(areaRes.lockSeedToExactTap, true);
  assert.deepEqual(areaRes.effectiveRect, { x: 240, y: 280, w: 280, h: 280 });

  // 5. Low strokeFillRatio bloated box (areaRatio > 0.055 && strokeFillRatio < 0.14).
  const sparseRect = { x: 200, y: 200, w: 300, h: 300 }; // areaRatio = 0.0643
  const sparseBloated = sanitizeStage1CandidateForTapRoi({
    rect: sparseRect,
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 350,
    tapY: 350,
    strokeFillRatio: 0.09,
  });
  assert.equal(sparseBloated.isBloated, true);
  assert.equal(sparseBloated.lockSeedToExactTap, true);
  assert.deepEqual(sparseBloated.effectiveRect, { x: 210, y: 210, w: 280, h: 280 });

  const sparseHealthy = sanitizeStage1CandidateForTapRoi({
    rect: sparseRect,
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 350,
    tapY: 350,
    strokeFillRatio: 0.14,
  });
  assert.equal(sparseHealthy.isBloated, false);
  assert.equal(sparseHealthy.lockSeedToExactTap, false);

  const smallSparse = sanitizeStage1CandidateForTapRoi({
    rect: { x: 200, y: 200, w: 200, h: 200 }, // areaRatio = 0.0286 <= 0.055
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 300,
    tapY: 300,
    strokeFillRatio: 0.05,
  });
  assert.equal(smallSparse.isBloated, false);

  // 6. Edge clamping near page corner & min 64x64 enforcement + localSide floor/cap (240 / 520).
  const cornerRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 0, y: 0, w: 600, h: 700 },
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 10,
    tapY: 12,
  });
  assert.equal(cornerRes.isBloated, true);
  assert.ok(cornerRes.effectiveRect.x >= 0 && cornerRes.effectiveRect.y >= 0);
  assert.ok(cornerRes.effectiveRect.x + cornerRes.effectiveRect.w <= 1000);
  assert.ok(cornerRes.effectiveRect.y + cornerRes.effectiveRect.h <= 1400);
  assert.deepEqual(cornerRes.effectiveRect, { x: 0, y: 0, w: 150, h: 152 });

  const thinStripRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 10, y: 100, w: 32, h: 600 },
    pageWidth: 1000,
    pageHeight: 1400,
    tapX: 22,
    tapY: 300,
  });
  assert.equal(thinStripRes.isBloated, true);
  assert.ok(thinStripRes.effectiveRect.w >= 64, `expected min width >= 64, got ${thinStripRes.effectiveRect.w}`);
  assert.ok(thinStripRes.effectiveRect.x >= 0 && thinStripRes.effectiveRect.x + thinStripRes.effectiveRect.w <= 1000);

  const bigPageRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 100, y: 100, w: 1400, h: 1400 },
    pageWidth: 2400,
    pageHeight: 3200,
    tapX: 800,
    tapY: 800,
  });
  assert.equal(bigPageRes.effectiveRect.w, 520, 'localSide must cap at 520 on large pages');
  assert.equal(bigPageRes.effectiveRect.h, 520);

  const smallPageRes = sanitizeStage1CandidateForTapRoi({
    rect: { x: 20, y: 20, w: 400, h: 400 },
    pageWidth: 600,
    pageHeight: 800,
    tapX: 220,
    tapY: 220,
  });
  assert.equal(smallPageRes.effectiveRect.w, 240, 'localSide must floor at 240 on small pages');
  assert.equal(smallPageRes.effectiveRect.h, 240);

  // 7. Integration with computeNaturalStickerRoi:
  //    (a) Bloated box with tap inside locks seed strictly to exact tap (disabling 0.30*bubbleCenter pull)
  //        and frames ROI around clamped effectiveRect.
  const bloatedBox = { x: 100, y: 100, w: 460, h: 520 };
  const tap = { x: 180, y: 220 };
  const roiBloated = computeNaturalStickerRoi(bloatedBox, 1000, 1400, tap);
  const seedX = roiBloated.roiX + (roiBloated.tapModelX / 256) * roiBloated.roiSpan;
  const seedY = roiBloated.roiY + (roiBloated.tapModelY / 256) * roiBloated.roiSpan;
  assert.ok(Math.abs(seedX - tap.x) < 1e-3, `bloated seedX must lock to exact tap ${tap.x}, got ${seedX}`);
  assert.ok(Math.abs(seedY - tap.y) < 1e-3, `bloated seedY must lock to exact tap ${tap.y}, got ${seedY}`);
  assert.equal(roiBloated.roiSpan, Math.round(260 * 1.48), 'roiSpan must derive from clamped effectiveRect (w=220, h=260)');
  assert.ok(
    Math.abs(roiBloated.roiX + roiBloated.roiSpan * 0.5 - tap.x) <= 1 &&
      Math.abs(roiBloated.roiY + roiBloated.roiSpan * 0.5 - tap.y) <= 1,
    'bloated Stage-1 ROI center must anchor strictly on tap even when clipped by bloated box edge',
  );

  //    (b) Stale tap outside bloatedBox + margin (Rev441-P1-3 stepping) must NOT clamp to stale tap.
  const staleTap = { x: 960, y: 1360 };
  const roiStale = computeNaturalStickerRoi(bloatedBox, 1000, 1400, staleTap);
  const staleCenterX = roiStale.roiX + roiStale.roiSpan * 0.5;
  const staleCenterY = roiStale.roiY + roiStale.roiSpan * 0.5;
  assert.ok(Math.abs(staleCenterX - 330) <= 1, `stale tap must preserve bubble centerX=330, got ${staleCenterX}`);
  assert.ok(Math.abs(staleCenterY - 360) <= 1, `stale tap must preserve bubble centerY=360, got ${staleCenterY}`);
});

test('Wave A2 C4: maybeReplaySwallowedReaderTapOnStage3Veto guards 420ms, scroll<=6px, generation, wasPopupOpenAtTap & re-entrancy', async () => {
  const interactionSrc = fs.readFileSync(path.join(hostDir, 'BubbleInteraction.ts'), 'utf8');
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  const markJs = extractExportedTsFunction(interactionSrc, 'markSyntheticBlankTapEvent');
  const isMarkJs = extractExportedTsFunction(interactionSrc, 'isSyntheticBlankTapEvent');
  const replayJs = extractExportedTsFunction(interactionSrc, 'maybeReplaySwallowedReaderTapOnStage3Veto');
  const regJs = extractExportedTsFunction(interactionSrc, 'registerBubbleClickHandler');
  const consumeJs = extractExportedTsFunction(interactionSrc, 'consumeBubbleClick');
  const suppressJs = extractExportedTsFunction(interactionSrc, 'suppressBubbleClickFor');

  const harness = new Function(`
    const BLANK_TAP_REPLAY_MAX_AGE_MS = 420;
    const BLANK_TAP_REPLAY_MAX_SCROLL_DELTA = 6;
    let clickHandler = null;
    let suppressClickUntil = 0;
    let syntheticBlankTapEvents = new WeakSet();
    ${markJs}
    ${isMarkJs}
    ${replayJs}
    ${regJs}
    ${consumeJs}
    ${suppressJs}
    return {
      markSyntheticBlankTapEvent,
      isSyntheticBlankTapEvent,
      maybeReplaySwallowedReaderTapOnStage3Veto,
      registerBubbleClickHandler,
      consumeBubbleClick,
      suppressBubbleClickFor,
    };
  `)();

  const dispatched = [];
  const dispatch = (x, y) => dispatched.push({ x, y });
  const baseIntent = {
    generation: 7,
    clientX: 312,
    clientY: 488,
    scrollX: 100,
    scrollY: 240,
    timestampMs: 10_000,
    wasPopupOpenAtTap: false,
  };

  // 1. Replays when <= 420ms, stationary (<= 6px), matching generation, !wasPopupOpenAtTap.
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_420, dispatch, {
      currentScrollX: 106,
      currentScrollY: 234,
      isPopupOpen: false,
      routeUnchanged: true,
    }),
    true,
  );
  assert.deepEqual(dispatched, [{ x: 312, y: 488 }]);

  // 2. Refuses when wasPopupOpenAtTap === true (1A deterministic close must NEVER replay).
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(
      { ...baseIntent, wasPopupOpenAtTap: true },
      7,
      10_120,
      dispatch,
      { currentScrollX: 100, currentScrollY: 240 },
    ),
    false,
  );

  // 3. Refuses when > 420ms (421ms).
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_421, dispatch, {
      currentScrollX: 100,
      currentScrollY: 240,
    }),
    false,
  );

  // 4. Refuses when generation mismatches.
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 8, 10_100, dispatch, {
      currentScrollX: 100,
      currentScrollY: 240,
    }),
    false,
  );

  // 5. Refuses when scroll delta > 6px on either axis.
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_100, dispatch, {
      currentScrollX: 107,
      currentScrollY: 240,
    }),
    false,
  );
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_100, dispatch, {
      currentScrollX: 100,
      currentScrollY: 247,
    }),
    false,
  );

  // 6. Refuses when a popup opened or route changed.
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_100, dispatch, {
      currentScrollX: 100,
      currentScrollY: 240,
      isPopupOpen: true,
    }),
    false,
  );
  assert.equal(
    harness.maybeReplaySwallowedReaderTapOnStage3Veto(baseIntent, 7, 10_100, dispatch, {
      currentScrollX: 100,
      currentScrollY: 240,
      routeUnchanged: false,
    }),
    false,
  );
  assert.equal(dispatched.length, 1, 'none of the refused cases may dispatch a blank tap');

  // 7. Re-entrancy guard: marked synthetic event passes straight through consumeBubbleClick even with handler & suppression.
  let handlerCalls = 0;
  harness.registerBubbleClickHandler(() => {
    handlerCalls += 1;
    return true;
  });
  harness.suppressBubbleClickFor(5000);
  const normalEv = { preventDefault() {} };
  assert.equal(harness.consumeBubbleClick(normalEv), true, 'normal suppressed event is consumed');
  const syntheticEv = { preventDefault() {} };
  harness.markSyntheticBlankTapEvent(syntheticEv);
  assert.equal(harness.isSyntheticBlankTapEvent(syntheticEv), true);
  assert.equal(harness.consumeBubbleClick(syntheticEv), false, 'marked synthetic replay must pass through consumeBubbleClick');
  assert.equal(handlerCalls, 0, 'marked synthetic replay must not re-enter clickHandler');

  // 8. Source wiring contract in ReaderBubbleMagnifier.tsx.
  assert.match(magnifierSrc, /maybeReplaySwallowedReaderTapOnStage3Veto\s*\(/);
  assert.match(magnifierSrc, /markSyntheticBlankTapEvent\s*\(/);
  assert.match(magnifierSrc, /wasPopupOpenAtTap:\s*false/);
});

test('Wave A2 C6: 180ms prewarm verdict cache TTL/bucketing, AbortController cancel, Stage-3-only probe (no Stage-4 HD cutout), and zero activation outside bubble mode', async () => {
  const {
    STAGE3_PREWARM_DELAY_MS,
    STAGE3_PREWARM_MOVE_TOLERANCE_PX,
    STAGE3_PREWARM_VERDICT_TTL_MS,
    buildStage3PrewarmVerdictKey,
    setStage3PrewarmVerdict,
    getStage3PrewarmVerdict,
    clearStage3PrewarmVerdict,
    shouldStartStage3Prewarm,
    shouldAllowContextMenuPassThroughFromVerdict,
    prewarmStage3VerdictForImage,
    setBubbleMagnifierEnabled,
    clearBubbleDetectionCache,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  assert.equal(STAGE3_PREWARM_DELAY_MS, 180);
  assert.equal(STAGE3_PREWARM_MOVE_TOLERANCE_PX, 8);
  assert.equal(STAGE3_PREWARM_VERDICT_TTL_MS, 2500);

  // 1. Coordinate bucketing (Math.round(nat / 8)), single-entry eviction, and 2500ms TTL.
  clearStage3PrewarmVerdict();
  assert.equal(buildStage3PrewarmVerdictKey('pageA', 100, 200), 'pageA|13,25');
  setStage3PrewarmVerdict('pageA', 100, 200, 'vetoed', 5000);
  // Same 8px bucket (101/8 = 12.625 -> 13; 198/8 = 24.75 -> 25) hits within 2500ms TTL.
  assert.equal(getStage3PrewarmVerdict('pageA', 101, 198, 7500), 'vetoed');
  // Distant bucket or different page misses cleanly.
  assert.equal(getStage3PrewarmVerdict('pageA', 120, 200, 6000), null);
  assert.equal(getStage3PrewarmVerdict('pageB', 100, 200, 6000), null);
  // Expired (> 2500ms) evicts and returns null.
  assert.equal(getStage3PrewarmVerdict('pageA', 100, 200, 7501), null);
  // Single-entry replacement overwrites previous point.
  setStage3PrewarmVerdict('pageA', 100, 200, 'vetoed', 8000);
  setStage3PrewarmVerdict('pageA', 300, 400, 'valid', 8050);
  assert.equal(getStage3PrewarmVerdict('pageA', 100, 200, 8100), null);
  assert.equal(getStage3PrewarmVerdict('pageA', 300, 400, 8100), 'valid');

  // 2. Contextmenu pass-through predicate.
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('vetoed', false), true);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('vetoed', true), false);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('valid', false), false);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict(null, false), false);

  // 3. Prewarm eligibility gate: strictly 0 activation when magnifierMode !== 'bubble' ('off' / 'loupe').
  const baseState = {
    magnifierMode: 'bubble',
    enabled: true,
    overlayVisible: false,
    hasBlockingModal: false,
    hasOpenPopup: false,
    freeLoupeActive: false,
    visualViewportScale: 1,
    touchCount: 1,
  };
  assert.equal(shouldStartStage3Prewarm(baseState), true);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'off', enabled: false }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'loupe', enabled: false }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'loupe', enabled: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, overlayVisible: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, hasBlockingModal: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, hasOpenPopup: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, freeLoupeActive: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, visualViewportScale: 1.25 }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, touchCount: 2 }), false);

  // 4. End-to-end prewarmStage3VerdictForImage behavior:
  //    (a) Disabled ('off' / 'loupe') -> 0 Worker spawns, returns null.
  //    (b) Enabled ('bubble') + Worker Stage-3 veto -> dispatches ONLY 'probeStage3' (0 HD buffer, 0 'renderSticker') and caches 'vetoed'.
  //    (c) Enabled ('bubble') + Worker Stage-3 valid -> dispatches ONLY 'probeStage3' and caches 'valid'.
  //    (d) Active AbortController abort cancels in-flight Worker prewarm cleanly without polluting cache with 'vetoed'.
  //    (e) Pre-aborted AbortSignal returns null immediately with 0 Worker messages.
  const restoreHardware = installMockHardwareGlobals();
  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const originalFetch = globalThis.fetch;
  let workerSpawnCount = 0;
  let workerTerminateCount = 0;
  let workerOutcome = 'rejected';
  const seenMessageTypes = [];
  const seenHdBuffers = [];
  let inFlightDispatchCount = 0;

  globalThis.window = {
    innerWidth: 640,
    innerHeight: 800,
    location: { origin: 'https://reader.example', href: 'https://reader.example/reader/' },
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;
  globalThis.fetch = async () => ({ ok: false, status: 404 });
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        fillStyle: '#ffffff',
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {},
        drawImage() {},
        getImageData: (_x, _y, w, h) => ({ data: new Uint8ClampedArray(Math.max(1, w) * Math.max(1, h) * 4) }),
      });
      return c;
    },
  };
  globalThis.Worker = class MockPrewarmWorker {
    constructor() {
      workerSpawnCount += 1;
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (!msg) return;
      seenMessageTypes.push(msg.type);
      seenHdBuffers.push(msg.hdRgbaBuffer);
      if (msg.type !== 'probeStage3') return;
      inFlightDispatchCount += 1;
      if (workerOutcome === 'hang_until_abort') {
        return;
      }
      queueMicrotask(() => {
        if (!this.onmessage) return;
        if (workerOutcome === 'rejected') {
          this.onmessage({ data: { type: 'stage3ProbeResult', id: msg.id, stage3Valid: false, rejected: true } });
        } else {
          this.onmessage({
            data: {
              type: 'stage3ProbeResult',
              id: msg.id,
              stage3Valid: true,
              tightNaturalRect: { x: 260, y: 340, w: 120, h: 120 },
              usedNeuralModel: true,
              stage3EffArea: 14400,
              stage3Aspect: 1,
            },
          });
        }
      });
    }
    terminate() {
      workerTerminateCount += 1;
      this.onmessage = null;
    }
  };

  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    const fakeWasm = {
      detectBubblesRgba: () => [{ rect: { x: 240, y: 320, w: 160, h: 160 }, kind: 'white', score: 0.72, textDensity: 0 }],
      detectLocalSeedRgba: () => null,
      freeArena() {},
      freeModel() {},
    };
    setMainThreadWasmForTests(fakeWasm);
    const fakeImg = {
      complete: true,
      isConnected: true,
      naturalWidth: 640,
      naturalHeight: 800,
      src: 'blob:c6-prewarm-test',
      currentSrc: 'blob:c6-prewarm-test',
      dataset: { readerPageSrc: '/pages/c6-prewarm-test' },
      getAttribute: (n) => (n === 'src' ? 'blob:c6-prewarm-test' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 640, height: 800 }),
    };

    // (a) Disabled / loupe mode: ZERO Worker spawns.
    setBubbleMagnifierEnabled(false);
    const offVerdict = await prewarmStage3VerdictForImage(fakeImg, 320, 400);
    assert.equal(offVerdict, null);
    assert.equal(workerSpawnCount, 0, 'prewarm must spawn 0 Workers when bubble magnifier is disabled / loupe mode');

    // (b) Enabled bubble mode + Worker Stage-3 veto -> dispatches ONLY probeStage3 (zero renderSticker / zero HD buffer) & caches 'vetoed'.
    setBubbleMagnifierEnabled(true);
    workerOutcome = 'rejected';
    const vetoed = await prewarmStage3VerdictForImage(fakeImg, 320, 400);
    assert.equal(vetoed, 'vetoed');
    assert.equal(workerSpawnCount, 1);
    assert.ok(seenMessageTypes.includes('probeStage3'), 'prewarm must dispatch Stage-3-only probeStage3');
    assert.equal(seenMessageTypes.includes('renderSticker'), false, 'prewarm must NEVER invoke full Stage-4 renderSticker');
    assert.equal(seenHdBuffers.every((buf) => buf === undefined), true, 'prewarm must NEVER transfer hdRgbaBuffer');

    // (c) Enabled bubble mode + Worker Stage-3 valid -> caches 'valid' at new point without invoking renderSticker.
    workerOutcome = 'valid';
    const valid = await prewarmStage3VerdictForImage(fakeImg, 360, 440);
    assert.equal(valid, 'valid');
    assert.equal(seenMessageTypes.includes('renderSticker'), false, 'valid prewarm must NEVER invoke full Stage-4 renderSticker');
    assert.equal(seenHdBuffers.every((buf) => buf === undefined), true, 'valid prewarm must NEVER transfer hdRgbaBuffer');

    // (d) Mid-flight AbortController cancellation aborts the Worker task cleanly and does NOT cache 'vetoed'.
    clearStage3PrewarmVerdict();
    workerOutcome = 'hang_until_abort';
    const dispatchesBeforeAbort = inFlightDispatchCount;
    const terminatesBeforeAbort = workerTerminateCount;
    const abortController = new AbortController();
    const pendingPromise = prewarmStage3VerdictForImage(fakeImg, 280, 360, { signal: abortController.signal });
    for (let i = 0; i < 20 && inFlightDispatchCount === dispatchesBeforeAbort; i += 1) {
      await new Promise((resolve) => setTimeout(resolve, 1));
    }
    assert.ok(inFlightDispatchCount > dispatchesBeforeAbort, 'expected in-flight probeStage3 dispatch before abort');
    abortController.abort();
    const abortedVerdict = await pendingPromise;
    assert.equal(abortedVerdict, null, 'aborted prewarm must resolve null');
    assert.ok(workerTerminateCount > terminatesBeforeAbort, 'aborting in-flight prewarm must cancel/terminate the active Worker task');
    assert.equal(
      getStage3PrewarmVerdict('page:/pages/c6-prewarm-test|640x800', 280, 360),
      null,
      'aborted prewarm must NOT poison prewarm verdict cache with vetoed',
    );

    // (e) Pre-aborted AbortSignal short-circuits with 0 new Worker messages.
    const preAborted = new AbortController();
    preAborted.abort();
    const msgCountBeforePreAbort = seenMessageTypes.length;
    const preAbortedRes = await prewarmStage3VerdictForImage(fakeImg, 320, 400, { signal: preAborted.signal });
    assert.equal(preAbortedRes, null);
    assert.equal(seenMessageTypes.length, msgCountBeforePreAbort, 'pre-aborted signal must dispatch 0 Worker messages');
  } finally {
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    globalThis.fetch = originalFetch;
    restoreHardware();
  }

  // 5. Direct NaturalBubbleStickerEngine stage3Only=true proof against REAL bubble_core.wasm:
  //    executes real Stage-3 extractTightBoundsV4 + text-ink validity with NO hdRgba and ZERO Stage-4 HD Guided Filter calls.
  {
    const realWasm = await getWasmWithModel();
    const modelSize = realWasm.modelInputSize();
    const rgba = new Uint8ClampedArray(modelSize * modelSize * 4);
    const synthSticker = new Float32Array(modelSize * modelSize);
    const synthRim = new Float32Array(modelSize * modelSize);
    const synthNeck = new Float32Array(modelSize * modelSize);
    const cx = modelSize * 0.5;
    const cy = modelSize * 0.5;
    const rx = modelSize * 0.30;
    const ry = modelSize * 0.25;
    for (let y = 0; y < modelSize; y += 1) {
      for (let x = 0; x < modelSize; x += 1) {
        const d = Math.hypot((x - cx) / rx, (y - cy) / ry);
        const idx = y * modelSize + x;
        const p = idx * 4;
        let v = 90;
        if (d <= 0.96) {
          v = 250;
          synthSticker[idx] = 0.95;
          // Draw crisp dark vertical manga kanji columns inside the white speech bubble.
          const inCol = Math.abs(x - (cx - 24)) < 5 || Math.abs(x - (cx + 24)) < 5 || Math.abs(x - cx) < 5;
          if (d < 0.62 && inCol && ((y % 12) < 7)) {
            v = 18;
          }
        } else if (d <= 1.04) {
          v = 16;
          synthRim[idx] = 0.85;
        }
        rgba[p] = rgba[p + 1] = rgba[p + 2] = v;
        rgba[p + 3] = 255;
      }
    }
    let stage3ExtractCalls = 0;
    let stage4GuidedCalls = 0;
    const stage3SpyWasm = new Proxy(realWasm, {
      get(target, prop) {
        if (prop === 'forwardV4') {
          return () => ({
            sticker: synthSticker,
            ownRim: synthRim,
            neckWall: synthNeck,
            size: modelSize,
            inChannels: 5,
            outChannels: 3,
          });
        }
        if (prop === 'extractTightBoundsV4' || prop === 'extractTightBubbleBoundsClipped') {
          return (...args) => {
            stage3ExtractCalls += 1;
            return target[prop](...args);
          };
        }
        if (prop === 'applyGuidedStickerCutoutDualClipped') {
          return () => {
            stage4GuidedCalls += 1;
            throw new Error('Stage-4 HD Guided Filter must NEVER execute during stage3Only prewarm');
          };
        }
        const val = target[prop];
        return typeof val === 'function' ? val.bind(target) : val;
      },
    });
    const roi = computeNaturalStickerRoi(
      { x: 180, y: 240, w: 240, h: 200 },
      640,
      800,
      { x: 300, y: 340 },
      1.48,
      modelSize,
    );
    const stage3Out = renderNaturalBubbleSticker(
      {
        roi,
        modelRgba: rgba,
        stage3Only: true,
        allowManualFallback: false,
      },
      stage3SpyWasm,
    );
    assert.ok(stage3Out && stage3Out.tightNaturalRect.w > 0 && stage3Out.tightNaturalRect.h > 0, 'stage3Only must return valid Stage-3 bounds');
    assert.equal(stage3ExtractCalls, 1, 'stage3Only must execute real WASM Stage-3 extraction');
    assert.equal(stage3Out.rgbaBuffer.byteLength, 0, 'stage3Only must allocate 0 HD sticker cutout pixels');
    assert.equal(stage4GuidedCalls, 0, 'stage3Only must execute 0 Stage-4 HD Guided Filter calls');
  }

  // 6. ReaderBubbleMagnifier source wiring for C6 180ms prewarm, per-cycle AbortController cancel, pre-Stage-3 openLocalAt gate, & contextmenu pass-through.
  assert.match(magnifierSrc, /STAGE3_PREWARM_DELAY_MS/);
  assert.match(magnifierSrc, /STAGE3_PREWARM_MOVE_TOLERANCE_PX/);
  assert.match(magnifierSrc, /prewarmAbortController\s*:\s*AbortController\s*\|\s*null/);
  assert.match(magnifierSrc, /prewarmAbortController\.abort\(\)/);
  assert.match(magnifierSrc, /prewarmStage3VerdictForImage\s*\([\s\S]*?signal:\s*controller\s*\?\s*controller\.signal/);
  assert.match(magnifierSrc, /shouldAllowContextMenuPassThroughFromVerdict\s*\(/);
  assert.match(magnifierSrc, /event\.touches\.length\s*>\s*1/);
  assert.match(magnifierSrc, /addEventListener\(\s*'scroll'\s*,\s*handlePrewarmScroll/);
  assert.match(magnifierSrc, /probeStage3VerdictForImage\s*\(/);
  assert.match(magnifierSrc, /inFlightPrewarmRef/);
  assert.match(magnifierSrc, /isImageDrawableSync\s*\(/);
});

test('WebKit undecoded img guard: isImageDrawableSync distinguishes alpha=0 undecoded surfaces from decoded images and mock nodes', async () => {
  const { isImageDrawableSync } = await servicePromise;
  const origDoc = globalThis.document;
  let mockAlpha = 0;
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        drawImage() {},
        getImageData: (_x, _y, w, h) => {
          const data = new Uint8ClampedArray(w * h * 4);
          if (mockAlpha > 0) {
            for (let i = 3; i < data.length; i += 4) data[i] = mockAlpha;
          }
          return { data };
        },
      });
      return c;
    },
  };
  try {
    // Mock image without decode() always returns true so Node unit tests remain unaffected.
    assert.equal(isImageDrawableSync({ complete: true, naturalWidth: 2000, naturalHeight: 2872 }), true);
    // Browser image with decode() and alpha=0 surface -> undecoded (false).
    mockAlpha = 0;
    assert.equal(isImageDrawableSync({ complete: true, naturalWidth: 2000, naturalHeight: 2872, decode: async () => {} }), false);
    // Browser image with decode() and alpha=255 surface -> decoded (true).
    mockAlpha = 255;
    assert.equal(isImageDrawableSync({ complete: true, naturalWidth: 2000, naturalHeight: 2872, decode: async () => {} }), true);
    // Incomplete image -> false.
    assert.equal(isImageDrawableSync({ complete: false, naturalWidth: 0, naturalHeight: 0, decode: async () => {} }), false);
  } finally {
    globalThis.document = origDoc;
  }
});

// ---------------------------------------------------------------------------
// M2-P1-Quality: Bubble Sticker 3D Edge Metrics + +/-5px 5-Point Tap-Jitter IoU
// ---------------------------------------------------------------------------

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

test('M2-P1-Quality: bubble sticker 3D edge metrics and +/-5px 5-point tap jitter IoU >= 0.90', async () => {
  const wasm = await getWasmWithModel();
  const { renderNaturalBubbleSticker } = await stickerPromise;
  const S = wasm.modelInputSize();
  const pageW = 800;
  const pageH = 1000;
  const pageN = pageW * pageH;

  // 1. Non-tautological sanity check on synthetic smooth/jagged/bleed/clip masks.
  {
    const mk = () => new Uint8ClampedArray(160 * 160 * 4);
    const smooth = mk();
    const jagged = mk();
    const bleed = mk();
    const clip = mk();
    for (let y = 0; y < 160; y += 1) {
      for (let x = 0; x < 160; x += 1) {
        const dx = x - 80;
        const dy = y - 80;
        const d = Math.hypot(dx, dy);
        const ang = Math.atan2(dy, dx);
        const off = (y * 160 + x) * 4;
        if (d <= 50) {
          smooth[off] = smooth[off + 1] = smooth[off + 2] = 252;
          smooth[off + 3] = 255;
          const isBleed = d >= 47 && dx > 0;
          bleed[off] = bleed[off + 1] = bleed[off + 2] = isBleed ? 20 : 252;
          bleed[off + 3] = 255;
        }
        const sawR = 50 + ((Math.floor((ang + 4) * 16) & 1) ? 8 : -8);
        if (d <= sawR) {
          jagged[off] = jagged[off + 1] = jagged[off + 2] = 252;
          jagged[off + 3] = 255;
        }
        if (x < 40 && y >= 40 && y < 120) {
          clip[off] = clip[off + 1] = clip[off + 2] = 252;
          clip[off + 3] = 255;
        }
      }
    }
    const noTouch = { left: false, right: false, top: false, bottom: false };
    const mSmooth = measureBubble3DEdgeMetricsJs(smooth, 160, 160, noTouch);
    const mJagged = measureBubble3DEdgeMetricsJs(jagged, 160, 160, noTouch);
    const mBleed = measureBubble3DEdgeMetricsJs(bleed, 160, 160, noTouch);
    const mClip = measureBubble3DEdgeMetricsJs(clip, 160, 160, noTouch);
    assert.equal(mSmooth.roiBorderClipPixels, 0);
    assert.ok(mClip.roiBorderClipPixels >= 70);
    assert.equal(mSmooth.rimDarkBleedRatio, 0);
    assert.ok(mBleed.rimDarkBleedRatio > 0.2);
    assert.ok(mSmooth.contourJaggednessTv < 1.5 && mJagged.contourJaggednessTv > mSmooth.contourJaggednessTv * 3);
  }

  // 2. Multi-morphology bubbles (round, tall vertical ellipse, conjoined double with thin neck, spiky burst, frameless clean).
  const morphs = [
    { name: 'round', tapX: 400, tapY: 480, roiSpan: 380, maxTv: 2.5, frameless: false },
    { name: 'tall_ellipse', tapX: 400, tapY: 480, roiSpan: 520, maxTv: 2.5, frameless: false },
    { name: 'conjoined_double', tapX: 395, tapY: 420, roiSpan: 480, maxTv: 4.5, frameless: false },
    { name: 'spiky_burst', tapX: 400, tapY: 480, roiSpan: 460, maxTv: 14.0, frameless: false },
    { name: 'frameless_clean', tapX: 400, tapY: 480, roiSpan: 380, maxTv: 2.5, frameless: true },
  ];
  const jitterPts = [
    [0, 0],
    [-5, -5],
    [5, -5],
    [-5, 5],
    [5, 5],
  ];

  for (let mi = 0; mi < morphs.length; mi += 1) {
    const ms = morphs[mi];
    const pageRgba = createImage(pageW, pageH, ms.frameless ? 220 : 168);
    for (let y = 0; y < pageH; y += 1) {
      for (let x = 0; x < pageW; x += 1) {
        const bg = ms.frameless
          ? ((x + y) % 4 === 0 ? 214 : 224)
          : ((x + y) % 4 === 0 ? 142 : 176);
        const off = (y * pageW + x) * 4;
        pageRgba[off] = pageRgba[off + 1] = pageRgba[off + 2] = bg;
        pageRgba[off + 3] = 255;
      }
    }
    if (ms.frameless) {
      // Nearby dark panel bars outside the frameless bubble to verify zero dark rim bleed.
      fillRect(pageRgba, pageW, pageH, 220, 320, 360, 16, 16);
      fillRect(pageRgba, pageW, pageH, 220, 624, 360, 16, 16);
    }
    const gtPageMask = new Uint8Array(pageN);
    const paintShape = (insideFn, outlineFn) => {
      for (let y = 80; y < pageH - 80; y += 1) {
        for (let x = 80; x < pageW - 80; x += 1) {
          if (outlineFn(x, y)) {
            gtPageMask[y * pageW + x] = 1;
            const v = insideFn(x, y) ? 252 : 16;
            const off = (y * pageW + x) * 4;
            pageRgba[off] = pageRgba[off + 1] = pageRgba[off + 2] = v;
            pageRgba[off + 3] = 255;
          }
        }
      }
    };

    if (mi === 0) {
      paintShape(
        (x, y) => (x - 400) ** 2 + (y - 480) ** 2 <= 116 ** 2,
        (x, y) => (x - 400) ** 2 + (y - 480) ** 2 <= 120 ** 2,
      );
      drawText(pageRgba, pageW, pageH, 400, 480, 4, 4, 14);
    } else if (mi === 1) {
      paintShape(
        (x, y) => ((x - 400) / 86) ** 2 + ((y - 480) / 176) ** 2 <= 1,
        (x, y) => ((x - 400) / 90) ** 2 + ((y - 480) / 180) ** 2 <= 1,
      );
      drawText(pageRgba, pageW, pageH, 400, 480, 3, 7, 14);
    } else if (mi === 2) {
      const inUnion = (x, y, shrink) => {
        const r1x = 94 - shrink;
        const r1y = 86 - shrink;
        const d1 = ((x - 385) / r1x) ** 2 + ((y - 405) / r1y) ** 2;
        const d2 = ((x - 420) / r1x) ** 2 + ((y - 555) / r1y) ** 2;
        const neckCenter = 385 + (35 * (y - 405)) / 150;
        const inNeck = y >= 465 && y <= 495 && Math.abs(x - neckCenter) <= 24 - shrink;
        return d1 <= 1 || d2 <= 1 || inNeck;
      };
      paintShape(
        (x, y) => inUnion(x, y, 4),
        (x, y) => inUnion(x, y, 0),
      );
      drawText(pageRgba, pageW, pageH, 385, 405, 3, 3, 14);
      drawText(pageRgba, pageW, pageH, 420, 555, 3, 3, 14);
    } else if (mi === 3) {
      // Spiky burst / explosion shout bubble (12 broad triangular flares with uniform 3px crisp outline).
      const inStar = (x, y) => {
        const dx = x - 400;
        const dy = y - 480;
        const d = Math.hypot(dx, dy);
        let ang = Math.atan2(dy, dx);
        if (ang < 0) ang += Math.PI * 2;
        const sector = (ang / (Math.PI * 2)) * 12;
        const frac = Math.abs(sector - Math.floor(sector) - 0.5) * 2;
        const rLim = 104 + 44 * (1 - frac);
        return d <= rLim;
      };
      const inStarInner = (x, y) =>
        inStar(x, y) &&
        inStar(x - 3, y) &&
        inStar(x + 3, y) &&
        inStar(x, y - 3) &&
        inStar(x, y + 3) &&
        inStar(x - 2, y - 2) &&
        inStar(x + 2, y - 2) &&
        inStar(x - 2, y + 2) &&
        inStar(x + 2, y + 2);
      paintShape(inStarInner, inStar);
      drawText(pageRgba, pageW, pageH, 400, 480, 3, 4, 14);
    } else {
      paintShape(
        (x, y) => (x - 400) ** 2 + (y - 480) ** 2 <= 118 ** 2,
        (x, y) => (x - 400) ** 2 + (y - 480) ** 2 <= 118 ** 2,
      );
      drawText(pageRgba, pageW, pageH, 400, 480, 4, 4, 14);
    }

    const pageMasks = [];
    for (let pi = 0; pi < jitterPts.length; pi += 1) {
      const tx = ms.tapX + jitterPts[pi][0];
      const ty = ms.tapY + jitterPts[pi][1];
      const roiSpan = ms.roiSpan;
      const roiX = tx - Math.floor(roiSpan / 2);
      const roiY = ty - Math.floor(roiSpan / 2);
      const hdX = Math.max(0, roiX);
      const hdY = Math.max(0, roiY);
      const hdW = Math.min(pageW, roiX + roiSpan) - hdX;
      const hdH = Math.min(pageH, roiY + roiSpan) - hdY;

      const modelRgba = new Uint8ClampedArray(S * S * 4);
      modelRgba.fill(255);
      for (let gy = 0; gy < S; gy += 1) {
        const sy = Math.floor(roiY + ((gy + 0.5) * roiSpan) / S);
        for (let gx = 0; gx < S; gx += 1) {
          const sx = Math.floor(roiX + ((gx + 0.5) * roiSpan) / S);
          if (sx >= 0 && sx < pageW && sy >= 0 && sy < pageH) {
            const sp = (sy * pageW + sx) * 4;
            const dp = (gy * S + gx) * 4;
            modelRgba[dp] = pageRgba[sp];
            modelRgba[dp + 1] = pageRgba[sp + 1];
            modelRgba[dp + 2] = pageRgba[sp + 2];
            modelRgba[dp + 3] = 255;
          }
        }
      }
      const hdCrop = cropImage({ width: pageW, height: pageH, rgba: pageRgba }, { sx: hdX, sy: hdY, sw: hdW, sh: hdH });
      const roi = {
        roiX,
        roiY,
        roiSpan,
        hdX,
        hdY,
        hdW,
        hdH,
        tapModelX: ((tx - roiX) * S) / roiSpan,
        tapModelY: ((ty - roiY) * S) / roiSpan,
        modelSize: S,
        pageWidth: pageW,
        pageHeight: pageH,
      };
      const out = renderNaturalBubbleSticker(
        {
          modelRgba,
          hdRgba: hdCrop.rgba,
          hdPixelWidth: hdCrop.width,
          hdPixelHeight: hdCrop.height,
          roi,
          bubbleKind: 'white',
          shadowEnabled: false,
          allowExpand: false,
          allowManualFallback: false,
        },
        wasm,
      );
      assert.ok(out && out.width > 0 && out.height > 0, `M2-3D [${ms.name} pt=${pi}] render failed`);
      const stickerPx = new Uint8ClampedArray(out.rgbaBuffer);

      // Project tight cutout mask back into natural 800x1000 page coordinates (matching NaturalBubbleStickerEngine px0=floor).
      const natMask = new Uint8Array(pageN);
      const natOriginX = roi.hdX + Math.floor(out.tightNaturalRect.x - roi.hdX) - out.padLeft;
      const natOriginY = roi.hdY + Math.floor(out.tightNaturalRect.y - roi.hdY) - out.padTop;
      for (let y = 0; y < out.height; y += 1) {
        const py = natOriginY + y;
        if (py < 0 || py >= pageH) continue;
        for (let x = 0; x < out.width; x += 1) {
          const px = natOriginX + x;
          if (px < 0 || px >= pageW) continue;
          if (stickerPx[(y * out.width + x) * 4 + 3] >= 128) {
            natMask[py * pageW + px] = 1;
          }
        }
      }
      pageMasks.push(natMask);

      if (pi === 0) {
        const stickerGt = new Uint8Array(out.width * out.height);
        for (let y = 0; y < out.height; y += 1) {
          const py = natOriginY + y;
          if (py < 0 || py >= pageH) continue;
          for (let x = 0; x < out.width; x += 1) {
            const px = natOriginX + x;
            if (px >= 0 && px < pageW) {
              stickerGt[y * out.width + x] = gtPageMask[py * pageW + px];
            }
          }
        }
        const touch = {
          left: out.tightNaturalRect.x <= 1,
          right: out.tightNaturalRect.x + out.tightNaturalRect.w >= pageW - 1,
          top: out.tightNaturalRect.y <= 1,
          bottom: out.tightNaturalRect.y + out.tightNaturalRect.h >= pageH - 1,
        };
        const mExt = measureBubble3DEdgeMetricsJs(stickerPx, out.width, out.height, touch, stickerGt);
        const mRaw = measureBubble3DEdgeMetricsJs(stickerPx, out.width, out.height, touch, null);
        assert.equal(mExt.roiBorderClipPixels, 0, `[${ms.name}] RoiBorderClipPixels=${mExt.roiBorderClipPixels} != 0`);
        assert.ok(
          mExt.rimDarkBleedRatio <= 0.025,
          `[${ms.name}] extRimDarkBleedRatio=${mExt.rimDarkBleedRatio.toFixed(4)} > 0.025`,
        );
        if (ms.frameless) {
          assert.ok(
            mRaw.rimDarkBleedRatio <= 0.025,
            `[${ms.name}] frameless rawRimDarkBleedRatio=${mRaw.rimDarkBleedRatio.toFixed(4)} > 0.025`,
          );
        }
        assert.ok(
          mExt.contourJaggednessTv > 0.5 && mExt.contourJaggednessTv <= ms.maxTv,
          `[${ms.name}] ContourJaggednessTV=${mExt.contourJaggednessTv.toFixed(3)} outside (0.5, ${ms.maxTv}]`,
        );
      }
    }

    let minPairIoU = 1.0;
    for (let a = 0; a < pageMasks.length; a += 1) {
      for (let b = a + 1; b < pageMasks.length; b += 1) {
        let inter = 0;
        let uni = 0;
        for (let i = 0; i < pageN; i += 1) {
          const ma = pageMasks[a][i];
          const mb = pageMasks[b][i];
          if (ma && mb) inter += 1;
          if (ma || mb) uni += 1;
        }
        const pairIoU = uni > 0 ? inter / uni : 0;
        if (pairIoU < minPairIoU) minPairIoU = pairIoU;
      }
    }
    assert.ok(minPairIoU >= 0.9, `[${ms.name}] 5-point +/-5px tap-jitter min pairwise IoU=${minPairIoU.toFixed(4)} < 0.90`);
  }
});

test('P1-1: dedicated Worker postMessage reports wasmMemoryBytes without BroadcastChannel and zeroes on terminateWorker', async () => {
  const {
    instantiateBubbleCoreWasmFromBytes,
    untrackBubbleCoreWasmForDiag,
  } = await wasmPromise;
  const {
    cancelBubbleDetection,
    clearBubbleDetectionCache,
    detectForImage,
    resetBubbleSessionCircuitBreakerForTests,
    setBubbleMagnifierEnabled,
    setMainThreadWasmForTests,
  } = await servicePromise;

  // 1. Source hygiene: zero BroadcastChannel across bubble WASM / Worker / Service modules.
  for (const fname of ['BubbleCoreWasm.ts', 'BubbleDetectorWorker.ts', 'BubbleDetectionService.ts']) {
    const src = fs.readFileSync(path.join(hostDir, fname), 'utf8');
    assert.equal(
      /\bBroadcastChannel\b/.test(src),
      false,
      `${fname} must not use BroadcastChannel for WASM diagnostics`,
    );
  }
  const workerSrc = fs.readFileSync(path.join(hostDir, 'BubbleDetectorWorker.ts'), 'utf8');
  assert.match(
    workerSrc,
    /wasmMemoryBytes:\s*currentWorkerWasmMemoryBytes\(\)/,
    'BubbleDetectorWorker.ts must attach wasmMemoryBytes to existing postMessage receipts',
  );

  // 2. Runtime behavior: worker receipt updates window.__MA_READER_DIAG__.wasmMemoryBytes
  //    without waiting for main-thread BubbleCoreWasm, and terminateWorker zeroes it immediately.
  const restoreHardware = installMockHardwareGlobals();
  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;
  const originalWindow = globalThis.window;
  const originalBroadcastChannel = globalThis.BroadcastChannel;

  // Poison BroadcastChannel so any accidental usage would throw immediately.
  globalThis.BroadcastChannel = class ForbiddenBroadcastChannel {
    constructor() {
      throw new Error('BroadcastChannel is forbidden for reader WASM diagnostics');
    }
  };
  globalThis.window = {
    innerWidth: 800,
    innerHeight: 1200,
    location: { origin: 'https://reader.example', href: 'https://reader.example/reader/' },
  };
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        fillStyle: '#ffffff',
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {},
        drawImage() {},
        getImageData: (_x, _y, w, h) => ({ data: new Uint8ClampedArray(Math.max(1, w) * Math.max(1, h) * 4) }),
      });
      return c;
    },
  };

  let nextWorkerMemBytes = 12 * 1024 * 1024;
  let terminateCount = 0;
  let lastWorkerInstance = null;
  globalThis.Worker = class MockDiagWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
      this.terminated = false;
      lastWorkerInstance = this;
    }
    postMessage(msg) {
      if (!msg || typeof msg.id !== 'number') return;
      const reportedBytes = nextWorkerMemBytes;
      queueMicrotask(() => {
        if (this.terminated || !this.onmessage) return;
        this.onmessage({
          data: {
            id: msg.id,
            bubbles: [],
            wasmMemoryBytes: reportedBytes,
          },
        });
      });
    }
    terminate() {
      this.terminated = true;
      terminateCount += 1;
      this.onmessage = null;
    }
  };

  let mainWasm = null;
  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(null);
    setBubbleMagnifierEnabled(true);

    const makeImg = (tag) => ({
      complete: true,
      isConnected: true,
      naturalWidth: 640,
      naturalHeight: 900,
      src: `blob:diag-${tag}`,
      currentSrc: `blob:diag-${tag}`,
      dataset: { readerPageSrc: `/pages/diag-${tag}` },
      getAttribute: (n) => (n === 'src' ? `blob:diag-${tag}` : null),
    });

    // First worker detection receipt populates wasmMemoryBytes with zero main-thread WASM instances.
    await detectForImage(makeImg('1'), { priority: 'high' });
    assert.equal(typeof globalThis.window.__MA_READER_DIAG__, 'function');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      12 * 1024 * 1024,
      'worker postMessage receipt must populate window.__MA_READER_DIAG__.wasmMemoryBytes',
    );

    // Subsequent receipt updates tracked memory bytes cleanly.
    nextWorkerMemBytes = 16 * 1024 * 1024;
    await detectForImage(makeImg('2'), { priority: 'high' });
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024,
      'subsequent worker receipt must update wasmMemoryBytes',
    );

    // Main-thread fallback BubbleCoreWasm adds cleanly to total and untracks on disposal.
    mainWasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
    const mainMem = mainWasm.memoryBytes();
    assert.ok(mainMem > 0, 'main-thread BubbleCoreWasm must report positive linear memory');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024 + mainMem,
      'diag must sum live main-thread WASM memory and dedicated worker WASM memory',
    );
    untrackBubbleCoreWasmForDiag(mainWasm);
    mainWasm = null;
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024,
      'untracking main-thread WASM must leave only dedicated worker WASM memory',
    );

    // cancelBubbleDetection() invokes terminateWorker() and MUST immediately zero wasmMemoryBytes.
    const oldWorker = lastWorkerInstance;
    const prevTerminates = terminateCount;
    cancelBubbleDetection();
    assert.ok(terminateCount > prevTerminates, 'cancelBubbleDetection must invoke worker.terminate()');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      0,
      'terminateWorker() must immediately reset wasmMemoryBytes to 0',
    );
    assert.equal(oldWorker.terminated, true);
  } finally {
    if (mainWasm) untrackBubbleCoreWasmForDiag(mainWasm);
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
    globalThis.window = originalWindow;
    globalThis.BroadcastChannel = originalBroadcastChannel;
    restoreHardware();
  }
});

test('v5-1: BubbleCoreWasm arch=5 W8A8 zero-bloat loader, -128 rejection, >=70% heap savings, zero-StripDW parity, qNaN pass-through, and single-thread WASM benchmark', async () => {
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));

  const computeArch5Counts = (c0, c1, c2, c3, cb, nBot, cr, dAttn, numHeads, inCh = 5, outCh = 3) => {
    let w = 0;
    let b = 0;
    let s = 0;
    const addC = (oc, ic, k) => {
      w += oc * ic * k;
      b += oc;
      s += oc;
    };
    const addDW = (ch, k) => {
      w += ch * k;
      b += ch;
      s += ch;
    };
    const addPW = (oc, ic) => {
      w += oc * ic;
      b += oc;
      s += oc;
    };
    const addDS = (ic, oc) => {
      addDW(ic, 9);
      addPW(oc, ic);
    };
    const addDSRes = (ch) => {
      addDW(ch, 9);
      addPW(ch, ch);
    };
    const addDSResStrip = (ch) => {
      addDW(ch, 9);
      addDW(ch, 15);
      addDW(ch, 15);
      addPW(ch, ch);
    };
    addC(c0, inCh, 9);
    addDSRes(c0);
    addDS(c0, c1);
    addDSResStrip(c1);
    addDS(c1, c2);
    addDSResStrip(c2);
    addDS(c2, c3);
    addDSRes(c3);
    addDS(c3, cb);
    for (let i = 0; i < nBot; i += 1) addDSRes(cb);
    if (dAttn > 0) {
      addPW(3 * dAttn, cb);
      addPW(cb, dAttn);
    }
    addDS(cb + c3, c3);
    addDS(c3 + c2, c2);
    addDS(c2 + c1, c1);
    addPW(cr, c1 + c0 + inCh);
    addDSRes(cr);
    addDSRes(cr);
    addPW(outCh, cr);
    return { w, b, s, totalBytes: 64 + s * 2 + w + b * 4 };
  };

  const f32ToF16 = (val) => {
    const f = new Float32Array([val]);
    const u = new Uint32Array(f.buffer)[0];
    const sign = (u >>> 16) & 0x8000;
    const exp = ((u >>> 23) & 0xff) - 127 + 15;
    const mant = (u & 0x7fffff) >>> 13;
    if (exp <= 0) return sign;
    if (exp >= 31) return sign | 0x7c00;
    return sign | (exp << 10) | mant;
  };

  const buildSyntheticArch5 = ({
    S,
    c0,
    c1,
    c2,
    c3,
    cb,
    nBot,
    cr,
    dAttn,
    numHeads,
    quantMode = 2,
    injectMinus128At = -1,
    zeroStripWeights = false,
  }) => {
    const inCh = 5;
    const outCh = 3;
    const { w, b, s, totalBytes } = computeArch5Counts(c0, c1, c2, c3, cb, nBot, cr, dAttn, numHeads, inCh, outCh);
    const buf = new Uint8Array(totalBytes);
    const dv = new DataView(buf.buffer);
    buf[0] = 0x4d;
    buf[1] = 0x41;
    buf[2] = 0x42;
    buf[3] = 0x4d;
    dv.setUint32(4, 2, true);
    dv.setUint32(8, 5, true);
    dv.setUint32(12, S, true);
    dv.setUint32(16, w, true);
    dv.setUint32(20, b, true);
    dv.setUint16(28, c0, true);
    dv.setUint16(30, c1, true);
    dv.setUint16(32, c2, true);
    dv.setUint16(34, c3, true);
    dv.setUint16(36, cb, true);
    dv.setUint16(38, nBot, true);
    dv.setUint16(40, cr, true);
    dv.setUint16(42, outCh, true);
    dv.setUint16(44, inCh, true);
    dv.setUint16(46, dAttn, true);
    dv.setUint16(48, numHeads, true);
    dv.setUint16(50, quantMode, true);
    dv.setUint32(52, s, true);

    let off = 64;
    let rng = (0x51a7beef ^ (c0 << 12) ^ (cb << 3) ^ S) >>> 0;
    for (let i = 0; i < s; i += 1) {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      const sc = 0.0005 + (((rng >>> 16) & 0xffff) / 65535.0) * 0.0018;
      dv.setUint16(off, f32ToF16(sc), true);
      off += 2;
    }
    const wStart = off;
    for (let i = 0; i < w; i += 1) {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      const q = ((rng >>> 24) % 255) - 127;
      buf[off + i] = q & 0xff;
    }
    if (injectMinus128At >= 0 && injectMinus128At < w) {
      buf[wStart + injectMinus128At] = 0x80; // -128 (INT8_MIN)
    }
    off += w;
    for (let i = 0; i < b; i += 1) {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      const val = (((rng >>> 16) & 0xffff) / 65535.0 - 0.5) * 0.12;
      dv.setFloat32(off, val, true);
      off += 4;
    }
    if (zeroStripWeights) {
      // Zero out enc1_strip_v, enc1_strip_h, enc2_strip_v, enc2_strip_h weights & biases.
      const strip1WOff = c0 * inCh * 9 + c0 * 9 + c0 * c0 + c0 * 9 + c1 * c0 + c1 * 9;
      const strip1WLen = c1 * 30;
      buf.fill(0, wStart + strip1WOff, wStart + strip1WOff + strip1WLen);
      const strip2WOff = strip1WOff + strip1WLen + c1 * c1 + c1 * 9 + c2 * c1 + c2 * 9;
      const strip2WLen = c2 * 30;
      buf.fill(0, wStart + strip2WOff, wStart + strip2WOff + strip2WLen);
    }
    const crc = wasm.crc32(buf.subarray(64));
    dv.setUint32(24, crc >>> 0, true);
    return buf;
  };

  // Helper to build matching arch=4 quantMode=1 payload using the exact same RNG sequence as arch=5 minus StripDW.
  const buildMatchingArch4ForZeroStripCheck = ({ S, c0, c1, c2, c3, cb, nBot, cr, dAttn, numHeads }) => {
    const inCh = 5;
    const outCh = 3;
    const a5 = buildSyntheticArch5({ S, c0, c1, c2, c3, cb, nBot, cr, dAttn, numHeads, quantMode: 1, zeroStripWeights: true });
    const a5Dv = new DataView(a5.buffer);
    const w5 = a5Dv.getUint32(16, true);
    const b5 = a5Dv.getUint32(20, true);
    const s5 = a5Dv.getUint32(52, true);
    const stripW = 30 * (c1 + c2);
    const stripB = 2 * (c1 + c2);
    const w4 = w5 - stripW;
    const b4 = b5 - stripB;
    const s4 = s5 - stripB;
    const total4 = 64 + s4 * 2 + w4 + b4 * 4;
    const out = new Uint8Array(total4);
    const dv = new DataView(out.buffer);
    out.set(a5.subarray(0, 64), 0);
    dv.setUint32(8, 4, true);
    dv.setUint32(16, w4, true);
    dv.setUint32(20, b4, true);
    dv.setUint32(52, s4, true);

    const copySkippingStrips = (srcOff, dstOff, elemBytes, counts) => {
      let sCur = srcOff;
      let dCur = dstOff;
      const copy = (n) => {
        out.set(a5.subarray(sCur, sCur + n * elemBytes), dCur);
        sCur += n * elemBytes;
        dCur += n * elemBytes;
      };
      const skip = (n) => {
        sCur += n * elemBytes;
      };
      copy(counts.beforeStrip1);
      skip(counts.strip1);
      copy(counts.betweenStrips);
      skip(counts.strip2);
      copy(counts.afterStrip2);
    };

    const sBefore1 = c0 + c0 * 2 + (c0 + c1) + c1;
    const sStrip1 = 2 * c1;
    const sBetween = c1 + (c1 + c2) + c2;
    const sStrip2 = 2 * c2;
    const sAfter2 = s5 - sBefore1 - sStrip1 - sBetween - sStrip2;
    copySkippingStrips(64, 64, 2, { beforeStrip1: sBefore1, strip1: sStrip1, betweenStrips: sBetween, strip2: sStrip2, afterStrip2: sAfter2 });

    const wBefore1 = c0 * inCh * 9 + c0 * 9 + c0 * c0 + c0 * 9 + c1 * c0 + c1 * 9;
    const wStrip1 = 30 * c1;
    const wBetween = c1 * c1 + c1 * 9 + c2 * c1 + c2 * 9;
    const wStrip2 = 30 * c2;
    const wAfter2 = w5 - wBefore1 - wStrip1 - wBetween - wStrip2;
    copySkippingStrips(64 + s5 * 2, 64 + s4 * 2, 1, { beforeStrip1: wBefore1, strip1: wStrip1, betweenStrips: wBetween, strip2: wStrip2, afterStrip2: wAfter2 });

    // Also zero strip biases in a5 and copy matching biases into a4.
    const b5Start = 64 + s5 * 2 + w5;
    a5.fill(0, b5Start + sBefore1 * 4, b5Start + (sBefore1 + sStrip1) * 4);
    a5.fill(0, b5Start + (sBefore1 + sStrip1 + sBetween) * 4, b5Start + (sBefore1 + sStrip1 + sBetween + sStrip2) * 4);
    a5Dv.setUint32(24, wasm.crc32(a5.subarray(64)) >>> 0, true);

    copySkippingStrips(b5Start, 64 + s4 * 2 + w4, 4, { beforeStrip1: sBefore1, strip1: sStrip1, betweenStrips: sBetween, strip2: sStrip2, afterStrip2: sAfter2 });
    dv.setUint32(24, wasm.crc32(out.subarray(64)) >>> 0, true);
    return { a5ZeroStrip: a5, a4Ref: out };
  };

  // 1. Load arch=5 quantMode=2 (W8A8) small test model -> succeeds, rejects -128, saves >=70% heap vs quantMode=1.
  const unifiedCfg = { S: 384, c0: 20, c1: 36, c2: 80, c3: 176, cb: 400, nBot: 4, cr: 24, dAttn: 96, numHeads: 4 };
  const heapBase = wasm.heapUsedBytes();

  const w8a32Bytes = buildSyntheticArch5({ ...unifiedCfg, quantMode: 1 });
  const infoQ1 = wasm.loadModel(w8a32Bytes);
  assert.equal(infoQ1.loaded, true);
  assert.equal(infoQ1.archId, 5);
  assert.equal(infoQ1.inputSize, 384);
  assert.equal(infoQ1.inChannels, 5);
  assert.equal(infoQ1.outChannels, 3);
  const heapQ1 = wasm.heapUsedBytes() - heapBase;
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), heapBase, 'arch=5 quantMode=1 freeModel must leak 0 bytes');

  const w8a8Bytes = buildSyntheticArch5({ ...unifiedCfg, quantMode: 2 });
  const infoQ2 = wasm.loadModel(w8a8Bytes);
  assert.equal(infoQ2.loaded, true);
  assert.equal(infoQ2.archId, 5);
  const heapQ2 = wasm.heapUsedBytes() - heapBase;
  const savingsPct = ((heapQ1 - heapQ2) / heapQ1) * 100;
  assert.ok(
    savingsPct >= 70.0,
    `arch=5 W8A8 resident WASM heap must save >=70% vs W8A32 (got ${savingsPct.toFixed(1)}%: ${heapQ1} -> ${heapQ2})`,
  );

  // 2. Strict INT8_MIN (-128 / 0x80) rejection in quantMode=2 on both an FP32 layer (byte 0) and a W8A8 PW layer.
  wasm.freeModel();
  const pwByteIdx = unifiedCfg.c0 * 5 * 9 + unifiedCfg.c0 * 9 + 3; // inside enc0_res.pw (W8A8)
  for (const badIdx of [0, pwByteIdx]) {
    const badBytes = buildSyntheticArch5({ ...unifiedCfg, quantMode: 2, injectMinus128At: badIdx });
    const badInfo = wasm.loadModel(badBytes);
    assert.equal(badInfo.loaded, false, `arch=5 quantMode=2 must reject INT8_MIN (-128) weight at byte offset ${badIdx}`);
    assert.equal(wasm.getModelInfo().loaded, false);
    assert.equal(wasm.heapUsedBytes(), heapBase, 'rejected -128 load must leak 0 WASM heap bytes');
  }

  // 3. Zero-StripDW arch=5 (quantMode=1) vs arch=4 (quantMode=1) bit-exact 0-ULP parity in WASM.
  const smallCfg = { S: 256, c0: 16, c1: 24, c2: 48, c3: 96, cb: 128, nBot: 2, cr: 16, dAttn: 32, numHeads: 4, quantMode: 2 };
  const nPixSmall = smallCfg.S * smallCfg.S;
  const inpSmall = new Float32Array(5 * nPixSmall);
  for (let i = 0; i < inpSmall.length; i += 1) inpSmall[i] = ((i * 73) % 255) / 255.0;
  {
    const { a5ZeroStrip, a4Ref } = buildMatchingArch4ForZeroStripCheck(smallCfg);
    wasm.loadModel(a4Ref);
    const out4 = wasm.forwardV4(inpSmall);
    const out4S = new Float32Array(out4.sticker);
    const out4R = new Float32Array(out4.ownRim);
    const out4N = new Float32Array(out4.neckWall);
    wasm.freeArena();
    wasm.freeModel();
    wasm.loadModel(a5ZeroStrip);
    const out5 = wasm.forwardV4(inpSmall);
    for (let i = 0; i < nPixSmall; i += 1) {
      assert.equal(out5.sticker[i], out4S[i], 'zero-StripDW arch=5 sticker must be 0-ULP identical to arch=4');
      assert.equal(out5.ownRim[i], out4R[i], 'zero-StripDW arch=5 ownRim must be 0-ULP identical to arch=4');
      assert.equal(out5.neckWall[i], out4N[i], 'zero-StripDW arch=5 neckWall must be 0-ULP identical to arch=4');
    }
    wasm.freeArena();
    wasm.freeModel();
    assert.equal(wasm.heapUsedBytes(), heapBase, 'zero-StripDW parity check must leak 0 WASM heap bytes');
  }

  // 4. Forward determinism (0 LSB across repeated runs) + qNaN explicit pass-through on non-finite input.
  wasm.loadModel(buildSyntheticArch5(smallCfg));
  const run1 = wasm.forwardV4(inpSmall);
  const run2 = wasm.forwardV4(inpSmall);
  assert.equal(run1.sticker.length, nPixSmall);
  assert.equal(run1.ownRim.length, nPixSmall);
  assert.equal(run1.neckWall.length, nPixSmall);
  for (let i = 0; i < nPixSmall; i += 1) {
    assert.ok(Number.isFinite(run1.sticker[i]) && run1.sticker[i] >= 0 && run1.sticker[i] <= 1);
    assert.ok(Number.isFinite(run1.ownRim[i]) && run1.ownRim[i] >= 0 && run1.ownRim[i] <= 1);
    assert.ok(Number.isFinite(run1.neckWall[i]) && run1.neckWall[i] >= 0 && run1.neckWall[i] <= 1);
    assert.equal(run1.sticker[i], run2.sticker[i], 'arch=5 W8A8 repeated forward must be 0-ULP deterministic');
    assert.equal(run1.ownRim[i], run2.ownRim[i]);
    assert.equal(run1.neckWall[i], run2.neckWall[i]);
  }
  const nanInp = new Float32Array(inpSmall);
  nanInp[42] = Number.NaN;
  const nanOut = wasm.forwardV4(nanInp);
  let foundNaN = false;
  for (let i = 0; i < nPixSmall; i += 1) {
    if (Number.isNaN(nanOut.sticker[i])) {
      foundNaN = true;
      break;
    }
  }
  assert.equal(foundNaN, true, 'arch=5 W8A8 must propagate qNaN on non-finite input (never scrub to 0)');
  wasm.freeArena();
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), heapBase, 'arch=5 small forward + free must leak 0 WASM heap bytes');

  // 4. Single-thread Node WASM latency comparison table (1 warmup + 2 timed runs for fast CI).
  const benchModel = (label, bytes, S) => {
    const info = wasm.loadModel(bytes);
    assert.equal(info.loaded, true, `benchmark load failed: ${label}`);
    const modelHeap = wasm.heapUsedBytes() - heapBase;
    const nPix = S * S;
    const inp = new Float32Array(5 * nPix);
    for (let i = 0; i < inp.length; i += 1) inp[i] = ((i * 73) % 255) / 255.0;
    wasm.forwardV4(inp);
    const t0 = performance.now();
    wasm.forwardV4(inp);
    const dt1 = performance.now() - t0;
    const t1 = performance.now();
    wasm.forwardV4(inp);
    const dt2 = performance.now() - t1;
    const bestMs = Math.min(dt1, dt2);
    wasm.freeArena();
    wasm.freeModel();
    assert.equal(wasm.heapUsedBytes(), heapBase, `benchmark cleanup leaked heap: ${label}`);
    return { label, fileKiB: bytes.byteLength / 1024, heapKiB: modelHeap / 1024, bestMs };
  };

  const rows = [];
  const prodModelPath = path.join(path.dirname(WASM_PATH), 'bubble_micro_unet_v2.mabm');
  if (fs.existsSync(prodModelPath)) {
    const { parseMabmHeader: parseProdHdr } = await typesPromise;
    const prodBytes = fs.readFileSync(prodModelPath);
    const prodHdr = parseProdHdr(new Uint8Array(prodBytes.buffer, prodBytes.byteOffset, prodBytes.byteLength));
    rows.push(
      benchModel(
        `prod-shipped (arch=${prodHdr.archId} S=${prodHdr.inputSize} q=${prodHdr.quantMode})`,
        prodBytes,
        prodHdr.inputSize,
      ),
    );
  }
  const benchSpecs = [
    ['v5-Fast (S=320 20,32,72,160,400 cr=20 W8A8)', { S: 320, c0: 20, c1: 32, c2: 72, c3: 160, cb: 400, nBot: 4, cr: 20, dAttn: 96, numHeads: 4, quantMode: 2 }],
    ['v5-Unified (S=384 20,36,80,176,400 cr=24 W8A8)', { ...unifiedCfg, quantMode: 2 }],
    ['v5-Unified-22 (S=384 22,40,92,208,480 cr=24)', { S: 384, c0: 22, c1: 40, c2: 92, c3: 208, cb: 480, nBot: 4, cr: 24, dAttn: 96, numHeads: 4, quantMode: 2 }],
    ['v5-Unified-Wide (S=384 24,40,92,208,480 cr=24)', { S: 384, c0: 24, c1: 40, c2: 92, c3: 208, cb: 480, nBot: 4, cr: 24, dAttn: 96, numHeads: 4, quantMode: 2 }],
  ];
  for (const [label, spec] of benchSpecs) {
    rows.push(benchModel(label, buildSyntheticArch5(spec), spec.S));
  }
  for (const r of rows) {
    console.log(
      `  [WASM-V5-BENCH] ${r.label.padEnd(46)} | file=${r.fileKiB.toFixed(0).padStart(4)} KiB | heap=${r.heapKiB.toFixed(0).padStart(4)} KiB | min=${r.bestMs.toFixed(1).padStart(5)} ms`,
    );
  }
});

test('v5-1b: parseMabmHeader & loadBubbleModelAsset accept arch=5 quantMode=1/2 (incl. even c0=22 & (20,36,80,176,400)) and reject bad weightCount/reserved/CRC32/quantMode', async () => {
  const {
    MABM_ARCH_V5_ID,
    MABM_HEADER_BYTES,
    computeArch4MabmParamCounts,
    computeArch5MabmParamCounts,
    parseMabmHeader,
  } = await typesPromise;
  const {
    getLoadedBubbleModelBytes,
    getLoadedBubbleModelHeader,
    loadBubbleModelAsset,
    resetBubbleModelAssetLoaderForTests,
  } = await loaderPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  assert.equal(MABM_ARCH_V5_ID, 5);

  // Exact +30*(c1+c2) weights and +2*(c1+c2) biases/scales delta vs arch=4 on matching %4 channels.
  const spec4 = computeArch4MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 1);
  const spec5Unified = computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 2);
  const spec5UnifiedQ1 = computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 1);
  assert.ok(spec4 && spec5Unified && spec5UnifiedQ1);
  assert.equal(spec5Unified.weightCount, spec4.weightCount + 30 * (36 + 80));
  assert.equal(spec5Unified.biasCount, spec4.biasCount + 2 * (36 + 80));
  assert.equal(spec5Unified.scaleCount, spec5Unified.biasCount);
  assert.deepEqual(spec5Unified, spec5UnifiedQ1);

  // Even non-%4 channel acceptance (e.g. c0=22) & invalid argument rejection.
  const spec5Even22 = computeArch5MabmParamCounts(22, 40, 92, 208, 480, 4, 24, 3, 5, 96, 4, 2);
  assert.ok(spec5Even22 && spec5Even22.fileBytes > MABM_HEADER_BYTES);
  assert.equal(computeArch5MabmParamCounts(21, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 2), null, 'arch=5 rejects odd c0');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 23, 3, 5, 96, 4, 2), null, 'arch=5 rejects odd cr');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 0), null, 'arch=5 rejects quantMode=0');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 4, 3), null, 'arch=5 rejects quantMode=3');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 3, 4, 96, 4, 2), null, 'arch=5 requires inChannels=5');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 4, 24, 4, 5, 96, 4, 2), null, 'arch=5 rejects outChannels=4');
  assert.equal(computeArch5MabmParamCounts(20, 36, 80, 176, 400, 5, 24, 3, 5, 96, 4, 2), null, 'arch=5 rejects nBot=5');

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));

  const buildArch5Buf = ({
    inputSize = 384,
    c0 = 20,
    c1 = 36,
    c2 = 80,
    c3 = 176,
    cb = 400,
    nBot = 4,
    cr = 24,
    outChannels = 3,
    inChannels = 5,
    dAttn = 96,
    numHeads = 4,
    quantMode = 2,
    weightCountDelta = 0,
    reservedByte = 0,
    badCrc = false,
    overrideQuantModeHeader = null,
  } = {}) => {
    const spec = computeArch5MabmParamCounts(
      c0,
      c1,
      c2,
      c3,
      cb,
      nBot,
      cr,
      outChannels,
      inChannels,
      dAttn,
      numHeads,
      quantMode,
    );
    assert.ok(spec);
    const buf = new Uint8Array(spec.fileBytes);
    buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
    const dv = new DataView(buf.buffer);
    dv.setUint32(4, 2, true);
    dv.setUint32(8, MABM_ARCH_V5_ID, true);
    dv.setUint32(12, inputSize, true);
    dv.setUint32(16, (spec.weightCount + weightCountDelta) >>> 0, true);
    dv.setUint32(20, spec.biasCount, true);
    dv.setUint16(28, c0, true);
    dv.setUint16(30, c1, true);
    dv.setUint16(32, c2, true);
    dv.setUint16(34, c3, true);
    dv.setUint16(36, cb, true);
    dv.setUint16(38, nBot, true);
    dv.setUint16(40, cr, true);
    dv.setUint16(42, outChannels, true);
    dv.setUint16(44, inChannels, true);
    dv.setUint16(46, dAttn, true);
    dv.setUint16(48, numHeads, true);
    dv.setUint16(50, overrideQuantModeHeader ?? quantMode, true);
    dv.setUint32(52, spec.scaleCount, true);
    if (reservedByte) buf[63] = reservedByte;

    for (let i = 0; i < spec.scaleCount; i += 1) {
      dv.setUint16(MABM_HEADER_BYTES + i * 2, 0x2400, true);
    }
    const crc = wasm.crc32(buf.subarray(MABM_HEADER_BYTES)) >>> 0;
    dv.setUint32(24, badCrc ? (crc ^ 0x1) >>> 0 : crc, true);
    return { buf, spec };
  };

  // Direct parseMabmHeader checks for both (20,36,80,176,400) and c0=22 (22,40,92,208,480) + quantMode=1.
  const unifiedQ2 = buildArch5Buf({ quantMode: 2 });
  const hdrUnified = parseMabmHeader(unifiedQ2.buf);
  assert.ok(hdrUnified, 'parseMabmHeader must accept valid arch=5 quantMode=2 (20,36,80,176,400)');
  assert.equal(hdrUnified.archId, 5);
  assert.equal(hdrUnified.inputSize, 384);
  assert.equal(hdrUnified.inChannels, 5);
  assert.equal(hdrUnified.outChannels, 3);
  assert.equal(hdrUnified.quantMode, 2);
  assert.equal(hdrUnified.weightCount, unifiedQ2.spec.weightCount);
  assert.equal(hdrUnified.biasCount, unifiedQ2.spec.biasCount);
  assert.equal(hdrUnified.scaleCount, unifiedQ2.spec.scaleCount);
  assert.equal(hdrUnified.expectedBytes, unifiedQ2.spec.fileBytes);

  const even22Q2 = buildArch5Buf({ c0: 22, c1: 40, c2: 92, c3: 208, cb: 480, quantMode: 2 });
  const hdrEven22 = parseMabmHeader(even22Q2.buf);
  assert.ok(hdrEven22, 'parseMabmHeader must accept valid arch=5 quantMode=2 with even c0=22');
  assert.equal(hdrEven22.archId, 5);
  assert.equal(hdrEven22.quantMode, 2);
  assert.equal(hdrEven22.expectedBytes, even22Q2.spec.fileBytes);

  const unifiedQ1 = buildArch5Buf({ inputSize: 320, quantMode: 1 });
  const hdrQ1 = parseMabmHeader(unifiedQ1.buf);
  assert.ok(hdrQ1 && hdrQ1.archId === 5 && hdrQ1.inputSize === 320 && hdrQ1.quantMode === 1);

  const badCases = [
    ['wrong weightCount', buildArch5Buf({ weightCountDelta: -1 }).buf],
    ['non-zero reserved byte [63]', buildArch5Buf({ reservedByte: 1 }).buf],
    ['bad CRC32', buildArch5Buf({ badCrc: true }).buf],
    ['invalid quantMode=0', buildArch5Buf({ overrideQuantModeHeader: 0 }).buf],
    ['invalid quantMode=3', buildArch5Buf({ overrideQuantModeHeader: 3 }).buf],
  ];
  for (const [label, badBuf] of badCases) {
    assert.equal(parseMabmHeader(badBuf), null, `parseMabmHeader must reject arch=5 ${label}`);
  }

  // End-to-end loadBubbleModelAsset singleton loader tests with mocked fetch/window/hardware.
  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const restoreHardware = installMockHardwareGlobals();
  try {
    globalThis.window = {
      location: { origin: 'https://reader.example', pathname: '/reader/series/0TSIDSERIES01/book/0TSIDBOOK0001' },
    };

    for (const [label, sample] of [
      ['arch=5 quantMode=2 (20,36,80,176,400)', unifiedQ2],
      ['arch=5 quantMode=2 (22,40,92,208,480)', even22Q2],
      ['arch=5 quantMode=1 (S=320)', unifiedQ1],
    ]) {
      resetBubbleModelAssetLoaderForTests();
      globalThis.fetch = async () => ({
        ok: true,
        arrayBuffer: async () => sample.buf.slice().buffer,
      });
      const loaded = await loadBubbleModelAsset();
      assert.ok(loaded instanceof Uint8Array, `loadBubbleModelAsset must succeed for ${label}`);
      assert.equal(loaded.byteLength, sample.buf.byteLength);
      assert.equal(getLoadedBubbleModelBytes(), loaded);
      const loadedHdr = getLoadedBubbleModelHeader();
      assert.ok(loadedHdr && loadedHdr.archId === 5);
      assert.equal(loadedHdr.quantMode, new DataView(sample.buf.buffer).getUint16(50, true));
    }

    for (const [label, badBuf] of badCases) {
      resetBubbleModelAssetLoaderForTests();
      globalThis.fetch = async () => ({
        ok: true,
        arrayBuffer: async () => badBuf.slice().buffer,
      });
      assert.equal(await loadBubbleModelAsset(), null, `loadBubbleModelAsset must return null for arch=5 ${label}`);
      assert.equal(getLoadedBubbleModelBytes(), null);
      assert.equal(getLoadedBubbleModelHeader(), null);
    }
  } finally {
    resetBubbleModelAssetLoaderForTests();
    globalThis.window = originalWindow;
    globalThis.fetch = originalFetch;
    restoreHardware();
  }
});

test('v5-1c: pure JS reference forward matches bubble_core.wasm ma_unet_forward_v4 on non-zero arch=5 W8A8 (quantMode=2) with StripDW 15x1/1x15 & MHSA (maxAbsDiff <= 2e-5)', async () => {
  const { MABM_ARCH_V5_ID, MABM_HEADER_BYTES, computeArch5MabmParamCounts, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  const heapBase = wasm.heapUsedBytes();

  // Small deterministic non-%4 even-channel config exercising every arch=5 W8A8 path:
  // - even non-%4 channels (c0=10, c1=10, cb=14, cr=10) + non-%8 chunk padding + odd refine_proj inC=25
  // - enc1_res & enc2_res 15x1 + 1x15 StripDW
  // - bot[0..1] dilations d=1, d=2 + TinyMHSA (dAttn=16, numHeads=4) + refine_res2 d=2 + 3 output heads
  const cfg = {
    S: 256,
    c0: 10,
    c1: 10,
    c2: 12,
    c3: 12,
    cb: 14,
    nBot: 2,
    cr: 10,
    inCh: 5,
    outCh: 3,
    dAttn: 16,
    numHeads: 4,
    quantMode: 2,
  };
  const spec = computeArch5MabmParamCounts(
    cfg.c0,
    cfg.c1,
    cfg.c2,
    cfg.c3,
    cfg.cb,
    cfg.nBot,
    cfg.cr,
    cfg.outCh,
    cfg.inCh,
    cfg.dAttn,
    cfg.numHeads,
    cfg.quantMode,
  );
  assert.ok(spec);

  const f32ToF16 = (val) => {
    const f = new Float32Array([val]);
    const u = new Uint32Array(f.buffer)[0];
    const sign = (u >>> 16) & 0x8000;
    const exp = ((u >>> 23) & 0xff) - 127 + 15;
    const mant = (u & 0x7fffff) >>> 13;
    if (exp <= 0) return sign;
    if (exp >= 31) return sign | 0x7c00;
    return sign | (exp << 10) | mant;
  };
  const f16TmpU32 = new Uint32Array(1);
  const f16TmpF32 = new Float32Array(f16TmpU32.buffer);
  const f16ToF32 = (bits) => {
    const sign = (bits >>> 15) & 1;
    const exp = (bits >>> 10) & 0x1f;
    let mant = bits & 0x3ff;
    let outBits = 0;
    if (exp === 0) {
      if (mant === 0) {
        outBits = (sign << 31) >>> 0;
      } else {
        let e = 113;
        while ((mant & 0x400) === 0) {
          mant <<= 1;
          e -= 1;
        }
        mant &= 0x3ff;
        outBits = ((sign << 31) | (e << 23) | (mant << 13)) >>> 0;
      }
    } else if (exp === 31) {
      outBits = ((sign << 31) | 0x7f800000 | (mant << 13)) >>> 0;
    } else {
      outBits = ((sign << 31) | ((exp + 112) << 23) | (mant << 13)) >>> 0;
    }
    f16TmpU32[0] = outBits;
    return f16TmpF32[0];
  };

  // Build deterministic non-zero arch=5 W8A8 .mabm payload (strictly int8 in [-127, 127]).
  const buf = new Uint8Array(spec.fileBytes);
  const dv = new DataView(buf.buffer);
  buf.set([0x4d, 0x41, 0x42, 0x4d], 0);
  dv.setUint32(4, 2, true);
  dv.setUint32(8, MABM_ARCH_V5_ID, true);
  dv.setUint32(12, cfg.S, true);
  dv.setUint32(16, spec.weightCount, true);
  dv.setUint32(20, spec.biasCount, true);
  dv.setUint16(28, cfg.c0, true);
  dv.setUint16(30, cfg.c1, true);
  dv.setUint16(32, cfg.c2, true);
  dv.setUint16(34, cfg.c3, true);
  dv.setUint16(36, cfg.cb, true);
  dv.setUint16(38, cfg.nBot, true);
  dv.setUint16(40, cfg.cr, true);
  dv.setUint16(42, cfg.outCh, true);
  dv.setUint16(44, cfg.inCh, true);
  dv.setUint16(46, cfg.dAttn, true);
  dv.setUint16(48, cfg.numHeads, true);
  dv.setUint16(50, cfg.quantMode, true);
  dv.setUint32(52, spec.scaleCount, true);

  let rng = 0x2026a517;
  const nextU32 = () => {
    rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
    return rng;
  };
  let off = MABM_HEADER_BYTES;
  for (let i = 0; i < spec.scaleCount; i += 1) {
    const sc = 0.0012 + (((nextU32() >>> 16) & 0xffff) / 65535.0) * 0.0028;
    dv.setUint16(off, f32ToF16(sc), true);
    off += 2;
  }
  for (let i = 0; i < spec.weightCount; i += 1) {
    const q = ((nextU32() >>> 24) % 255) - 127; // [-127, 127], never -128
    buf[off + i] = q & 0xff;
  }
  off += spec.weightCount;
  for (let i = 0; i < spec.biasCount; i += 1) {
    const bv = (((nextU32() >>> 16) & 0xffff) / 65535.0 - 0.5) * 0.24;
    dv.setFloat32(off, bv, true);
    off += 4;
  }
  const crc = wasm.crc32(buf.subarray(MABM_HEADER_BYTES)) >>> 0;
  dv.setUint32(24, crc, true);
  assert.ok(parseMabmHeader(buf), 'small arch=5 W8A8 test .mabm must pass parseMabmHeader');

  // Build non-trivial 5-channel 256x256 spatial input tensor with smooth & high-frequency features.
  const S = cfg.S;
  const P0 = S * S;
  const input = new Float32Array(cfg.inCh * P0);
  for (let c = 0; c < cfg.inCh; c += 1) {
    const base = c * P0;
    for (let y = 0; y < S; y += 1) {
      const row = base + y * S;
      for (let x = 0; x < S; x += 1) {
        const v =
          0.5 +
          0.35 * Math.sin((x + c * 19) * 0.07) * Math.cos((y + c * 11) * 0.05) +
          0.15 * ((((x * 13 + y * 7 + c * 29) & 31) - 15.5) / 15.5);
        input[row + x] = Math.fround(v);
      }
    }
  }

  // Run bubble_core.wasm forwardV4 (exercising __wasm_simd128__ W8A8 + StripDW + MHSA kernels).
  const loaded = wasm.loadModel(buf);
  assert.deepEqual(loaded, { loaded: true, inputSize: S, inChannels: 5, outChannels: 3, archId: 5 });
  const wasmOut = wasm.forwardV4(input);
  const wasmSticker = new Float32Array(wasmOut.sticker);
  const wasmOwnRim = new Float32Array(wasmOut.ownRim);
  const wasmNeckWall = new Float32Array(wasmOut.neckWall);
  wasm.freeArena();
  wasm.freeModel();
  assert.equal(wasm.heapUsedBytes(), heapBase, 'WASM heap must leak 0 bytes after arch=5 W8A8 forwardV4');

  // Independent pure-JS reference implementation of arch=5 quantMode=2 (W8A8 + StripDW + TinyMHSA).
  // Match WASM's deterministic 2-step Cody-Waite f32 expf (<= 1 ULP vs libm expf) so no single pixel
  // straddles a k+0.5 W8A8 symmetric quantization cliff purely due to 1-ULP expf differences.
  const cwTmpU32 = new Uint32Array(1);
  const cwTmpF32 = new Float32Array(cwTmpU32.buffer);
  const expfCw6F32 = (x) => {
    const kInvLn2 = Math.fround(1.4426950408889634);
    const kLn2Hi = Math.fround(0.693145751953125);
    const kLn2Lo = Math.fround(1.4286068203094172e-6);
    const kf = Math.fround(Math.floor(Math.fround(Math.fround(x * kInvLn2) + 0.5)));
    const r = Math.fround(Math.fround(x - Math.fround(kf * kLn2Hi)) - Math.fround(kf * kLn2Lo));
    const r2 = Math.fround(r * r);
    const p01 = Math.fround(1.0 + r);
    const p23 = Math.fround(0.5 + Math.fround(Math.fround(0.16666472) * r));
    const p45 = Math.fround(Math.fround(0.0416666418) + Math.fround(Math.fround(0.0083755255) * r));
    const p456 = Math.fround(p45 + Math.fround(Math.fround(0.0013888949) * r2));
    const p = Math.fround(p01 + Math.fround(r2 * Math.fround(p23 + Math.fround(r2 * p456))));
    cwTmpU32[0] = ((Math.trunc(kf) + 127) << 23) >>> 0;
    return Math.fround(p * cwTmpF32[0]);
  };
  const siluF32 = (x) => {
    if (x <= -80.0) return 0.0;
    if (x >= 80.0) return 80.0;
    return Math.fround(x / Math.fround(1.0 + expfCw6F32(Math.fround(-x))));
  };
  const sigmoidF32 = (x) => {
    if (x <= -80.0) return 0.0;
    if (x >= 80.0) return 1.0;
    return Math.fround(1.0 / Math.fround(1.0 + expfCw6F32(Math.fround(-x))));
  };

  let sCursor = 0;
  let wCursor = 0;
  let bCursor = 0;
  const sByteBase = MABM_HEADER_BYTES;
  const wByteBase = sByteBase + spec.scaleCount * 2;
  const bByteBase = wByteBase + spec.weightCount;

  const readFp32Layer = (outCh, elems) => {
    const weights = new Float32Array(outCh * elems);
    const biases = new Float32Array(outCh);
    for (let oc = 0; oc < outCh; oc += 1) {
      const sc = f16ToF32(dv.getUint16(sByteBase + sCursor * 2, true));
      sCursor += 1;
      for (let e = 0; e < elems; e += 1) {
        const raw = buf[wByteBase + wCursor];
        wCursor += 1;
        const q = raw >= 128 ? raw - 256 : raw;
        assert.notEqual(q, -128);
        weights[oc * elems + e] = Math.fround(q * sc);
      }
      biases[oc] = dv.getFloat32(bByteBase + bCursor * 4, true);
      bCursor += 1;
    }
    return { weights, biases };
  };

  const readW8A8Layer = (outCh, inCh) => {
    const wQ8 = new Int8Array(outCh * inCh);
    const scales = new Float32Array(outCh);
    const biases = new Float32Array(outCh);
    for (let oc = 0; oc < outCh; oc += 1) {
      scales[oc] = f16ToF32(dv.getUint16(sByteBase + sCursor * 2, true));
      sCursor += 1;
      for (let ic = 0; ic < inCh; ic += 1) {
        const raw = buf[wByteBase + wCursor];
        wCursor += 1;
        const q = raw >= 128 ? raw - 256 : raw;
        assert.notEqual(q, -128);
        wQ8[oc * inCh + ic] = q;
      }
      biases[oc] = dv.getFloat32(bByteBase + bCursor * 4, true);
      bCursor += 1;
    }
    return { wQ8, scales, biases };
  };

  const refConv3x3Silu = (src, inCh, outCh, H, W, layer) => {
    const plane = H * W;
    const out = new Float32Array(outCh * plane);
    for (let oc = 0; oc < outCh; oc += 1) {
      const dstOff = oc * plane;
      const bias = layer.biases[oc];
      for (let i = 0; i < plane; i += 1) out[dstOff + i] = bias;
      for (let ic = 0; ic < inCh; ic += 1) {
        const srcOff = ic * plane;
        const kOff = (oc * inCh + ic) * 9;
        const k00 = layer.weights[kOff + 0], k01 = layer.weights[kOff + 1], k02 = layer.weights[kOff + 2];
        const k10 = layer.weights[kOff + 3], k11 = layer.weights[kOff + 4], k12 = layer.weights[kOff + 5];
        const k20 = layer.weights[kOff + 6], k21 = layer.weights[kOff + 7], k22 = layer.weights[kOff + 8];
        for (let y = 0; y < H; y += 1) {
          const r0 = y > 0 ? srcOff + (y - 1) * W : -1;
          const r1 = srcOff + y * W;
          const r2 = y + 1 < H ? srcOff + (y + 1) * W : -1;
          const dRow = dstOff + y * W;
          for (let x = 0; x < W; x += 1) {
            let acc = out[dRow + x];
            if (r0 >= 0) {
              if (x > 0) acc = Math.fround(acc + Math.fround(src[r0 + x - 1] * k00));
              acc = Math.fround(acc + Math.fround(src[r0 + x] * k01));
              if (x + 1 < W) acc = Math.fround(acc + Math.fround(src[r0 + x + 1] * k02));
            }
            if (x > 0) acc = Math.fround(acc + Math.fround(src[r1 + x - 1] * k10));
            acc = Math.fround(acc + Math.fround(src[r1 + x] * k11));
            if (x + 1 < W) acc = Math.fround(acc + Math.fround(src[r1 + x + 1] * k12));
            if (r2 >= 0) {
              if (x > 0) acc = Math.fround(acc + Math.fround(src[r2 + x - 1] * k20));
              acc = Math.fround(acc + Math.fround(src[r2 + x] * k21));
              if (x + 1 < W) acc = Math.fround(acc + Math.fround(src[r2 + x + 1] * k22));
            }
            out[dRow + x] = acc;
          }
        }
      }
      for (let i = 0; i < plane; i += 1) out[dstOff + i] = siluF32(out[dstOff + i]);
    }
    return out;
  };

  const refDwConv3x3 = (src, ch, inH, inW, stride, dilation, layer, applySilu) => {
    const outH = stride === 2 ? inH >> 1 : inH;
    const outW = stride === 2 ? inW >> 1 : inW;
    const inPlane = inH * inW;
    const outPlane = outH * outW;
    const out = new Float32Array(ch * outPlane);
    for (let c = 0; c < ch; c += 1) {
      const sBase = c * inPlane;
      const dBase = c * outPlane;
      const kOff = c * 9;
      const bias = layer.biases[c];
      const k00 = layer.weights[kOff + 0], k01 = layer.weights[kOff + 1], k02 = layer.weights[kOff + 2];
      const k10 = layer.weights[kOff + 3], k11 = layer.weights[kOff + 4], k12 = layer.weights[kOff + 5];
      const k20 = layer.weights[kOff + 6], k21 = layer.weights[kOff + 7], k22 = layer.weights[kOff + 8];
      for (let oy = 0; oy < outH; oy += 1) {
        const iy = oy * stride;
        const iy0 = iy - dilation;
        const iy2 = iy + dilation;
        const r0 = iy0 >= 0 && iy0 < inH ? sBase + iy0 * inW : -1;
        const r1 = sBase + iy * inW;
        const r2 = iy2 >= 0 && iy2 < inH ? sBase + iy2 * inW : -1;
        const dRow = dBase + oy * outW;
        for (let ox = 0; ox < outW; ox += 1) {
          const ix = ox * stride;
          const ix0 = ix - dilation;
          const ix2 = ix + dilation;
          let acc = bias;
          if (r0 >= 0) {
            if (ix0 >= 0) acc = Math.fround(acc + Math.fround(src[r0 + ix0] * k00));
            acc = Math.fround(acc + Math.fround(src[r0 + ix] * k01));
            if (ix2 < inW) acc = Math.fround(acc + Math.fround(src[r0 + ix2] * k02));
          }
          if (ix0 >= 0) acc = Math.fround(acc + Math.fround(src[r1 + ix0] * k10));
          acc = Math.fround(acc + Math.fround(src[r1 + ix] * k11));
          if (ix2 < inW) acc = Math.fround(acc + Math.fround(src[r1 + ix2] * k12));
          if (r2 >= 0) {
            if (ix0 >= 0) acc = Math.fround(acc + Math.fround(src[r2 + ix0] * k20));
            acc = Math.fround(acc + Math.fround(src[r2 + ix] * k21));
            if (ix2 < inW) acc = Math.fround(acc + Math.fround(src[r2 + ix2] * k22));
          }
          out[dRow + ox] = applySilu ? siluF32(acc) : acc;
        }
      }
    }
    return out;
  };

  const refAddStripDwAndSilu = (src, ch, H, W, stripV, stripH, dst) => {
    const plane = H * W;
    for (let c = 0; c < ch; c += 1) {
      const sBase = c * plane;
      const dBase = c * plane;
      const svOff = c * 15;
      const shOff = c * 15;
      const svB = stripV.biases[c];
      const shB = stripH.biases[c];
      for (let y = 0; y < H; y += 1) {
        const dRow = dBase + y * W;
        for (let x = 0; x < W; x += 1) {
          let accV = svB;
          for (let ky = -7; ky <= 7; ky += 1) {
            const ry = y + ky;
            if (ry >= 0 && ry < H) {
              accV = Math.fround(accV + Math.fround(src[sBase + ry * W + x] * stripV.weights[svOff + ky + 7]));
            }
          }
          let cur = Math.fround(dst[dRow + x] + accV);
          let accH = shB;
          const sRow = sBase + y * W;
          for (let kx = -7; kx <= 7; kx += 1) {
            const rx = x + kx;
            if (rx >= 0 && rx < W) {
              accH = Math.fround(accH + Math.fround(src[sRow + rx] * stripH.weights[shOff + kx + 7]));
            }
          }
          cur = Math.fround(cur + accH);
          dst[dRow + x] = siluF32(cur);
        }
      }
    }
  };

  const refPw1x1W8A8 = (src, inCh, outCh, plane, layer, residualX, mode) => {
    const out = new Float32Array(outCh * plane);
    const qBuf = new Int8Array(inCh);
    for (let p = 0; p < plane; p += 1) {
      let maxAbs = 0.0;
      for (let ic = 0; ic < inCh; ic += 1) {
        const a = Math.abs(src[ic * plane + p]);
        if (a > maxAbs) maxAbs = a;
      }
      let xScale = 0.0;
      if (maxAbs > 0.0) {
        const invS = Math.fround(127.0 / maxAbs);
        xScale = Math.fround(maxAbs / 127.0);
        for (let ic = 0; ic < inCh; ic += 1) {
          const scaled = Math.fround(src[ic * plane + p] * invS);
          let q = Math.trunc(scaled >= 0.0 ? Math.fround(scaled + 0.5) : Math.fround(scaled - 0.5));
          if (q > 127) q = 127;
          if (q < -127) q = -127;
          qBuf[ic] = q;
        }
      } else {
        qBuf.fill(0);
      }
      for (let oc = 0; oc < outCh; oc += 1) {
        let dot = 0;
        const wRow = oc * inCh;
        for (let ic = 0; ic < inCh; ic += 1) {
          dot += qBuf[ic] * layer.wQ8[wRow + ic];
        }
        const prodScale = Math.fround(xScale * layer.scales[oc]);
        const h = Math.fround(layer.biases[oc] + Math.fround(Math.fround(dot) * prodScale));
        out[oc * plane + p] =
          mode === 1 ? siluF32(Math.fround(residualX[oc * plane + p] + h)) : siluF32(h);
      }
    }
    return out;
  };

  const refPw1x1Fp32 = (src, inCh, outCh, plane, layer, residualX, mode) => {
    const out = new Float32Array(outCh * plane);
    for (let oc = 0; oc < outCh; oc += 1) {
      const wRow = oc * inCh;
      const bias = layer.biases[oc];
      const dOff = oc * plane;
      for (let p = 0; p < plane; p += 1) {
        let acc = bias;
        for (let ic = 0; ic < inCh; ic += 1) {
          acc = Math.fround(acc + Math.fround(src[ic * plane + p] * layer.weights[wRow + ic]));
        }
        if (mode === 2) {
          out[dOff + p] = sigmoidF32(acc);
        } else if (mode === 4) {
          out[dOff + p] = Math.fround(residualX[dOff + p] + acc);
        } else {
          out[dOff + p] = acc;
        }
      }
    }
    return out;
  };

  const refUp2x = (src, ch, inH, inW) => {
    const outH = inH * 2;
    const outW = inW * 2;
    const inPlane = inH * inW;
    const outPlane = outH * outW;
    const out = new Float32Array(ch * outPlane);
    const x0Tab = new Int32Array(outW);
    const x1Tab = new Int32Array(outW);
    const wxTab = new Float32Array(outW);
    for (let ox = 0; ox < outW; ox += 1) {
      const sx = Math.max(0, Math.min(inW - 1, Math.fround(Math.fround((ox + 0.5) * 0.5) - 0.5)));
      const x0 = Math.floor(sx);
      x0Tab[ox] = x0;
      x1Tab[ox] = Math.min(x0 + 1, inW - 1);
      wxTab[ox] = Math.fround(sx - x0);
    }
    for (let c = 0; c < ch; c += 1) {
      const sBase = c * inPlane;
      const dBase = c * outPlane;
      for (let oy = 0; oy < outH; oy += 1) {
        const sy = Math.max(0, Math.min(inH - 1, Math.fround(Math.fround((oy + 0.5) * 0.5) - 0.5)));
        const y0 = Math.floor(sy);
        const y1 = Math.min(y0 + 1, inH - 1);
        const wy = Math.fround(sy - y0);
        const invWy = Math.fround(1.0 - wy);
        const r0 = sBase + y0 * inW;
        const r1 = sBase + y1 * inW;
        const dRow = dBase + oy * outW;
        for (let ox = 0; ox < outW; ox += 1) {
          const x0 = x0Tab[ox];
          const x1 = x1Tab[ox];
          const wx = wxTab[ox];
          const invWx = Math.fround(1.0 - wx);
          const top = Math.fround(Math.fround(src[r0 + x0] * invWx) + Math.fround(src[r0 + x1] * wx));
          const bot = Math.fround(Math.fround(src[r1 + x0] * invWx) + Math.fround(src[r1 + x1] * wx));
          out[dRow + ox] = Math.fround(Math.fround(top * invWy) + Math.fround(bot * wy));
        }
      }
    }
    return out;
  };

  const refConcat = (...tensors) => {
    let total = 0;
    for (const t of tensors) total += t.length;
    const out = new Float32Array(total);
    let pos = 0;
    for (const t of tensors) {
      out.set(t, pos);
      pos += t.length;
    }
    return out;
  };

  const refDsConvW8A8 = (src, inCh, outCh, H, W, stride) => {
    const dwLayer = readFp32Layer(inCh, 9);
    const pwLayer = readW8A8Layer(outCh, inCh);
    const dwOut = refDwConv3x3(src, inCh, H, W, stride, 1, dwLayer, true);
    const outH = stride === 2 ? H >> 1 : H;
    const outW = stride === 2 ? W >> 1 : W;
    return refPw1x1W8A8(dwOut, inCh, outCh, outH * outW, pwLayer, null, 0);
  };

  const refDsResW8A8 = (src, ch, H, W, dilation) => {
    const dwLayer = readFp32Layer(ch, 9);
    const pwLayer = readW8A8Layer(ch, ch);
    const dwOut = refDwConv3x3(src, ch, H, W, 1, dilation, dwLayer, true);
    return refPw1x1W8A8(dwOut, ch, ch, H * W, pwLayer, src, 1);
  };

  const refDsResStripW8A8 = (src, ch, H, W) => {
    const dwLayer = readFp32Layer(ch, 9);
    const stripVLayer = readFp32Layer(ch, 15);
    const stripHLayer = readFp32Layer(ch, 15);
    const pwLayer = readW8A8Layer(ch, ch);
    const dwBuf = refDwConv3x3(src, ch, H, W, 1, 1, dwLayer, false);
    refAddStripDwAndSilu(src, ch, H, W, stripVLayer, stripHLayer, dwBuf);
    return refPw1x1W8A8(dwBuf, ch, ch, H * W, pwLayer, src, 1);
  };

  const refTinyMhsa = (x, cb, H, W, dAttn, numHeads) => {
    const N = H * W;
    const qkvLayer = readFp32Layer(3 * dAttn, cb);
    const projLayer = readFp32Layer(cb, dAttn);
    const qkv = refPw1x1Fp32(x, cb, 3 * dAttn, N, qkvLayer, null, 3);
    const Q = qkv.subarray(0, dAttn * N);
    const K = qkv.subarray(dAttn * N, 2 * dAttn * N);
    const V = qkv.subarray(2 * dAttn * N, 3 * dAttn * N);

    const qDim = dAttn >> 2;
    const scaleY = Math.fround(24.0 / H);
    const scaleX = Math.fround(24.0 / W);
    for (let k = 0; k < qDim; k += 1) {
      const invFreq = Math.fround(Math.exp(Math.fround(Math.fround(-9.21034037 * k) / qDim)));
      for (let y = 0; y < H; y += 1) {
        const ay = Math.fround(Math.fround(y * scaleY) * invFreq);
        const sy = Math.fround(Math.sin(ay));
        const cy = Math.fround(Math.cos(ay));
        const rowOff = y * W;
        for (let xPos = 0; xPos < W; xPos += 1) {
          const ax = Math.fround(Math.fround(xPos * scaleX) * invFreq);
          const sx = Math.fround(Math.sin(ax));
          const cx = Math.fround(Math.cos(ax));
          const idx = rowOff + xPos;
          const o0 = (0 * qDim + k) * N + idx;
          const o1 = (1 * qDim + k) * N + idx;
          const o2 = (2 * qDim + k) * N + idx;
          const o3 = (3 * qDim + k) * N + idx;
          Q[o0] = Math.fround(Q[o0] + sy);
          K[o0] = Math.fround(K[o0] + sy);
          Q[o1] = Math.fround(Q[o1] + cy);
          K[o1] = Math.fround(K[o1] + cy);
          Q[o2] = Math.fround(Q[o2] + sx);
          K[o2] = Math.fround(K[o2] + sx);
          Q[o3] = Math.fround(Q[o3] + cx);
          K[o3] = Math.fround(K[o3] + cx);
        }
      }
    }

    const hd = dAttn / numHeads;
    const attnScale = Math.fround(1.0 / Math.fround(Math.sqrt(hd)));
    const mhsaOut = new Float32Array(dAttn * N);
    const scores = new Float32Array(N);
    for (let h = 0; h < numHeads; h += 1) {
      const hOff = h * hd * N;
      for (let qi = 0; qi < N; qi += 1) {
        scores.fill(0);
        for (let d = 0; d < hd; d += 1) {
          const qv = Q[hOff + d * N + qi];
          const kBase = hOff + d * N;
          for (let j = 0; j < N; j += 1) {
            scores[j] = Math.fround(scores[j] + Math.fround(K[kBase + j] * qv));
          }
        }
        let maxS = -Infinity;
        for (let j = 0; j < N; j += 1) {
          scores[j] = Math.fround(scores[j] * attnScale);
          if (scores[j] > maxS) maxS = scores[j];
        }
        let sumExp = 0.0;
        for (let j = 0; j < N; j += 1) {
          const diff = Math.fround(scores[j] - maxS);
          const e = diff <= -104.0 ? 0.0 : Math.fround(Math.exp(diff));
          scores[j] = e;
          sumExp = Math.fround(sumExp + e);
        }
        const invSum = Math.fround(1.0 / sumExp);
        for (let j = 0; j < N; j += 1) scores[j] = Math.fround(scores[j] * invSum);
        for (let d = 0; d < hd; d += 1) {
          const vBase = hOff + d * N;
          let sum = 0.0;
          for (let j = 0; j < N; j += 1) {
            sum = Math.fround(sum + Math.fround(V[vBase + j] * scores[j]));
          }
          mhsaOut[hOff + d * N + qi] = sum;
        }
      }
    }
    return refPw1x1Fp32(mhsaOut, dAttn, cb, N, projLayer, x, 4);
  };

  // Execute exact arch=5 forward schedule in pure JS.
  const S1 = S >> 1;
  const S2 = S >> 2;
  const S3 = S >> 3;
  const S4 = S >> 4;
  const e0 = refConv3x3Silu(input, cfg.inCh, cfg.c0, S, S, readFp32Layer(cfg.c0, cfg.inCh * 9));
  const s0 = refDsResW8A8(e0, cfg.c0, S, S, 1);
  const d1 = refDsConvW8A8(s0, cfg.c0, cfg.c1, S, S, 2);
  const s1 = refDsResStripW8A8(d1, cfg.c1, S1, S1);
  const d2 = refDsConvW8A8(s1, cfg.c1, cfg.c2, S1, S1, 2);
  const s2 = refDsResStripW8A8(d2, cfg.c2, S2, S2);
  const d3 = refDsConvW8A8(s2, cfg.c2, cfg.c3, S2, S2, 2);
  const s3 = refDsResW8A8(d3, cfg.c3, S3, S3, 1);
  let bot = refDsConvW8A8(s3, cfg.c3, cfg.cb, S3, S3, 2);
  const botDils = [1, 2, 4, 6];
  for (let k = 0; k < cfg.nBot; k += 1) {
    bot = refDsResW8A8(bot, cfg.cb, S4, S4, botDils[k]);
  }
  bot = refTinyMhsa(bot, cfg.cb, S4, S4, cfg.dAttn, cfg.numHeads);
  const u3 = refDsConvW8A8(refConcat(refUp2x(bot, cfg.cb, S4, S4), s3), cfg.cb + cfg.c3, cfg.c3, S3, S3, 1);
  const u2 = refDsConvW8A8(refConcat(refUp2x(u3, cfg.c3, S3, S3), s2), cfg.c3 + cfg.c2, cfg.c2, S2, S2, 1);
  const u1 = refDsConvW8A8(refConcat(refUp2x(u2, cfg.c2, S2, S2), s1), cfg.c2 + cfg.c1, cfg.c1, S1, S1, 1);
  const refineProjLayer = readW8A8Layer(cfg.cr, cfg.c1 + cfg.c0 + cfg.inCh);
  const r0 = refPw1x1W8A8(
    refConcat(refUp2x(u1, cfg.c1, S1, S1), s0, input),
    cfg.c1 + cfg.c0 + cfg.inCh,
    cfg.cr,
    P0,
    refineProjLayer,
    null,
    0,
  );
  const r1 = refDsResW8A8(r0, cfg.cr, S, S, 1);
  const r2 = refDsResW8A8(r1, cfg.cr, S, S, 2);
  const headLayer = readFp32Layer(cfg.outCh, cfg.cr);
  const refOut = refPw1x1Fp32(r2, cfg.cr, cfg.outCh, P0, headLayer, null, 2);

  assert.equal(sCursor, spec.scaleCount, 'JS reference must consume exact scaleCount');
  assert.equal(wCursor, spec.weightCount, 'JS reference must consume exact weightCount');
  assert.equal(bCursor, spec.biasCount, 'JS reference must consume exact biasCount');

  const comparisons = [
    ['sticker', wasmSticker, refOut.subarray(0, P0)],
    ['ownRim', wasmOwnRim, refOut.subarray(P0, 2 * P0)],
    ['neckWall', wasmNeckWall, refOut.subarray(2 * P0, 3 * P0)],
  ];
  for (const [label, got, ref] of comparisons) {
    let maxAbsDiff = 0;
    let minVal = Infinity;
    let maxVal = -Infinity;
    for (let i = 0; i < P0; i += 1) {
      const g = got[i];
      const r = ref[i];
      assert.ok(Number.isFinite(g) && g >= 0 && g <= 1, `${label}[${i}] non-finite/out-of-range: ${g}`);
      if (g < minVal) minVal = g;
      if (g > maxVal) maxVal = g;
      const d = Math.abs(g - r);
      if (d > maxAbsDiff) maxAbsDiff = d;
    }
    assert.ok(maxVal - minVal > 0.005, `${label} output must be non-trivial (spread=${(maxVal - minVal).toFixed(6)})`);
    assert.ok(
      maxAbsDiff <= 2e-5,
      `arch=5 W8A8 WASM vs pure-JS reference ${label} maxAbsDiff=${maxAbsDiff.toExponential(3)} exceeds 2e-5`,
    );
  }
});

test('WASM 0-LSB deterministic area resampler (strip & square-ROI invariance) + off-center panel-bloated Stage-1 guard', async () => {
  const { planResampleStrips, planSquareRoiResampleStrips } = await servicePromise;
  const { sanitizeStage1CandidateForTapRoi, computeNaturalStickerRoi } = await stickerPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(fs.readFileSync(WASM_PATH));
  assert.equal(wasm.supportsAreaResample(), true, 'bubble_core.wasm must export deterministic area resamplers');

  // 1. Non-integer >2x area downscale (317x421 -> 109x145): 1-shot vs multi-strip MUST be 0-LSB identical
  //    and MUST preserve 1px black vertical/horizontal panel borders (no Nyquist drop like Cairo).
  const srcW = 317;
  const srcH = 421;
  const dstW = 109;
  const dstH = 145;
  const src = new Uint8ClampedArray(srcW * srcH * 4);
  for (let y = 0; y < srcH; y += 1) {
    for (let x = 0; x < srcW; x += 1) {
      const p = (y * srcW + x) * 4;
      const border = x === 111 || y === 203;
      src[p] = border ? 0 : (x * 7 + y * 3) & 255;
      src[p + 1] = border ? 0 : (x * 5 + y * 11) & 255;
      src[p + 2] = border ? 0 : (x * 13 + y * 2) & 255;
      src[p + 3] = 255;
    }
  }
  const heapBefore = wasm.heapUsedBytes();
  const fullOut = wasm.resampleAreaRgbaStrip({
    srcRgba: src,
    srcW,
    srcH,
    srcYOffset: 0,
    fullSrcH: srcH,
    dstW,
    fullDstH: dstH,
  });
  const strips = planResampleStrips(srcW, srcH, dstH, 35_000);
  assert.ok(strips.length >= 3, `expected >= 3 strips with 35K budget, got ${strips.length}`);
  const stripOut = new Uint8ClampedArray(dstW * dstH * 4);
  for (const s of strips) {
    const sliceH = s.srcY1 - s.srcY0;
    const slice = src.subarray(s.srcY0 * srcW * 4, s.srcY1 * srcW * 4);
    wasm.resampleAreaRgbaStrip({
      srcRgba: slice,
      srcW,
      srcH: sliceH,
      srcYOffset: s.srcY0,
      fullSrcH: srcH,
      dstW,
      fullDstH: dstH,
      dstY0: s.dstY0,
      dstY1: s.dstY1,
      outDst: stripOut,
    });
  }
  assert.deepEqual(stripOut, fullOut, 'WASM strip resample must be 0-LSB identical to full-image resample');

  // 2. Square ROI resample with left/top off-page padding -> 320x320: full vs multi-strip MUST be 0-LSB identical.
  const roiSpan = 400;
  const dstSize = 320;
  const hdW = 317;
  const hdH = 367;
  const fullRoi = wasm.resampleAreaRgbaSquareRoi({
    srcRgba: src.subarray(0, hdW * hdH * 4),
    srcW: hdW,
    srcH: hdH,
    srcYOffset: 0,
    roiX: -45,
    roiY: -33,
    roiSpan,
    hdX: 0,
    hdY: 0,
    hdW,
    hdH,
    dstSize,
    padR: 250,
    padG: 240,
    padB: 230,
  });
  assert.deepEqual(Array.from(fullRoi.subarray(0, 4)), [250, 240, 230, 255]);
  const roiStrips = planSquareRoiResampleStrips(-33, roiSpan, 0, hdH, hdW, dstSize, 35_000);
  assert.ok(roiStrips.length >= 3, `expected >= 3 square ROI strips, got ${roiStrips.length}`);
  const stripRoi = new Uint8ClampedArray(dstSize * dstSize * 4);
  for (const s of roiStrips) {
    const sliceH = s.srcY1 - s.srcY0;
    const slice = sliceH > 0 ? src.subarray(s.srcY0 * hdW * 4, s.srcY1 * hdW * 4) : null;
    wasm.resampleAreaRgbaSquareRoi({
      srcRgba: slice,
      srcW: slice ? hdW : 0,
      srcH: slice ? sliceH : 0,
      srcYOffset: s.srcY0,
      roiX: -45,
      roiY: -33,
      roiSpan,
      hdX: 0,
      hdY: 0,
      hdW,
      hdH,
      dstSize,
      dstY0: s.dstY0,
      dstY1: s.dstY1,
      padR: 250,
      padG: 240,
      padB: 230,
      outDst: stripRoi,
    });
  }
  assert.deepEqual(stripRoi, fullRoi, 'WASM square ROI strip resample must be 0-LSB identical to 1-shot resample');
  assert.equal(wasm.heapUsedBytes(), heapBefore, 'WASM area resamplers must leak 0 bytes');

  // 3. Off-center panel-bloated Stage-1 box (area > 0.09, min(w,h) > 520, tapOffset > 0.30) is clamped
  //    to a tap-centered local window with exact tap seed lock, while large centered double-lobe boxes remain untouched.
  const panelLeakBox = { x: 1014, y: 986, w: 791, h: 761 }; // 2000x2844 -> area=0.106, minSide=0.38, dxRatio=0.38
  const offCenterRes = sanitizeStage1CandidateForTapRoi({
    rect: panelLeakBox,
    pageWidth: 2000,
    pageHeight: 2844,
    tapX: 1710,
    tapY: 1578,
  });
  assert.equal(offCenterRes.isBloated, true);
  assert.equal(offCenterRes.lockSeedToExactTap, true);
  const roiSanitized = computeNaturalStickerRoi(panelLeakBox, 2000, 2844, { x: 1710, y: 1578 }, 1.48, 320);
  assert.equal(roiSanitized.roiSpan, 768);
  assert.ok(Math.abs(roiSanitized.tapModelX - 160) <= 1 && Math.abs(roiSanitized.tapModelY - 160) <= 1);

  // Genuine large double-lobe bubble (area=0.053 <= 0.09, offset=0.24 <= 0.30) must stay untouched.
  const doubleLobeBox = { x: 96, y: 206, w: 565, h: 536 };
  const doubleLobeRes = sanitizeStage1CandidateForTapRoi({
    rect: doubleLobeBox,
    pageWidth: 2000,
    pageHeight: 2872,
    tapX: 240,
    tapY: 503,
  });
  assert.equal(doubleLobeRes.isBloated, false);
  assert.equal(doubleLobeRes.lockSeedToExactTap, false);
  assert.deepEqual(doubleLobeRes.effectiveRect, doubleLobeBox);

  // 4. Actual-tap containment guard: when Stage-1 bbox center-pull moves tapModel away from raw user tap
  //    (e.g. tapping blank corner of an oval bubble's bbox), reject if cleanedSticker at raw tap is 0.
  const { renderNaturalBubbleSticker } = await stickerPromise;
  const cornerTapRoi = computeNaturalStickerRoi(
    { x: 149, y: 1825, w: 565, h: 730 },
    2000,
    2872,
    { x: 200, y: 1982 },
    1.48,
    320,
  );
  assert.equal(typeof cornerTapRoi.rawTapModelX, 'number');
  assert.ok(
    Math.hypot(cornerTapRoi.rawTapModelX - cornerTapRoi.tapModelX, cornerTapRoi.rawTapModelY - cornerTapRoi.tapModelY) > 10,
    'expected center-pull to shift seed > 10px from bbox-corner raw tap',
  );
  const gridN = 320 * 320;
  const fakeProb = new Float32Array(gridN);
  // Paint an oval bubble centered around (170, 175) — completely excluding raw tap (~91, 98)!
  for (let y = 70; y <= 260; y += 1) {
    for (let x = 115; x <= 245; x += 1) {
      const dx = (x - 180) / 62;
      const dy = (y - 165) / 90;
      if (dx * dx + dy * dy <= 1) fakeProb[y * 320 + x] = 0.96;
    }
  }
  const fakeRgba = new Uint8ClampedArray(gridN * 4).fill(255);
  const fakeWasm = {
    modelInputSize: () => 320,
    modelInChannels: () => 5,
    modelArchId: () => 5,
    modelInfo: () => ({ loaded: true, inputSize: 320, inChannels: 5, outChannels: 3, archId: 5 }),
    extractTightBoundsV4: () => ({
      minX: 115,
      minY: 70,
      maxX: 245,
      maxY: 260,
      area: 17500,
      isDarkBubble: false,
      cleanedSticker: fakeProb,
      cleanedRim: null,
    }),
  };
  const rejectedCorner = renderNaturalBubbleSticker(
    {
      modelRgba: fakeRgba,
      roi: cornerTapRoi,
      cachedProbSticker: fakeProb,
      cachedGridSize: 320,
      cachedUsedNeural: true,
      allowExpand: false,
      allowManualFallback: false,
      stage3Only: true,
    },
    fakeWasm,
  );
  assert.equal(rejectedCorner, null, 'bbox-corner raw tap outside cleanedSticker mask must be rejected');

  // Same bubble tapped inside its interior MUST pass cleanly!
  const insideTapRoi = computeNaturalStickerRoi(
    { x: 149, y: 1825, w: 565, h: 730 },
    2000,
    2872,
    { x: 480, y: 2210 },
    1.48,
    320,
  );
  const acceptedInterior = renderNaturalBubbleSticker(
    {
      modelRgba: fakeRgba,
      roi: insideTapRoi,
      cachedProbSticker: fakeProb,
      cachedGridSize: 320,
      cachedUsedNeural: true,
      allowExpand: false,
      allowManualFallback: false,
      stage3Only: true,
    },
    fakeWasm,
  );
  assert.ok(acceptedInterior, 'interior tap inside cleanedSticker mask must be accepted');
});

test('CH-01 off-center multi-lobe Stage-1 tap box refinement decouples bridged neighbors without cutting connected twins', async () => {
  const {
    STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE,
    STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO,
    STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO,
    STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO,
    STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO,
    shouldRefineOffCenterMultiLobeStage1TapBox,
    selectRefinedStage1TapBox,
  } = await stickerPromise;

  assert.equal(STAGE1_MULTILOBE_REFINE_MIN_PAGE_LONG_SIDE, 1200);
  assert.equal(STAGE1_MULTILOBE_REFINE_MIN_AREA_RATIO, 0.040);
  assert.equal(STAGE1_MULTILOBE_REFINE_MIN_SIDE_RATIO, 0.15);
  assert.equal(STAGE1_MULTILOBE_REFINE_MIN_TAP_OFFSET_RATIO, 0.16);
  assert.equal(STAGE1_MULTILOBE_REFINED_MAX_AREA_SHRINK_RATIO, 0.82);

  // 1. Bridged off-center 3-lobe box on high-res page (areaRatio ~0.056, minSide=547>=300, tapOffset ~0.206):
  const bridgedOrig = { x: 759, y: 1672, w: 547, h: 589 };
  const tap = { x: 920, y: 1896 };
  assert.equal(
    shouldRefineOffCenterMultiLobeStage1TapBox({
      rect: bridgedOrig,
      pageWidth: 2000,
      pageHeight: 2872,
      tapX: tap.x,
      tapY: tap.y,
    }),
    true,
    'off-center multi-lobe Stage-1 box on high-res page should trigger local refinement',
  );

  // Higher-res local seed decouples the 3rd neighbor (shrink ratio ~0.455 <= 0.82, tap inside) -> adopted.
  const decoupledSeed = { x: 774, y: 1663, w: 323, h: 454 };
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, decoupledSeed, tap), decoupledSeed);

  // 2. Genuine connected wide-waist double-lobe bubble (~1.01 area ratio > 0.82) -> keep origRect untouched!
  const connectedTwinSeed = { x: 757, y: 1670, w: 550, h: 592 };
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, connectedTwinSeed, tap), bridgedOrig);

  // 3. Seed that expands width beyond origRect.w + 8 even with smaller area -> rejected, keep origRect.
  const widerSeed = { x: 750, y: 1672, w: 560, h: 400 };
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, widerSeed, tap), bridgedOrig);

  // 4. Tap outside decoupled seed (+ margin) -> rejected, keep origRect.
  const farSeed = { x: 1120, y: 1663, w: 200, h: 300 };
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, farSeed, tap), bridgedOrig);

  // 5. Null / invalid seed or tap -> keep origRect safely.
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, null, tap), bridgedOrig);
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, { x: 774, y: 1663, w: Number.NaN, h: 454 }, tap), bridgedOrig);
  assert.deepEqual(selectRefinedStage1TapBox(bridgedOrig, decoupledSeed, null), bridgedOrig);

  // 6. Small page (longSide <= 1200) -> no refinement needed (already near 1:1 at 960px working side).
  assert.equal(
    shouldRefineOffCenterMultiLobeStage1TapBox({
      rect: { x: 300, y: 500, w: 260, h: 280 },
      pageWidth: 900,
      pageHeight: 1200,
      tapX: 370,
      tapY: 600,
    }),
    false,
  );

  // 7. Centered tap (tapOffsetRatio < 0.16) -> no refinement.
  assert.equal(
    shouldRefineOffCenterMultiLobeStage1TapBox({
      rect: bridgedOrig,
      pageWidth: 2000,
      pageHeight: 2872,
      tapX: 1032,
      tapY: 1966,
    }),
    false,
  );

  // 8. Already-bloated panel box (handled by sanitizeStage1CandidateForTapRoi) -> returns false.
  assert.equal(
    shouldRefineOffCenterMultiLobeStage1TapBox({
      rect: { x: 100, y: 200, w: 900, h: 600 },
      pageWidth: 2000,
      pageHeight: 2872,
      tapX: 320,
      tapY: 450,
    }),
    false,
  );

  // 9. Tap far outside origRect (+ margin) -> returns false.
  assert.equal(
    shouldRefineOffCenterMultiLobeStage1TapBox({
      rect: bridgedOrig,
      pageWidth: 2000,
      pageHeight: 2872,
      tapX: 100,
      tapY: 100,
    }),
    false,
  );
});





