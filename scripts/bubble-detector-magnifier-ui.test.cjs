'use strict';

// ReaderBubbleMagnifier popup layout, hoverToZoom, refineWithFullPage, stepping, and click/right-click interaction.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const moduleApi = require('node:module');
const path = require('node:path');
const test = require('node:test');
const {
  geometryPromise,
  servicePromise,
  stickerPromise,
  getWasm,
  installMockHardwareGlobals,
  extractExportedTsFunction,
} = require('./helpers/bubble-detector-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');

async function loadResolveRefinedPopupState() {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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

function loadCreateHoverToZoomController() {
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');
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

test('1A deterministic single-click close removes trySwitchToBubbleAt and disables default full-page scan on sticker open', () => {
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');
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

test('3B-P2-1: stepBubble lazy scan never clears 1A single-click close timer or commits after close/session mismatch', async () => {
  const { findBubbleAt, moveBubbleSelection } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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

test('v4.4.1 ReaderBubbleMagnifier committedToken zero-flash gating & Stage-3 stepping auto-skip / lastValidIndex hold', () => {
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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

test('v4.4.3 Wave 2B Rev441-P1-3: stale tapPoint guard on giant box, stepBubble center reset, and committedToken stepping anti-stretch hold', async () => {
  const { computeNaturalStickerRoi } = await stickerPromise;
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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

test('v4.4.3 Wave 2BF P2-2: resolveDisplayedNaturalStickerState rejects ${token}:0 index collision after lazy [B2] -> [B1, B2, B3] list swap', async () => {
  const { findBubbleAt } = await geometryPromise;
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');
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

test('PC right-click overlay piercing, cold-WASM warmup handoff, and blank-area native menu pass-through', async () => {
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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

test('Wave A2 C4: maybeReplaySwallowedReaderTapOnStage3Veto guards 420ms, scroll<=6px, generation, wasPopupOpenAtTap & re-entrancy', async () => {
  const interactionSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/BubbleInteraction.ts'), 'utf8');
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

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
