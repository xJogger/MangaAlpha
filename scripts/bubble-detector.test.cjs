'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');
const { pathToFileURL } = require('node:url');

const repo = path.join(__dirname, '..');
const hostDir = path.join(repo, 'web/reader/host');
const corePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorCore.ts')).href);
const geometryPromise = import(pathToFileURL(path.join(hostDir, 'BubbleGeometry.ts')).href);
const typesPromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectorTypes.ts')).href);
const servicePromise = import(pathToFileURL(path.join(hostDir, 'BubbleDetectionService.ts')).href);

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

test('bubble settings sanitize defaults, unknown fields, and invalid zoom', async () => {
  const { DEFAULT_BUBBLE_SETTINGS, sanitizeBubbleSettings, bubbleSettingsSignature } = await typesPromise;
  assert.deepEqual(sanitizeBubbleSettings(undefined), DEFAULT_BUBBLE_SETTINGS);
  assert.deepEqual(sanitizeBubbleSettings({ enabled: 1, showOutlines: 'yes', zoom: '9', extra: true }), {
    enabled: false,
    showOutlines: false,
    zoom: 'auto',
  });
  assert.deepEqual(sanitizeBubbleSettings({ enabled: true, showOutlines: true, zoom: '2.5' }), {
    enabled: true,
    showOutlines: true,
    zoom: '2.5',
  });
  assert.equal(bubbleSettingsSignature({ enabled: true, showOutlines: false, zoom: '2' }), '1:0:2');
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
