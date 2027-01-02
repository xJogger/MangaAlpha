'use strict';

// NaturalBubbleStickerEngine sticker masks, Stage-3/4 morphology, shadows, AA edges, and 3D edge quality.

const assert = require('node:assert/strict');
const test = require('node:test');
const {
  wasmPromise,
  typesPromise,
  servicePromise,
  loaderPromise,
  stickerPromise,
  readWasmBytes,
  getWasm,
  getWasmWithModel,
  installMockHardwareGlobals,
  buildModelRgbaFromPage,
  createImage,
  fillRect,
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
} = require('./helpers/bubble-detector-test-harness.cjs');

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

test('v4.5.0 Wave v4-2BF Nit: renderManualRoundedCapsuleSticker preserves probNeckWall so Worker probCache never poisons subsequent normal clicks', async () => {
  const { MABM_HEADER_BYTES, computeArch4MabmParamCounts } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { renderNaturalBubbleSticker } = await stickerPromise;

  const S = 384;
  const wasmFresh = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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
