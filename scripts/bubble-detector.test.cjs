'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const moduleApi = require('node:module');
const path = require('node:path');
const test = require('node:test');
const { pathToFileURL } = require('node:url');

const repo = path.join(__dirname, '..');
const hostDir = path.join(repo, 'web/reader/host');
const corePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorCore.ts')).href);
const geometryPromise = import(pathToFileURL(path.join(hostDir, 'BubbleGeometry.ts')).href);
const typesPromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorTypes.ts')).href);
const servicePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectionService.ts')).href);
const unetPromise = import(pathToFileURL(path.join(hostDir, 'BubbleMicroUnetCore.ts')).href);
const loaderPromise = import(pathToFileURL(path.join(hostDir, 'BubbleModelAssetLoader.ts')).href);
const stickerPromise = import(pathToFileURL(path.join(hostDir, 'NaturalBubbleStickerEngine.ts')).href);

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
  const { detectBubbles } = await corePromise;
  const input = bubbleImage();
  const bubbles = detectBubbles(input, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  const [bubble] = bubbles;
  assert.equal(bubble.kind, 'white');
  assert.ok(bubble.score >= 0.45);
  assert.ok(bubble.textDensity > 0.04);
  const expected = { x: 100, y: 85, w: 200, h: 150 };
  assert.ok(iou(bubble.rect, expected) > 0.7, `IoU too low: ${JSON.stringify(bubble.rect)}`);
});

test('black inverted bubbles use the dark channel', async () => {
  const { detectBubbles } = await corePromise;
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  ellipse(rgba, width, height, 200, 160, 90, 65, 10);
  drawText(rgba, width, height, 200, 160, 4, 3, 245);
  const bubbles = detectBubbles({ width, height, rgba }, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'dark');
  assert.ok(bubbles[0].score >= 0.5);
});

test('a panel containing a bubble is rejected while the inner bubble survives', async () => {
  const { detectBubbles } = await corePromise;
  const input = bubbleImage({ innerPanel: true });
  const bubbles = detectBubbles(input, { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.ok(bubbles[0].rect.w < 200, 'the outer panel must not be returned');
});

test('closed white clothing with internal folds is not treated as a bubble', async () => {
  const { detectBubbles } = await corePromise;
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  ellipse(rgba, width, height, 200, 160, 90, 70, 10, 6);
  for (let i = 0; i < 7; i += 1) fillRect(rgba, width, height, 140 + i * 20, 118, 3, 84, 120);
  const bubbles = detectBubbles({ width, height, rgba }, { readingDirection: 'rtl' });
  assert.deepEqual(bubbles, []);
});

test('a 1-3 px outline gap is sealed by the barrier closing pass', async () => {
  const { detectBubbles } = await corePromise;
  const bubbles = detectBubbles(bubbleImage({ outlineGap: 2 }), { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'white');
});

test('a tinted gradient background still yields the bubble', async () => {
  const { detectBubbles } = await corePromise;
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
  const bubbles = detectBubbles({ width, height, rgba }, { readingDirection: 'rtl' });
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
  const { sortBubbles } = await corePromise;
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
  const { detectLocalSeed } = await corePromise;
  const width = 400;
  const height = 320;
  const rgba = createImage(width, height);
  drawText(rgba, width, height, 180, 150, 7, 2, 10);
  const seed = detectLocalSeed({ width, height, rgba }, 150, 150);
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
      showOutlines: false,
      zoom: 'auto',
      displayStyle: 'natural_sticker',
      hoverToZoom: false,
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
      showOutlines: true,
      zoom: '2.5',
      displayStyle: 'classic_card',
      hoverToZoom: true,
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
    '1:0:2:natural_sticker:0',
  );
  assert.equal(
    bubbleSettingsSignature({
      enabled: true,
      showOutlines: false,
      zoom: '2',
      displayStyle: 'classic_card',
      hoverToZoom: true,
    }),
    '1:0:2:classic_card:1',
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
  const { detectBubbles } = await corePromise;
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
  const bubbles = detectBubbles(local, { readingDirection: 'rtl', maxCandidates: 8 });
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
  const {
    cancelBubbleDetection,
    clearBubbleDetectionCache,
    detectForImage,
    getCachedBubbles,
  } = await servicePromise;

  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;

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
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
  }
});

async function loadResolveRefinedPopupState() {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  assert.match(
    magnifierSrc,
    /refineWithFullPage[\s\S]{0,450}?setPopup\(\(current\)\s*=>\s*resolveRefinedPopupState\(current,\s*initial,\s*bubbles,\s*24\)\)/,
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

test('BubbleMicroUNet v1 (.mabm) matches golden 16x16 U-Net mask (<=1 LSB, IoU>=0.999) and 8x8 Fast Guided Filter (<=1 LSB)', async () => {
  const {
    MABM_EXPECTED_BYTES,
    parseMabmModel,
    runBubbleMicroUnetForward,
    guidedFilterSnapMaskToNativeCrop,
  } = await unetPromise;

  const goldenPath = path.join(repo, 'tests/fixtures/manga-bubble-mask-golden.json');
  const mabmPath = path.join(repo, 'web/reader/public/models/bubble_micro_unet_v1.mabm');
  const golden = JSON.parse(fs.readFileSync(goldenPath, 'utf8'));
  const raw = fs.readFileSync(mabmPath);
  assert.equal(raw.byteLength, MABM_EXPECTED_BYTES);
  assert.equal(raw.byteLength, golden.modelBytes);

  const model = parseMabmModel(new Uint8Array(raw.buffer, raw.byteOffset, raw.byteLength));
  assert.ok(model, 'valid .mabm must parse cleanly');
  assert.equal(model.header.crc32.toString(16).padStart(8, '0'), golden.crc32Hex);
  assert.equal(model.weights.length, 103924);
  assert.equal(model.biases.length, 1965);

  // Reconstruct exact analytic 256x256x4 fixture from golden JSON.
  const f = golden.fixture;
  const size = f.inputSize;
  const hw = size * size;
  const inp = new Float32Array(4 * hw);
  const [cx, cy] = f.ellipseCenter;
  const [rx, ry] = f.ellipseAxes;
  const [dMin, dMax] = f.ringDist2Range;
  const [sy0, sy1] = f.strokeYRange;
  const [tx, ty] = f.tapSeed;
  const invTwoSigmaSq = 1 / (2 * f.sigma * f.sigma);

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
      const v = rgb / 255.0;
      inp[idx] = v;
      inp[hw + idx] = v;
      inp[2 * hw + idx] = v;
      inp[3 * hw + idx] = Math.exp(-((x - tx) ** 2 + (y - ty) ** 2) * invTwoSigmaSq);
    }
  }

  const prob = runBubbleMicroUnetForward(model, inp);
  assert.equal(prob.length, hw);

  let maxAbsErr = 0;
  let inter = 0;
  let union = 0;
  let fgArea = 0;
  for (let i = 0; i < hw; i += 1) {
    if (prob[i] >= 0.5) fgArea += 1;
  }
  for (let gy = 0; gy < 16; gy += 1) {
    for (let gx = 0; gx < 16; gx += 1) {
      const y = 8 + gy * 16;
      const x = 8 + gx * 16;
      const got = Math.floor(prob[y * 256 + x] * 255.0 + 0.5);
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

  // Fast Guided Filter 64x64 golden check.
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
  const gfOut = guidedFilterSnapMaskToNativeCrop(gLuma, gProb, gs, gs, gf.r, gf.eps);
  let gfMaxAbsErr = 0;
  for (let gy = 0; gy < 8; gy += 1) {
    for (let gx = 0; gx < 8; gx += 1) {
      const got = gfOut[(4 + gy * 8) * gs + (4 + gx * 8)];
      const exp = gf.expectedGrid8x8U8[gy][gx];
      const diff = Math.abs(got - exp);
      if (diff > gfMaxAbsErr) gfMaxAbsErr = diff;
    }
  }
  assert.ok(gfMaxAbsErr <= 1, `guidedFilter 8x8 max abs error ${gfMaxAbsErr} LSB > 1 LSB`);
});

test('malformed .mabm payloads safely reject without throwing and fall back cleanly to classic kernel', async () => {
  const { MABM_EXPECTED_BYTES, validateMabmBuffer, parseMabmModel } = await unetPromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  const raw = fs.readFileSync(path.join(repo, 'web/reader/public/models/bubble_micro_unet_v1.mabm'));
  const validCopy = new Uint8Array(raw.byteLength);
  validCopy.set(raw);

  // 1. Truncated buffer
  assert.equal(validateMabmBuffer(validCopy.subarray(0, 128)), null);
  assert.equal(parseMabmModel(validCopy.subarray(0, MABM_EXPECTED_BYTES - 1)), null);

  // 2. Bad magic
  const badMagic = new Uint8Array(validCopy);
  badMagic[0] = 0x00;
  assert.equal(validateMabmBuffer(badMagic), null);
  assert.equal(parseMabmModel(badMagic), null);

  // 3. Corrupted payload CRC32
  const badCrc = new Uint8Array(validCopy);
  badCrc[1000] ^= 0xff;
  assert.equal(validateMabmBuffer(badCrc), null);
  assert.equal(parseMabmModel(badCrc), null);

  // 4. Invalid version header
  const badVer = new Uint8Array(validCopy);
  new DataView(badVer.buffer).setUint32(4, 99, true);
  assert.equal(parseMabmModel(badVer), null);

  // 5. Sticker engine with null model safely uses classic connected-component/capsule fallback.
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
  const fallbackOut = renderNaturalBubbleSticker(
    {
      modelRgba,
      hdRgba: hdCrop.rgba,
      hdPixelWidth: hdCrop.width,
      hdPixelHeight: hdCrop.height,
      roi,
      bubbleKind: 'white',
      shadowEnabled: true,
      devicePixelRatio: 1,
    },
    null,
  );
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

test('3-pass O(1) box-blur shadow pre-compositing preserves 4 transparent corners, opaque core, tint, and no-shadow toggle', async () => {
  const { compositeStickerWithBoxShadow } = await stickerPromise;
  const fgW = 80;
  const fgH = 60;
  const fgRgba = createImage(fgW, fgH, 250);
  const mask = new Uint8Array(fgW * fgH);
  for (let y = 0; y < fgH; y += 1) {
    for (let x = 0; x < fgW; x += 1) {
      const d = ((x - 40) / 30) ** 2 + ((y - 30) / 22) ** 2;
      if (d <= 1) mask[y * fgW + x] = 255;
    }
  }

  const withShadow = compositeStickerWithBoxShadow(fgRgba, mask, fgW, fgH, {
    shadowEnabled: true,
    blurRadius: 5,
    offsetY: 4,
    shadowOpacity: 0.3,
    rgbaTint: { enabled: true, red: 240, green: 200, blue: 140, alpha: 30, blendMode: 'multiply' },
  });
  const sData = new Uint8ClampedArray(withShadow.rgbaBuffer);
  const sAlpha = (x, y) => sData[(y * withShadow.width + x) * 4 + 3];
  assert.equal(sAlpha(0, 0), 0);
  assert.equal(sAlpha(withShadow.width - 1, 0), 0);
  assert.equal(sAlpha(0, withShadow.height - 1), 0);
  assert.equal(sAlpha(withShadow.width - 1, withShadow.height - 1), 0);

  const cx = withShadow.padLeft + 40;
  const cy = withShadow.padTop + 30;
  assert.equal(sAlpha(cx, cy), 255, 'bubble center must stay fully opaque');
  // Warm sepia multiply tint should pull blue channel noticeably below red channel.
  const centerP = (cy * withShadow.width + cx) * 4;
  assert.ok(sData[centerP] > sData[centerP + 2] + 10, 'rgbaTint must tint foreground pixels');

  // Verify soft shadow halo exists just below the bubble bottom edge.
  const shadowProbeY = withShadow.padTop + 30 + 25;
  const shadowProbeAlpha = sAlpha(cx, shadowProbeY);
  assert.ok(shadowProbeAlpha > 0 && shadowProbeAlpha < 120, `expected soft shadow alpha, got ${shadowProbeAlpha}`);

  // No-shadow mode (e.g. reduced-motion / e-ink) must produce zero shadow halo outside foreground.
  const noShadow = compositeStickerWithBoxShadow(fgRgba, mask, fgW, fgH, { shadowEnabled: false });
  const nData = new Uint8ClampedArray(noShadow.rgbaBuffer);
  const nAlpha = (x, y) => nData[(y * noShadow.width + x) * 4 + 3];
  assert.equal(nAlpha(0, 0), 0);
  assert.equal(nAlpha(noShadow.width - 1, 0), 0);
  assert.equal(nAlpha(0, noShadow.height - 1), 0);
  assert.equal(nAlpha(noShadow.width - 1, noShadow.height - 1), 0);
  assert.equal(nAlpha(noShadow.padLeft + 40, noShadow.padTop + 30 + 25), 0, 'no-shadow mode must not paint shadow pixels');
  assert.equal(nAlpha(noShadow.padLeft + 40, noShadow.padTop + 30), 255);
});

test('Rev-P2-5: openLocalAt stale sequence and state changes reject ghost popups unconditionally', async () => {
  const magnifierSrc = fs.readFileSync(path.join(hostDir, 'ReaderBubbleMagnifier.tsx'), 'utf8');

  // Static structure verification: localReqSeqRef must exist and increment unconditionally
  // in close(), openFromClick(), and the navigation/filter/overlay effect BEFORE `if (!openRef.current)`.
  assert.match(magnifierSrc, /const\s+localReqSeqRef\s*=\s*useRef\(\s*0\s*\)/);
  assert.match(magnifierSrc, /const\s+close\s*=\s*useCallback\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;/);
  assert.match(
    magnifierSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;\s*if\s*\(!openRef\.current\)\s*return;\s*close\(\);/,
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

test('BubbleModelAssetLoader loads static ./models/bubble_micro_unet_v1.mabm once and safely fails on bad payloads', async () => {
  const {
    BUBBLE_MODEL_ASSET_URL,
    getLoadedBubbleModelBytes,
    loadBubbleModelAsset,
    resetBubbleModelAssetLoaderForTests,
  } = await loaderPromise;
  assert.equal(BUBBLE_MODEL_ASSET_URL, './models/bubble_micro_unet_v1.mabm');

  const originalWindow = globalThis.window;
  const originalFetch = globalThis.fetch;
  const validBuf = fs.readFileSync(path.join(repo, 'web/reader/public/models/bubble_micro_unet_v1.mabm'));

  try {
    resetBubbleModelAssetLoaderForTests();
    let fetchCount = 0;
    let lastUrl = '';
    globalThis.window = {
      location: { origin: 'https://reader.example', pathname: '/reader/manga/1/chapter/2' },
    };
    globalThis.fetch = async (url) => {
      fetchCount += 1;
      lastUrl = String(url);
      return {
        ok: true,
        arrayBuffer: async () => validBuf.buffer.slice(validBuf.byteOffset, validBuf.byteOffset + validBuf.byteLength),
      };
    };

    const [a, b] = await Promise.all([loadBubbleModelAsset(), loadBubbleModelAsset()]);
    const c = await loadBubbleModelAsset();
    assert.equal(fetchCount, 1, 'singleton loader must fetch static model at most once');
    assert.equal(lastUrl, 'https://reader.example/reader/models/bubble_micro_unet_v1.mabm');
    assert.ok(a && a === b && b === c && getLoadedBubbleModelBytes() === a);
    assert.equal(a.byteLength, 215772);

    // Corrupt payload fails safely to null without throwing.
    resetBubbleModelAssetLoaderForTests();
    globalThis.fetch = async () => ({
      ok: true,
      arrayBuffer: async () => new ArrayBuffer(128),
    });
    assert.equal(await loadBubbleModelAsset(), null);
    assert.equal(getLoadedBubbleModelBytes(), null);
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
