'use strict';

// Connected components, barrier closing, flood-fill, cavHint geodesic barriers, neck-wall cuts, and border touch.

const assert = require('node:assert/strict');
const test = require('node:test');
const {
  servicePromise,
  stickerPromise,
  getWasm,
  wasmDetectBubbles,
  wasmDetectLocalSeed,
  installMockHardwareGlobals,
  createImage,
  fillRect,
  outlineRect,
  ellipse,
  drawText,
  iou,
  bubbleImage,
  cropImage,
  drawGateTextGrid,
  runWasmStage3And4,
} = require('./helpers/bubble-detector-test-harness.cjs');

test('a 1-3 px outline gap is sealed by the barrier closing pass', async () => {
  const wasm = await getWasm();
  const bubbles = wasmDetectBubbles(wasm, bubbleImage({ outlineGap: 2 }), { readingDirection: 'rtl' });
  assert.equal(bubbles.length, 1);
  assert.equal(bubbles[0].kind, 'white');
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
