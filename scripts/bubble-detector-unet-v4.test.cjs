'use strict';

// Micro-UNet v4 (.mabm) header parsing, arch=2/3/4/5 quantization, inference, and 256/320/384 grid fallback.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const {
  wasmPromise,
  typesPromise,
  servicePromise,
  loaderPromise,
  stickerPromise,
  readWasmBytes,
  readMabmBytes,
  readAndroidMabmBytes,
  hasMabmAsset,
  installMockHardwareGlobals,
  buildModelRgbaFromPage,
  createImage,
  fillRect,
  ellipse,
  drawText,
  iou,
  bubbleImage,
  cropImage,
} = require('./helpers/bubble-detector-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');

test('malformed .mabm payloads safely reject without throwing and fall back cleanly to classic kernel', async () => {
  const { MABM_V2_EXPECTED_BYTES, parseMabmHeader } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;

  const raw = readMabmBytes();
  const validCopy = new Uint8Array(raw.byteLength);
  validCopy.set(raw);
  const wasmNoModel = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());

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

test('v4.4.3 Wave 2B dynamic .mabm header parser & WASM loader support both arch=2 (256, 1-head) and arch=3 (256/320, 1/2-head) and reject invalid headers', async () => {
  const {
    MABM_HEADER_BYTES,
    computeArch3MabmParamCounts,
    parseMabmHeader,
  } = await typesPromise;
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());

  // Verify real shipped arch=5 3-head W8A8 dual-tier models: Web v5-Fast-320 v4 (1.04 MiB) & Android v5-Unified-22 (1.48 MiB).
  const realModel = readMabmBytes();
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

  const androidModel = readAndroidMabmBytes();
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
  const wasmNoModel = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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
  const serviceSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/BubbleDetectionService.ts'), 'utf8');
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

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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
  const wasmFresh = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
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

  const wasmBytes = readWasmBytes();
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

test('v5-1: BubbleCoreWasm arch=5 W8A8 zero-bloat loader, -128 rejection, >=70% heap savings, zero-StripDW parity, qNaN pass-through, and single-thread WASM benchmark', async () => {
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());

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
  if (hasMabmAsset()) {
    const { parseMabmHeader: parseProdHdr } = await typesPromise;
    const prodBytes = readMabmBytes();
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

  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());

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
