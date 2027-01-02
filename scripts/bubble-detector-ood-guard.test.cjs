'use strict';

// OOD blank/panel/clothing/artwork/hair/woods rejection, anti-sieve, NaN fallback, and bloated-box/undecoded guards.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const {
  geometryPromise,
  servicePromise,
  loaderPromise,
  stickerPromise,
  readWasmBytes,
  readMabmBytes,
  getWasm,
  getWasmWithModel,
  wasmDetectBubbles,
  wasmDetectLocalSeed,
  installMockHardwareGlobals,
  buildModelRgbaFromPage,
  createImage,
  fillRect,
  outlineRect,
  ellipse,
  drawText,
  iou,
  bubbleImage,
} = require('./helpers/bubble-detector-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');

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
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');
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
  const mabmBytes = readMabmBytes();
  const wasmBytes = readWasmBytes();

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
