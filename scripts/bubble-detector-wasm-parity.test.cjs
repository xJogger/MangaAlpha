'use strict';

// WASM/JS cross-platform numerical parity, single-source C++17 WASM, SIMD128 admission gate, and deterministic resampler.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const {
  wasmPromise,
  geometryPromise,
  typesPromise,
  servicePromise,
  stickerPromise,
  readWasmBytes,
  readMabmBytes,
  readGoldenFixtureJson,
  getWasm,
  wasmDetectBubbles,
  buildModelRgbaFromPage,
  createImage,
  fillRect,
  ellipse,
  drawText,
  bubbleImage,
  cropImage,
} = require('./helpers/bubble-detector-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');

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

  const golden = readGoldenFixtureJson();
  const raw = readMabmBytes();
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

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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

test('Rev44-P2-5: WASM rejects NaN/Infinity weights & biases, pre-composites alpha over white, and uses BT.709', async () => {
  const { MABM_HEADER_BYTES, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
  const raw = readMabmBytes();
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
  const engineSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/NaturalBubbleStickerEngine.ts'), 'utf8');
  assert.match(engineSrc, /0\.2126\s*\*\s*r\s*\+\s*0\.7152\s*\*\s*g\s*\+\s*0\.0722\s*\*\s*b/);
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

test('v5-1c: pure JS reference forward matches bubble_core.wasm ma_unet_forward_v4 on non-zero arch=5 W8A8 (quantMode=2) with StripDW 15x1/1x15 & MHSA (maxAbsDiff <= 2e-5)', async () => {
  const { MABM_ARCH_V5_ID, MABM_HEADER_BYTES, computeArch5MabmParamCounts, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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
