'use strict';

// Core contracts, entrypoints, settings, geometry, basic classification, and unfiltered channel.

const assert = require('node:assert/strict');
const test = require('node:test');
const {
  wasmPromise,
  geometryPromise,
  typesPromise,
  servicePromise,
  loaderPromise,
  stickerPromise,
  readWasmBytes,
  readMabmBytes,
  getWasm,
  wasmDetectBubbles,
  installMockHardwareGlobals,
  createImage,
  fillRect,
  outlineRect,
  ellipse,
  drawText,
  iou,
  bubbleImage,
  cropImage,
} = require('./helpers/bubble-detector-test-harness.cjs');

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
  const validBuf = readMabmBytes();
  const wasmBuf = readWasmBytes();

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

test('v4.5.2 4-P2-5: loadBubbleCoreWasmFromUrl enforces strict same-origin with location and http(s) suffix in pure Node', async () => {
  const { loadBubbleCoreWasmFromUrl } = await wasmPromise;
  const wasmBuf = readWasmBytes();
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
