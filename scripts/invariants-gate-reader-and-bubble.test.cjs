'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { execFileSync } = require('node:child_process');
const {
  REPO_ROOT,
  HOST_DIR,
  APPLY_HOST_PATH,
  loadTypeScriptAPI,
  readAbsText,
  readRepoText,
  readRepoBytes,
  readHostText,
  readUiShardText,
  repoFileExists,
  readInvariantsLedger,
  stripCLikeComments,
  extractMarkdownSection,
  extractBalancedBlockFrom,
  extractBalancedParensFrom,
  extractFunctionBlock,
  assertTokensInOrder,
} = require('./helpers/invariants-gate-harness.cjs');
const { createStorageMock } = require('./lib/spa-test-harness.cjs');

test('invariant: reader image filter bakes reuse page singleflight and low-bandwidth invalidation', () => {
  const filterService = readHostText('ReaderImageFilterService.ts');

  assert.match(
    filterService,
    /requestManager\.requestImage\s*\(/,
    'ReaderImageFilterService must load page pixels through requestManager.requestImage (ImageSingleflight)'
  );
  assert.match(
    filterService,
    /useReaderPageURL\s*\(/,
    'ReaderImageFilterService must resolve page URLs through useReaderPageURL (?u=<userId>, low_bw=1)'
  );
  assert.match(
    filterService,
    /subscribeLowBandwidthInvalidation\s*\(/,
    'ReaderImageFilterService must subscribe to low-bandwidth invalidation'
  );
  assert.match(
    filterService,
    /clearReaderImageFilterCache/,
    'ReaderImageFilterService must expose cache clearing for low-bandwidth switches'
  );

  const rawPageFetchPatterns = [
    /fetch\s*\(\s*['"`]\/api\/v1\/books\//,
    /fetch\s*\(\s*['"`]\/api\/v1\/series\//,
    /['"`]\/api\/v1\/books\/[^'"`\n]*\/pages\//,
  ];
  for (const pattern of rawPageFetchPatterns) {
    assert.equal(
      pattern.test(filterService),
      false,
      `ReaderImageFilterService must not bypass useReaderPageURL/ImageSingleflight with ${pattern}`
    );
  }
});

// ---------------------------------------------------------------------------
// §6.9 / §3.7 Speech-Bubble Magnifier & Progress Beacon Invariants (Modularized)
// ---------------------------------------------------------------------------

test('invariant: §6.9 bubble_core.wasm single source, retired TS cores, Android.mk exclusion, build-reader.sh checks & dataset licenses', () => {
  const applyHost = readAbsText(APPLY_HOST_PATH);

  // Retired duplicate TS algorithm cores MUST NOT exist (single-source C++17 -> bubble_core.wasm).
  for (const retired of ['BubbleDetectorCore.ts', 'BubbleMicroUnetCore.ts']) {
    assert.equal(
      fs.existsSync(path.join(HOST_DIR, retired)),
      false,
      `${retired} must remain retired (replaced by single-source bubble_core.wasm)`
    );
  }

  assert.equal(
    applyHost.includes('bubble_micro_unet_v2.mabm'),
    true,
    'apply-host.py must copy web/reader/public/models/bubble_micro_unet_v2.mabm into public/models/'
  );
  assert.equal(
    applyHost.includes('bubble_core.wasm'),
    true,
    'apply-host.py must copy web/reader/public/models/bubble_core.wasm into public/models/'
  );

  const wasmRel = 'web/reader/public/models/bubble_core.wasm';
  assert.equal(repoFileExists(wasmRel), true, 'web/reader/public/models/bubble_core.wasm must exist');
  const wasmMagic = readRepoBytes(wasmRel).subarray(0, 4);
  assert.deepEqual(Array.from(wasmMagic), [0x00, 0x61, 0x73, 0x6d], 'bubble_core.wasm must start with \\0asm magic');
  assert.equal(
    repoFileExists('scripts/build-bubble-wasm.sh'),
    true,
    'scripts/build-bubble-wasm.sh must exist'
  );

  // Android.mk must exclude bubble_wasm_exports.cpp (WASM export glue is Web-only).
  const androidMk = readRepoText('android/app/src/main/jni/Android.mk');
  assert.equal(
    androidMk.includes('bubble_wasm_exports.cpp'),
    false,
    'android/app/src/main/jni/Android.mk must never include bubble_wasm_exports.cpp'
  );

  // scripts/build-reader.sh must validate arch=2/3/4/5 MABM header + CRC32 and bubble_core.wasm \x00asm magic.
  const buildReaderSh = readRepoText('scripts/build-reader.sh');
  assertTokensInOrder(
    buildReaderSh,
    ['bubble_micro_unet_v2.mabm', 'arch_id not in (2, 3, 4, 5)', 'zlib.crc32'],
    'scripts/build-reader.sh MABM validator'
  );
  assertTokensInOrder(
    buildReaderSh,
    ['bubble_core.wasm', '\\x00asm'],
    'scripts/build-reader.sh WASM magic validator'
  );

  const datasetsLicenseRel = 'docs/licenses/BUBBLE_MODEL_DATASETS.md';
  assert.equal(repoFileExists(datasetsLicenseRel), true, 'docs/licenses/BUBBLE_MODEL_DATASETS.md must exist');
  const datasetsDoc = readRepoText(datasetsLicenseRel);
  assert.match(datasetsDoc, /Manga109-s/, 'BUBBLE_MODEL_DATASETS.md must acknowledge Manga109-s');
  assert.match(
    datasetsDoc,
    /Copyrighted by Minshan Xie/,
    'BUBBLE_MODEL_DATASETS.md must include verbatim MS92/MangaSegmentation attribution "Copyrighted by Minshan Xie"'
  );
});

test('invariant: §6.9 bubble modules enforce zero page refetch, static asset allowlist, no CSS drop-shadow & Worker zero-copy transfer', () => {
  const applyHost = readAbsText(APPLY_HOST_PATH);
  const bubbleModules = [
    'BubbleDetectorTypes.ts',
    'BubbleCoreWasm.ts',
    'BubbleModelAssetLoader.ts',
    'NaturalBubbleStickerEngine.ts',
    'BubbleDetectorWorker.ts',
    'BubbleDetectionService.ts',
    'BubbleGeometry.ts',
    'BubbleInteraction.ts',
    'ReaderBubbleMagnifier.tsx',
    'ReaderBubbleSettings.tsx',
    'ReaderBubbleQuickControl.tsx',
  ];

  assert.equal(
    applyHost.includes('for name in HOST_MODULES:') && applyHost.includes('shutil.copy2(host_src_dir / name, target_host / name)'),
    true,
    'apply-host.py must copy all HOST_MODULES into src/host/'
  );
  for (const name of bubbleModules) {
    assert.equal(
      applyHost.includes(`"${name}"`),
      true,
      `${name} must be included in apply-host.py HOST_MODULES`
    );

    const source = readHostText(name);
    const codeOnly = stripCLikeComments(source);

    // Main-thread / bubble sticker rendering must NEVER use CSS drop-shadow (WASM 3-pass box shadow only).
    assert.equal(
      /drop-shadow/i.test(codeOnly),
      false,
      `${name} must not use CSS drop-shadow; contour shadow must be pre-composited in bubble_core.wasm`
    );

    if (name === 'BubbleModelAssetLoader.ts') {
      assert.match(
        codeOnly,
        /BUBBLE_MODEL_ASSET_URL\s*=\s*['"]\.\/models\/bubble_micro_unet_v2\.mabm['"]/,
        'BubbleModelAssetLoader.ts must lock static constant BUBBLE_MODEL_ASSET_URL to ./models/bubble_micro_unet_v2.mabm'
      );
      assert.match(
        codeOnly,
        /BUBBLE_WASM_ASSET_URL\s*=\s*['"]\.\/models\/bubble_core\.wasm['"]/,
        'BubbleModelAssetLoader.ts must lock static constant BUBBLE_WASM_ASSET_URL to ./models/bubble_core.wasm'
      );
      assert.match(
        codeOnly,
        /export\s+function\s+loadBubbleModelAsset\s*\(\s*\)/,
        'BubbleModelAssetLoader.loadBubbleModelAsset must accept zero dynamic URL parameters'
      );
      assert.match(
        codeOnly,
        /export\s+function\s+loadBubbleWasmAsset\s*\(\s*\)/,
        'BubbleModelAssetLoader.loadBubbleWasmAsset must accept zero dynamic URL parameters'
      );
      assert.equal(
        codeOnly.includes('force-cache'),
        false,
        'BubbleModelAssetLoader.ts must use cache: "default" instead of force-cache so ETag upgrades propagate'
      );
      assert.match(
        codeOnly,
        /cache:\s*['"]default['"]/,
        'BubbleModelAssetLoader.ts must pass cache: "default" on /reader/models/* fetches'
      );
      for (const token of ['XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL', '/api/']) {
        assert.equal(
          codeOnly.includes(token),
          false,
          `BubbleModelAssetLoader.ts must never access pages or APIs (${token})`
        );
      }
      continue;
    }

    if (name === 'BubbleCoreWasm.ts') {
      assert.match(
        codeOnly,
        /endsWith\(\s*['"]\/models\/bubble_core\.wasm['"]\s*\)/,
        'BubbleCoreWasm.ts must restrict URL loading strictly to /models/bubble_core.wasm'
      );
      assert.match(
        codeOnly,
        /WebAssembly\.instantiateStreaming/,
        'BubbleCoreWasm.ts must prefer WebAssembly.instantiateStreaming with arrayBuffer fallback'
      );
      assert.match(
        codeOnly,
        /class\s+WasmOomError\s+extends\s+Error/,
        'BubbleCoreWasm.ts must expose WasmOomError for OOM circuit breaking'
      );
      assert.equal(
        codeOnly.includes('force-cache'),
        false,
        'BubbleCoreWasm.ts must use cache: "default" instead of force-cache so ETag upgrades propagate'
      );
      assert.match(
        codeOnly,
        /cache:\s*['"]default['"]/,
        'BubbleCoreWasm.ts must pass cache: "default" on /models/bubble_core.wasm fetch'
      );
      for (const requiredExport of [
        'ma_detect_bubbles_rgba_with_context',
        'ma_detect_local_seed_rgba_ex',
        'ma_unet_model_in_channels',
        'ma_unet_build_input_rgba_v4',
        'ma_compute_corner_safe_geodesic_ch4',
        'ma_unet_forward_v4',
        'ma_stage3_extract_tight_bounds_v4',
      ]) {
        assert.equal(
          codeOnly.includes(requiredExport),
          true,
          `BubbleCoreWasm.ts must bind WASM export ${requiredExport}`
        );
      }
      for (const token of ['XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL', '/api/']) {
        assert.equal(
          codeOnly.includes(token),
          false,
          `BubbleCoreWasm.ts must never access pages or APIs (${token})`
        );
      }
      continue;
    }

    for (const token of ['fetch(', 'XMLHttpRequest', 'requestManager.requestImage', 'useReaderPageURL', 'URL.createObjectURL']) {
      assert.equal(
        source.includes(token),
        false,
        `${name} must reuse the already-displayed bitmap and never load page pixels via ${token}`
      );
    }
    assert.equal(
      /['"`]\/api\/v1\/books\/[^'"`\n]*\/pages\//.test(source),
      false,
      `${name} must not build raw /api/v1/books/.../pages/ URLs`
    );
  }

  // Module worker construction and zero-copy [rgbaBuffer] transferable list.
  const service = readHostText('BubbleDetectionService.ts');
  assert.match(
    service,
    /new\s+Worker\(\s*new\s+URL\(\s*['"]\.\/BubbleDetectorWorker\.ts['"]\s*,\s*import\.meta\.url\s*\)\s*,\s*\{\s*type:\s*['"]module['"]\s*\}\s*\)/,
    'BubbleDetectionService must construct the detector worker from a module URL'
  );
  assert.equal(
    service.includes('?worker&inline'),
    false,
    'BubbleDetectionService must not inline the detector worker (?worker&inline)'
  );

  const workerSrc = readHostText('BubbleDetectorWorker.ts');
  const rgbaPostAnchor = workerSrc.indexOf('const { rgbaBuffer } = rendered;');
  assert.ok(rgbaPostAnchor >= 0, 'BubbleDetectorWorker must destructure rgbaBuffer from rendered sticker');
  const postCallIdx = workerSrc.indexOf('workerScope.postMessage(', rgbaPostAnchor);
  const postCallArgs = extractBalancedParensFrom(workerSrc, workerSrc.indexOf('(', postCallIdx));
  assert.ok(postCallArgs, 'BubbleDetectorWorker sticker postMessage call must have balanced parens');
  assert.match(
    postCallArgs,
    /,\s*\[rgbaBuffer\],?\s*\)$/,
    'BubbleDetectorWorker must transfer pre-composited sticker RGBA buffer via [rgbaBuffer]'
  );
  assert.match(
    workerSrc,
    /stage3EffArea:\s*rendered\.stage3EffArea[\s\S]{0,120}?stage3Aspect:\s*rendered\.stage3Aspect[\s\S]{0,120}?tightNaturalRect:\s*rendered\.tightNaturalRect/,
    'BubbleDetectorWorker.ts must forward stage3EffArea, stage3Aspect, and tightNaturalRect to main thread'
  );
});

test('invariant: §6.9 BubbleDetectionService & NaturalBubbleStickerEngine lock R1/R2/R3/R6/R8-c/4A thresholds, 384/320/256 grids & WASM SIMD gate', () => {
  const service = readHostText('BubbleDetectionService.ts');
  const serviceCodeOnly = stripCLikeComments(service);

  assert.match(service, /__mangaalphaUnfilteredPageSources/, 'BubbleDetectionService must maintain WeakMap registry for unfiltered page sources');
  assert.match(service, /MAX_UNFILTERED_DECODE_CACHE\s*=\s*8\b/, 'BubbleDetectionService must cap offscreen unfiltered decode LRU at 8');
  assert.match(service, /while\s*\(\s*unfilteredDecodeCache\.size\s*>\s*MAX_UNFILTERED_DECODE_CACHE\s*\)/);

  const setEnabledBlock = extractFunctionBlock(serviceCodeOnly, 'export function setBubbleMagnifierEnabled(', 'setBubbleMagnifierEnabled');
  assert.match(setEnabledBlock, /unfilteredDecodeCache\.clear\s*\(\s*\)/, 'setBubbleMagnifierEnabled(false) must clear unfilteredDecodeCache');

  assert.equal(/\ballowSilent\s*:\s*true\b/.test(serviceCodeOnly), false, 'BubbleDetectionService must not hardcode allowSilent: true');
  assert.match(serviceCodeOnly, /SINGLE_TAP_TIER2_RESCUE_MIN_SCORE\s*=\s*0\.34\b/);
  const tier2Block = extractFunctionBlock(serviceCodeOnly, 'export function evaluateSingleTapTier2RescueCandidate(', 'evaluateSingleTapTier2RescueCandidate');
  assert.match(tier2Block, /findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*0\s*\)/);

  assert.match(serviceCodeOnly, /LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE\s*=\s*0\.20\b/);
  const lpBlock = extractFunctionBlock(serviceCodeOnly, 'export function evaluateLongPressLocalCandidate(', 'evaluateLongPressLocalCandidate');
  assert.match(lpBlock, /candidate\.score\s*>\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/);
  assert.match(lpBlock, /findBubbleAt\(\s*\[\s*candidate\s*\]\s*,\s*tapX\s*,\s*tapY\s*,\s*toleranceNatural\s*\)/);

  const probeSyncBlock = extractFunctionBlock(serviceCodeOnly, 'export function probeLocalBubbleCandidateSync(', 'probeLocalBubbleCandidateSync');
  assert.match(probeSyncBlock, /allowFallback:\s*false/);
  assert.match(probeSyncBlock, /evaluateLongPressLocalCandidate\s*\(/);

  assert.match(serviceCodeOnly, /R6_SECOND_HOP_MIN_ASPECT\s*=\s*2\.2\b/);
  assert.match(serviceCodeOnly, /R6_MAX_AREA_GROWTH_RATIO\s*=\s*2\.35\b/);
  assert.match(serviceCodeOnly, /R6_PANEL_SWALLOW_MAX_W_RATIO\s*=\s*0\.62\b[\s\S]{0,120}?R6_PANEL_SWALLOW_MAX_H_RATIO\s*=\s*0\.42\b/);
  assert.match(serviceCodeOnly, /export\s+function\s+canAttemptSecondR6Hop\s*\(/);
  assert.match(serviceCodeOnly, /export\s+function\s+shouldAcceptR6ExpandedHop\s*\(/);
  assert.match(serviceCodeOnly, /MAX_CONSECUTIVE_STICKER_TIMEOUTS\s*=\s*2\b/);
  assert.match(serviceCodeOnly, /STICKER_WORKER_TIMEOUT_MS\s*=\s*6000\b/);

  // R1 FastROI expansion (280 / 720 / 0.65)
  assert.match(serviceCodeOnly, /export\s+function\s+computeLocalRegionBounds\([\s\S]{0,220}?ratio\s*=\s*0\.65\b/);
  const localRoiExpandedCalls = serviceCodeOnly.match(/computeLocalRegionBounds\([\s\S]{0,180}?,\s*280,\s*720,\s*0\.65,?\s*\)/g) || [];
  assert.ok(localRoiExpandedCalls.length >= 2, `expected >= 2 expanded local ROI calls, found ${localRoiExpandedCalls.length}`);
  assert.equal(/computeLocalRegionBounds\([\s\S]{0,180}?,\s*(?:240|256),\s*480,\s*0\.5\b/.test(serviceCodeOnly), false);

  const toWorkerBlock = extractFunctionBlock(serviceCodeOnly, 'export function toWorkerDetectorOptions(', 'toWorkerDetectorOptions');
  assert.match(toWorkerBlock, /options\.referencePageArea\s*!==\s*undefined/);
  assert.match(toWorkerBlock, /options\.physicalEdgeMask\s*!==\s*undefined/);

  // 384/320/256 grids support
  assert.match(
    serviceCodeOnly,
    /function\s+normalizeModelGridSize\s*\([^)]*\)[^{]*\{[\s\S]{0,160}?===\s*384\s*\?\s*384\s*:[\s\S]{0,80}?===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/
  );
  const readSquareRoiBlock = extractFunctionBlock(serviceCodeOnly, 'function readSquareModelRoi(', 'readSquareModelRoi');
  assert.match(readSquareRoiBlock, /\bnormalizeModelGridSize\s*\(\s*modelSize\s*\)/);
  assert.equal(/modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(readSquareRoiBlock), false);

  const renderStickerBlock = extractFunctionBlock(serviceCodeOnly, 'function renderNaturalStickerForImage(', 'renderNaturalStickerForImage');
  assert.match(renderStickerBlock, /const\s+gridSize\s*=\s*normalizeModelGridSize\s*\(\s*roi\.modelSize\s*\)/);
  assert.equal(/roi\.modelSize\s*===\s*320\s*\?\s*320\s*:\s*MABM_INPUT_SIZE/.test(renderStickerBlock), false);

  const breakerBlock = extractFunctionBlock(serviceCodeOnly, 'export function tripBubbleSessionCircuitBreaker(', 'tripBubbleSessionCircuitBreaker');
  assertTokensInOrder(
    breakerBlock,
    ['freeArena()', 'freeModel()', 'mainThreadWasm = null', 'setBubbleMagnifierEnabled(false)'],
    'tripBubbleSessionCircuitBreaker'
  );

  // NaturalBubbleStickerEngine must stay a thin geometric coordinator delegating pixel algorithms to WASM.
  const stickerEngineRaw = readHostText('NaturalBubbleStickerEngine.ts');
  const stickerEngineLines = stickerEngineRaw.split(/\r?\n/).length;
  assert.ok(stickerEngineLines < 1150, `NaturalBubbleStickerEngine.ts must stay < 1150 lines, got ${stickerEngineLines}`);
  const stickerEngineSrc = stripCLikeComments(stickerEngineRaw);
  for (const retiredFn of [
    'computeSquaredEuclideanDistance',
    'isolateAndGateBubbleMask256',
    'boxBlurAlphaZeroPad',
    'shaveExternalDarkSpikes',
    'closeInteriorHolesPreservingAA',
    'floodFill4',
    'unpremultiplyInPlace',
  ]) {
    assert.equal(stickerEngineSrc.includes(retiredFn), false, `NaturalBubbleStickerEngine.ts must not contain retired ${retiredFn}`);
  }
  assert.match(stickerEngineSrc, /MAX_WALL_HIT_EXPANSION_HOPS\s*=\s*2\b/);
  assert.match(stickerEngineSrc, /candLongSide\s*>\s*0\.72\s*\*\s*pageMinSide\s*\|\|\s*candArea\s*>\s*0\.28\s*\*\s*pageArea/);
  assert.match(stickerEngineSrc, /if\s*\(\s*nearBubble\s*&&\s*tapPoint\s*\)\s*\{[\s\S]{0,160}?0\.45\s*\+\s*tapPoint\.x\s*\*\s*0\.55/);
  assert.match(stickerEngineSrc, /0\.70\s*\*\s*tapPoint\.x\s*\+\s*0\.30\s*\*\s*bubbleCenterX/);
  assert.match(stickerEngineSrc, /wallMargin\s*=\s*Math\.floor\(\(\s*3\s*\*\s*gridSize\s*\)\s*\/\s*256\s*\+\s*0\.5\)/);
  assert.match(stickerEngineSrc, /dualX\s*\|\|\s*dualY\s*\?\s*1\.52\s*:\s*1\.42/);
  assert.equal(/\?\s*1\.72\s*:\s*1\.60/.test(stickerEngineSrc), false);
  assert.match(stickerEngineSrc, /stage3EffArea\s*=\s*stage3\.area\s*\*\s*scale\s*\*\s*scale[\s\S]{0,120}?stage3Aspect\s*=/);
  assert.match(stickerEngineSrc, /0\.14\s*\*\s*oldSpan/);
  assert.match(stickerEngineSrc, /0\.60\s*\*\s*roiCx\s*\+\s*0\.40\s*\*\s*clamp\(/);

  const renderNaturalBlock = extractFunctionBlock(stickerEngineSrc, 'export function renderNaturalBubbleSticker(', 'renderNaturalBubbleSticker');
  assertTokensInOrder(
    renderNaturalBlock,
    ['wasm.buildMicroUNetInputRgbaV4(', 'wasm.forwardV4('],
    'renderNaturalBubbleSticker v4 inference'
  );
  assertTokensInOrder(
    renderNaturalBlock,
    ['wasm.extractTightBoundsV4(', 'wasm.extractTightBubbleBoundsClipped(', 'wasm.applyGuidedStickerCutoutDualClipped('],
    'renderNaturalBubbleSticker Stage-3/4 delegation'
  );

  const manualCapsuleIdx = stickerEngineSrc.indexOf('function renderManualRoundedCapsuleSticker(');
  assert.ok(manualCapsuleIdx >= 0);
  const manualCapsuleBraceIdx = stickerEngineSrc.indexOf('{', manualCapsuleIdx);
  const manualCapsuleSig = stickerEngineSrc.slice(manualCapsuleIdx, manualCapsuleBraceIdx);
  const manualCapsuleBlock = extractBalancedBlockFrom(stickerEngineSrc, manualCapsuleBraceIdx);
  assert.match(manualCapsuleSig, /\bprobNeckWall\b/);
  assert.ok(
    manualCapsuleBlock.includes('return {') && manualCapsuleBlock.includes('probNeckWall'),
    'renderManualRoundedCapsuleSticker must preserve probNeckWall in its return payload'
  );

  // Hardware/WASM SIMD admission gate in Types + QuickControl + Settings
  const typesCodeOnly = stripCLikeComments(readHostText('BubbleDetectorTypes.ts'));
  assert.match(typesCodeOnly, /MABM_ARCH_V4_ID\s*=\s*4\b/);
  assert.match(typesCodeOnly, /MABM_MAX_INPUT_SIZE\s*=\s*384\b/);
  assert.match(typesCodeOnly, /export\s+function\s+computeArch4MabmParamCounts\s*\(/);
  assert.match(
    typesCodeOnly,
    /0,\s*97,\s*115,\s*109,\s*1,\s*0,\s*0,\s*0,\s*1,\s*5,\s*1,\s*96,\s*0,\s*1,\s*123,\s*3,\s*2,\s*1,\s*0,\s*10,\s*10,\s*1,\s*8,\s*0,\s*65,\s*0,\s*253,\s*15,\s*253,\s*98,\s*11/
  );
  assert.match(typesCodeOnly, /MIN_BUBBLE_DEVICE_MEMORY_GB\s*=\s*2\b/);
  assert.match(typesCodeOnly, /DEFAULT_BUBBLE_SETTINGS[\s\S]{0,160}?enabled:\s*false/);

  const quickControlSrc = stripCLikeComments(readHostText('ReaderBubbleQuickControl.tsx'));
  assert.match(quickControlSrc, /if\s*\(\s*!isBubbleZoomHardwareSupported\s*\(\s*\)\s*\)\s*\{\s*return\s+null;\s*\}/);

  const settingsPanelSrc = stripCLikeComments(readHostText('ReaderBubbleSettings.tsx'));
  assert.ok(
    settingsPanelSrc.includes('isBubbleZoomHardwareSupported()') && settingsPanelSrc.includes('BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE'),
    'ReaderBubbleSettings must check isBubbleZoomHardwareSupported() and show Chinese unsupported notice'
  );
});

test('invariant: §6.9 ReaderBubbleMagnifier & SpinnerImage enforce 1A close, Rev44-P1-2 unfiltered bitmap decoupling, 3B-P1-1 disable cleanup & 4A blank pass-through', () => {
  const applyHost = readAbsText(APPLY_HOST_PATH);
  const magnifierSrc = readHostText('ReaderBubbleMagnifier.tsx');
  const magnifierCodeOnly = stripCLikeComments(magnifierSrc);

  // 1A deterministic close & Rev44-P1-2 invert decoupling
  assert.equal(magnifierSrc.includes('trySwitchToBubbleAt'), false, 'ReaderBubbleMagnifier must remove trySwitchToBubbleAt');
  assert.match(magnifierSrc, /const\s+handleBackdropClick\s*=\s*\(\s*\)\s*=>\s*\{\s*if\s*\(!popup\)\s*return;\s*close\(\);\s*\};/);
  assert.match(magnifierSrc, /dataset\.readerHasInvert\s*===\s*['"]true['"]/);
  assert.match(magnifierSrc, /activeCanvas\.style\.filter\s*=\s*['"]['"]/);
  assert.match(magnifierSrc, /setBubbleMagnifierEnabled\s*\(\s*settings\.enabled\s*\)/);
  assert.match(magnifierSrc, /\blocalReqSeqRef\b/);
  assert.match(magnifierSrc, /putImageData\s*\(/);
  assert.match(magnifierSrc, /activeCanvas\.dataset\.readerBubbleTightRect\s*=[\s\S]{0,200}?activeCanvas\.dataset\.readerBubblePads\s*=/);
  assert.match(magnifierSrc, /export\s+function\s+createHoverToZoomController\b/);
  assert.match(magnifierSrc, /\[data-reader-bubble-backdrop="true"\],\s*\[data-reader-bubble-popup="true"\]/);

  // 3B-P1-1 SpinnerImage ImageBitmap lifecycle & disable broadcast in extracted host patch modules
  const spinnerPatchSrc = [
    readHostText('patches/SpinnerImage.tsx'),
    readHostText('patches/SpinnerImageHostHook.ts'),
    readHostText('patches/ReaderPageHostHook.ts'),
    applyHost,
  ].join('\n');
  assert.match(spinnerPatchSrc, /data-reader-has-invert/);
  assert.match(spinnerPatchSrc, /registerUnfilteredPageSource\s*\(/);
  assert.match(spinnerPatchSrc, /const\s+bubbleEnabled\s*=\s*useReaderSettingsStore\(\s*\(state\)\s*=>\s*Boolean\(\s*state\.bubbleMagnifier\?\.value\?\.enabled\s*\)\s*\)/);
  assert.match(spinnerPatchSrc, /dataBubbleEnabled=\{(?:host\.)?bubbleEnabled\}/);
  assert.match(spinnerPatchSrc, /canUseBubbleMagnifier\s*\(\s*\)\s*&&\s*!bubbleBusForcedOff\s*&&\s*Boolean\(\s*dataBubbleEnabled/);

  const releaseBitmapBlock = extractFunctionBlock(spinnerPatchSrc, 'const releaseUnfilteredBitmap = useCallback(', 'releaseUnfilteredBitmap');
  assert.match(releaseBitmapBlock, /current\.bitmap\.close\s*\(\s*\)/);

  const captureBitmapBlock = extractFunctionBlock(spinnerPatchSrc, 'const captureUnfilteredBitmap = useCallback(', 'captureUnfilteredBitmap');
  assert.match(captureBitmapBlock, /!bubbleEnabled\s*\|\|\s*!bubbleEnabledRef\.current/);
  assert.match(captureBitmapBlock, /!bubbleEnabledRef\.current/);
  assert.match(captureBitmapBlock, /bmp\.close\s*\(\s*\)/);

  const subEnableBlock = extractFunctionBlock(spinnerPatchSrc, 'subscribeBubbleMagnifierEnabled((enabled) => {', 'subscribeBubbleMagnifierEnabled');
  assertTokensInOrder(subEnableBlock, ['if (!enabled)', 'releaseUnfilteredBitmap()'], 'SpinnerImage subscribeBubbleMagnifierEnabled');

  // 3B-P2-1 lazy step guard
  const nextPopupIdx = magnifierCodeOnly.indexOf('const nextPopup = resolveLazyStepPopupState(');
  assert.ok(nextPopupIdx >= 0, 'ReaderBubbleMagnifier must invoke resolveLazyStepPopupState');
  const nextPopupArgs = extractBalancedParensFrom(magnifierCodeOnly, magnifierCodeOnly.indexOf('(', nextPopupIdx));
  assert.ok(nextPopupArgs);
  const afterNextPopup = magnifierCodeOnly.slice(nextPopupIdx + 'const nextPopup = resolveLazyStepPopupState'.length + nextPopupArgs.length, nextPopupIdx + 'const nextPopup = resolveLazyStepPopupState'.length + nextPopupArgs.length + 220);
  assert.match(afterNextPopup, /if\s*\(\s*!nextPopup\s*\)\s*return;\s*clearSingleClickCloseTimer\s*\(\s*\);\s*setStickerZoomOverride\s*\(\s*null\s*\)/);

  // Session-level committedToken visibility & Rev441-P1-3 stepping anchor
  const magnifierComponentIdx = magnifierCodeOnly.indexOf('export const ReaderBubbleMagnifier =');
  assert.ok(magnifierComponentIdx >= 0);
  const magnifierComponentBody = magnifierCodeOnly.slice(magnifierComponentIdx);
  assert.equal(
    /\bexport\s+function\s+(?:isNaturalStickerSessionVisible|resolveStage3RejectionAction|remapLastValidBubbleIndex)\b/.test(magnifierComponentBody),
    false
  );
  assert.match(magnifierComponentBody, /const\s+\[committedToken,\s*setCommittedToken\]\s*=\s*useState<string>\(\s*''\s*\)/);
  assert.match(magnifierComponentBody, /const\s+isStickerSessionCommitted\s*=\s*isNaturalStickerSessionVisible\s*\(/);
  assert.match(magnifierComponentBody, /=\s*resolveStage3RejectionAction\s*\(/);
  assert.match(magnifierComponentBody, /const\s+lastValidBubbleRef\s*=\s*useRef<BubbleCandidate\s*\|\s*null>\(\s*null\s*\)/);
  assert.match(magnifierComponentBody, /=\s*remapLastValidBubbleIndex\s*\(/);
  assert.match(magnifierComponentBody, /=\s*resolveDisplayedNaturalStickerState\s*\(/);
  assert.match(magnifierComponentBody, /bubbleCenterPoint\s*\(/);

  const backdropIdx = magnifierComponentBody.indexOf('data-reader-bubble-backdrop="true"');
  assert.ok(backdropIdx >= 0);
  const backdropSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.indexOf('sx={{', backdropIdx) + 4);
  assert.match(backdropSx, /opacity:\s*isStickerSessionCommitted\s*\?\s*1\s*:\s*0/);
  assert.match(backdropSx, /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/);

  const sourceBoxIdx = magnifierComponentBody.indexOf('data-reader-bubble-source="true"');
  assert.ok(sourceBoxIdx >= 0);
  const sourceBoxSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.indexOf('sx={{', sourceBoxIdx) + 4);
  assert.match(sourceBoxSx, /opacity:\s*isStickerSessionCommitted\s*\?/);

  const capsuleRadiusIdx = magnifierComponentBody.indexOf("borderRadius: '999px'");
  assert.ok(capsuleRadiusIdx >= 0);
  const capsuleSx = extractBalancedBlockFrom(magnifierComponentBody, magnifierComponentBody.lastIndexOf('sx={{', capsuleRadiusIdx) + 4);
  assert.match(capsuleSx, /opacity:\s*isStickerSessionCommitted\s*\?\s*0\.92\s*:\s*0/);
  assert.match(capsuleSx, /pointerEvents:\s*isStickerSessionCommitted\s*\?\s*'auto'\s*:\s*'none'/);

  const rejectionFnBody = extractFunctionBlock(magnifierComponentBody, 'const handleStage3NullRejection =', 'handleStage3NullRejection');
  assert.match(rejectionFnBody, /syncLastValidAnchorToList\s*\(/);
  assert.match(rejectionFnBody, /=\s*resolveStage3RejectionAction\s*\(/);
  assert.equal(rejectionFnBody.includes('clearSingleClickCloseTimer('), false);

  // 4A long-press / right-click blank pass-through & default allowFallback: false
  const openLocalIdx = magnifierComponentBody.indexOf('const openLocalAt = useCallback(');
  assert.ok(openLocalIdx >= 0);
  const openLocalBlock = extractBalancedBlockFrom(
    magnifierComponentBody,
    magnifierComponentBody.indexOf('{', magnifierComponentBody.indexOf('=>', openLocalIdx))
  );
  assert.match(openLocalBlock, /const\s+allowFallback\s*=\s*options\?\.allowFallback\s*===\s*true\s*;/);
  assert.match(openLocalBlock, /bubble\.score\s*<=\s*LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE/);
  assert.equal(/allowFallback\s*:\s*true\b/.test(openLocalBlock), false);

  const toggleCenterBlock = extractFunctionBlock(magnifierComponentBody, 'const toggleAtViewportCenter = useCallback(', 'toggleAtViewportCenter');
  assert.match(toggleCenterBlock, /openLocalAt\([\s\S]{0,80}?allowFallback:\s*true/);
  assert.equal((magnifierComponentBody.match(/allowFallback\s*:\s*true\b/g) || []).length, 1);

  const ctxMenuBlock = extractFunctionBlock(magnifierComponentBody, 'const handleContextMenu =', 'handleContextMenu');
  assert.match(ctxMenuBlock, /probeLocalBubbleCandidateSync\s*\(/);
  const notHitPos = ctxMenuBlock.search(/if\s*\(\s*!hit\s*\)\s*return;/);
  const preventPos = ctxMenuBlock.indexOf('event.preventDefault()');
  assert.ok(notHitPos >= 0 && preventPos > notHitPos);

  const touchEndBlock = extractFunctionBlock(magnifierComponentBody, 'const handleTouchEnd =', 'handleTouchEnd');
  assert.match(touchEndBlock, /suppressBubbleClickFor\(\s*800\s*\)[\s\S]{0,80}?suppressBubbleSwipeFor\(\s*900\s*\)/);

  const swipe = readHostText('ReaderSwipeGesture.ts');
  assert.match(swipe, /export\s+function\s+suppressReaderSwipeFor\s*\(/);
  for (const key of ["'Escape'", "'ArrowLeft'", "'ArrowRight'"]) {
    assert.equal(magnifierSrc.includes(key), true, `ReaderBubbleMagnifier must handle ${key}`);
  }
  assert.match(magnifierSrc, /stopPropagation\s*\(/);
});

test('invariant: §3.7 KomgaHostBridge & shelf pending progress enforce beacon handoff, 3-state reconciliation & anti-rollback headers', () => {
  const bridgeSrc = readHostText('ReaderProgressAndStorageSync.ts');
  assert.match(bridgeSrc, /navigator\.sendBeacon\s*\(/);
  assert.match(bridgeSrc, /\/read-progress\/beacon\?u=/);

  const trySendBeaconIdx = bridgeSrc.indexOf('public trySendProgressBeacon(');
  const flushAllIdx = bridgeSrc.indexOf('public flushAllProgress(', trySendBeaconIdx);
  assert.ok(trySendBeaconIdx >= 0 && flushAllIdx > trySendBeaconIdx);
  const trySendBeaconBody = bridgeSrc.slice(trySendBeaconIdx, flushAllIdx);
  assert.match(trySendBeaconBody, /markLocalPendingProgressBeaconQueued\s*\(/);
  assert.equal(trySendBeaconBody.includes('removeLocalPendingProgress('), false);
  assert.match(trySendBeaconBody, /clearLegacySessionPendingProgress\s*\(/);

  assert.match(bridgeSrc, /beaconQueuedAt:\s*now/);
  assert.match(bridgeSrc, /X-FK115-Progress-Baseline-Updated-At/);
  assert.match(bridgeSrc, /X-FK115-Progress-Client-Updated-At/);
  assert.match(bridgeSrc, /reconcileLocalPendingProgressWithBook\s*\(/);
  assert.match(bridgeSrc, /rp\?\.lastModified\s*\|\|\s*rp\?\.readDate/);

  const beaconHandoffBlock = extractFunctionBlock(bridgeSrc, 'if (this.trySendProgressBeacon(bookId, latest))', 'flushAllProgress beacon handoff');
  assertTokensInOrder(
    beaconHandoffBlock,
    ['superseded.entry.sequence < latest.sequence', 'superseded.controller.abort()', 'this.notifyProgressDrained(write)'],
    'KomgaHostBridge flushAllProgress beacon handoff'
  );

  const initUiSrc = readUiShardText('90-cover-loader-and-init.js');
  assert.match(initUiSrc, /PENDING_BEACON_BADGE_GRACE_MS\s*=\s*1500/);
  assert.match(initUiSrc, /PENDING_SERVER_BASELINE_TOLERANCE_MS\s*=\s*1000/);
  assert.match(initUiSrc, /PENDING_SERVER_NEWER_TOLERANCE_MS\s*=\s*2000/);
  assert.match(initUiSrc, /X-FK115-Progress-Baseline-Updated-At/);
  assert.match(initUiSrc, /X-FK115-Progress-Client-Updated-At/);

  const mergePendingBlock = extractFunctionBlock(initUiSrc, 'function mergePendingBookProgress(', 'mergePendingBookProgress');
  assert.match(mergePendingBlock, /removePendingIfUnchanged\s*\(/);
});

test('invariant: §6.9/§6.11/§2.7 invariants headings, progress.e2e.py zero WebKit skip & apply-host.py per-series settings/i18n wiring', () => {
  const applyHost = readAbsText(APPLY_HOST_PATH);
  const invariantsLedger = readInvariantsLedger();

  assert.match(invariantsLedger, /^###\s+2\.7\s+/m, 'docs/INVARIANTS.md must define §2.7 section heading');

  // Verify §6.9, §6.11 and §6.15 section headings and non-overlapping boundaries exist.
  const section69 = extractMarkdownSection(invariantsLedger, '6.9');
  const section611 = extractMarkdownSection(invariantsLedger, '6.11');
  const section615 = extractMarkdownSection(invariantsLedger, '6.15');
  assert.equal(/\n###\s+/.test(section69), false);
  assert.equal(/\n###\s+/.test(section611), false);
  assert.equal(/\n###\s+/.test(section615), false);
  assert.equal(/^###\s+6\.(?:10|11)\b/m.test(section69), false);
  assert.equal(/^###\s+6\.12\b/m.test(section611), false);

  const progressE2E = readRepoText('web/reader/progress.e2e.py');
  assert.equal(
    progressE2E.includes('SKIP (webkit Linux engine cancels non-beacon PATCH keepalive'),
    false,
    'web/reader/progress.e2e.py must not keep the legacy WebKit pagehide SKIP bypass (Pro-Test-3)'
  );

  // apply-host.py + patches/ per-series bubble settings, click interception & i18n wiring
  const patchDir = path.join(HOST_DIR, 'patches');
  const patchSources = fs.readdirSync(patchDir)
    .filter((f) => /\.(?:ts|tsx)$/.test(f))
    .map((f) => readHostText(path.join('patches', f)))
    .join('\n');
  const applyHostAndPatches = applyHost + '\n' + patchSources;
  assert.match(applyHost, /src\/features\/metadata\/Metadata\.constants\.ts/, 'apply-host.py must patch Metadata.constants.ts for APP_METADATA.bubbleMagnifier');
  const bubbleMetaBlock = extractFunctionBlock(applyHost, 'bubbleMagnifier: {', 'APP_METADATA.bubbleMagnifier');
  assert.match(bubbleMetaBlock, /\bsanitizeBubbleSettings\b/, 'APP_METADATA.bubbleMagnifier must sanitize converted metadata');
  assert.match(applyHost, /src\/features\/reader\/settings\/ReaderSettingsMetadata\.ts/);
  assert.match(applyHost, /bubbleMagnifier:\s*JSON\.stringify\(\s*settings\.bubbleMagnifier/);
  assert.match(applyHost, /consumeBubbleClick/);
  assert.match(applyHostAndPatches, /data-reader-page-image/);
  assert.match(applyHostAndPatches, /bubbleMagnifier:\s*DEFAULT_BUBBLE_SETTINGS/);

  // bubbleMagnifier is per-series only and must never be added to GLOBAL_READER_SETTING_OBJECT.
  const globalRe = /\bGLOBAL_READER_SETTING_OBJECT\b/g;
  let globalMatch;
  while ((globalMatch = globalRe.exec(applyHost)) !== null) {
    const idx = globalMatch.index;
    const prefix = applyHost.slice(Math.max(0, idx - 2500), idx);
    const callIdx = prefix.lastIndexOf('replace_exact(');
    let block;
    if (callIdx >= 0) {
      const start = Math.max(0, idx - 2500) + callIdx;
      let parenDepth = 0;
      let end = Math.min(applyHost.length, idx + 1200);
      let inTripleDouble = false;
      let inTripleSingle = false;
      for (let i = start; i < applyHost.length; i += 1) {
        if (!inTripleSingle && applyHost.startsWith('"""', i)) {
          inTripleDouble = !inTripleDouble;
          i += 2;
          continue;
        }
        if (!inTripleDouble && applyHost.startsWith("'''", i)) {
          inTripleSingle = !inTripleSingle;
          i += 2;
          continue;
        }
        if (inTripleDouble || inTripleSingle) continue;
        const ch = applyHost[i];
        if (ch === '(') parenDepth += 1;
        else if (ch === ')') {
          parenDepth -= 1;
          if (parenDepth === 0) {
            end = i + 1;
            break;
          }
        }
      }
      block = applyHost.slice(start, end);
    } else {
      block = applyHost.slice(Math.max(0, idx - 200), Math.min(applyHost.length, idx + 800));
    }
    assert.equal(
      /\bbubbleMagnifier\b/.test(block),
      false,
      'bubbleMagnifier is per-series only and must not be added to GLOBAL_READER_SETTING_OBJECT'
    );
  }

  assert.match(applyHost, /\.glob\(\s*["']\*\.po["']\s*\)/);
  assert.equal(
    applyHost.includes('("Bubble", "气泡")') && applyHost.includes('("Magnify bubble", "气泡放大")'),
    true
  );
  assert.equal(
    applyHost.includes('("Bubble", "氣泡")') && applyHost.includes('("Magnify bubble", "氣泡放大")'),
    true
  );
  assert.equal(applyHost.includes('translations.get(msgid, msgid)'), true);
});

test('invariant: §6.10/§6.11 Android JNI Application.mk maintains APP_STL := none and C++17 cores forbid STL/JNI/Android headers', () => {
  const appMk = readRepoText('android/app/src/main/jni/Application.mk').replace(/#[^\n]*/g, '');
  assert.match(
    appMk,
    /^\s*APP_STL\s*:=\s*none\s*$/m,
    'android/app/src/main/jni/Application.mk must keep APP_STL := none'
  );
  assert.equal(
    /\bc\+\+_(?:shared|static)\b/.test(appMk),
    false,
    'Application.mk must never introduce c++_shared or c++_static'
  );

  const coreFiles = [
    'spatial_filter_core.h',
    'spatial_filter_core.cpp',
    'color_lut_core.h',
    'color_lut_core.cpp',
    'bubble_detector_core.h',
    'bubble_detector_core.cpp',
    'bubble_micro_unet_core.h',
    'bubble_micro_unet_core.cpp',
  ];
  const forbiddenIncludes = [
    /#\s*include\s*<\s*vector\s*>/,
    /#\s*include\s*<\s*string\s*>/,
    /#\s*include\s*<\s*algorithm\s*>/,
    /#\s*include\s*<\s*jni\.h\s*>/,
    /#\s*include\s*<\s*android\//,
  ];
  for (const name of coreFiles) {
    const codeOnly = stripCLikeComments(readRepoText(path.join('android/app/src/main/jni', name)));
    for (const pattern of forbiddenIncludes) {
      assert.equal(
        pattern.test(codeOnly),
        false,
        `${name} must remain zero-STL & host-compilable (forbidden include ${pattern})`
      );
    }
  }
});

test('invariant: §6.10 MangaAgslColorEffect.kt stays isolated with @RequiresApi(33), pm.a early-exit, and zero layout(color)', () => {
  const src = readRepoText(
    'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/MangaAgslColorEffect.kt'
  );
  const codeOnly = stripCLikeComments(src);

  assert.match(
    codeOnly,
    /@RequiresApi\(\s*(?:Build\.VERSION_CODES\.TIRAMISU|33)\s*\)\s*(?:internal\s+)?object\s+MangaAgslColorEffect\b/,
    'MangaAgslColorEffect.kt must annotate MangaAgslColorEffect with @RequiresApi(Build.VERSION_CODES.TIRAMISU / 33)'
  );

  const shaderAnchor = src.indexOf('const val AGSL_SOURCE');
  assert.ok(shaderAnchor >= 0, 'MangaAgslColorEffect.kt must define AGSL_SOURCE');
  const tripleStart = src.indexOf('"""', shaderAnchor);
  const tripleEnd = src.indexOf('"""', tripleStart + 3);
  assert.ok(tripleStart >= 0 && tripleEnd > tripleStart, 'AGSL_SOURCE must be a triple-quoted string');
  const shaderCode = stripCLikeComments(src.slice(tripleStart + 3, tripleEnd));

  assert.match(
    shaderCode,
    /if\s*\(\s*pm\.a\s*<=\s*1e-4\s*\)/,
    'MangaAgslColorEffect AGSL_SOURCE must enforce transparent early-exit (pm.a <= 1e-4)'
  );
  assert.equal(
    /\blayout\s*\(\s*color\s*\)/.test(shaderCode),
    false,
    'MangaAgslColorEffect AGSL_SOURCE must never use layout(color) on uLevelLut or color uniforms'
  );
  assert.equal(
    /\blayout\s*\(\s*color\s*\)/.test(codeOnly),
    false,
    'MangaAgslColorEffect.kt code must never use layout(color)'
  );
  assert.match(
    shaderCode,
    /uLevelLut\.eval\(\s*float2\([^)]*\*\s*255\.0\s*\+\s*0\.5\s*,\s*0\.5\s*\)\s*\)/,
    'MangaAgslColorEffect must sample 256x1 uLevelLut at exact pixel centers (* 255.0 + 0.5, 0.5)'
  );
});

test('invariant: §6.11 ReaderPageStore.openCachedOnly and BubbleDetectionCoordinator enforce zero-network read-only pixel bounds', () => {
  const storeSrc = readRepoText(
    'android/app/src/main/java/io/github/xjogger/fakekomga115/reader/data/ReaderPageStore.kt'
  );
  const openCachedIdx = storeSrc.indexOf('suspend fun openCachedOnly(');
  assert.ok(openCachedIdx >= 0, 'ReaderPageStore.kt must define openCachedOnly');
  const withCtxIdx = storeSrc.indexOf('withContext(', openCachedIdx);
  assert.ok(withCtxIdx > openCachedIdx, 'openCachedOnly must wrap body in withContext(...)');
  const braceStart = storeSrc.indexOf('{', withCtxIdx);
  const openCachedBody = extractBalancedBlockFrom(storeSrc, braceStart);
  assert.ok(openCachedBody, 'ReaderPageStore.openCachedOnly body must have balanced braces');
  const openCachedCode = stripCLikeComments(openCachedBody);

  for (const forbidden of [/\bdownload/i, /\bfetch/i, /\bapi\./, /\bOkHttpClient\b/, /\bopenFile\s*\(/, /\binFlight\b/]) {
    assert.equal(
      forbidden.test(openCachedCode),
      false,
      `ReaderPageStore.openCachedOnly must remain pure local cache lookup without ${forbidden}`
    );
  }

  const coordCode = stripCLikeComments(
    readRepoText('android/app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt')
  );
  for (const forbidden of [/\bReaderApi\b/, /\bOkHttpClient\b/, /\.open\s*\(/]) {
    assert.equal(
      forbidden.test(coordCode),
      false,
      `BubbleDetectionCoordinator.kt must never reference ${forbidden}; use openCachedOnly / RetainedBitmap`
    );
  }
  assert.match(coordCode, /\bopenCachedOnly\b/, 'BubbleDetectionCoordinator must read cached files via openCachedOnly');
  assert.match(coordCode, /\bRetainedBitmap\b/, 'BubbleDetectionCoordinator must lease display pixels via RetainedBitmap');
});

test('invariant: §6.9 BubbleDetectionService enforces per-image WeakMap generation and never falls back to sync CV on cancel/supersede', () => {
  const service = readHostText('BubbleDetectionService.ts');

  assert.match(
    service,
    /new\s+WeakMap<\s*HTMLImageElement\s*,\s*number\s*>\s*\(\s*\)/,
    'BubbleDetectionService must track per-image generation via WeakMap<HTMLImageElement, number>'
  );
  assert.match(
    service,
    /export\s+class\s+BubbleSupersededError\s+extends\s+Error\b/,
    'BubbleDetectionService must define a dedicated BubbleSupersededError cancellation error class'
  );

  // Every catch block that falls back to main-thread WASM must exit early on BubbleSupersededError / stale.
  const catchRe = /catch\s*\(\s*(\w+)\s*\)\s*\{/g;
  let checkedFallbacks = 0;
  let match;
  while ((match = catchRe.exec(service)) !== null) {
    const block = extractBalancedBlockFrom(service, match.index + match[0].length - 1);
    assert.ok(block, 'catch block in BubbleDetectionService must be balanced');
    const fallbackMatch = /\b(?:detectWithMainThreadWasm|detectLocalSeedRgba)\s*\(/.exec(block);
    if (fallbackMatch) {
      checkedFallbacks += 1;
      const beforeFallback = block.slice(0, fallbackMatch.index);
      const errVar = match[1];
      const guardRe = new RegExp(`if\\s*\\([^\\n]*isSupersededError\\s*\\(\\s*${errVar}\\s*\\)[^\\n]*\\)\\s*return\\b`);
      assert.match(
        beforeFallback,
        guardRe,
        'catch block falling back to main-thread WASM must immediately return on BubbleSupersededError before running sync WASM'
      );
    }
  }
  assert.ok(
    checkedFallbacks >= 2,
    `expected at least 2 worker-to-main-thread fallback catch blocks (band + local), checked ${checkedFallbacks}`
  );
});

test('invariant: §6.7/§6.10/§6.11 filter golden fixture matches export-filter-golden.cjs and INVARIANTS.md documents §6.10 and §6.11', () => {
  const goldenRel = 'tests/fixtures/manga-filter-golden.json';
  assert.equal(repoFileExists(goldenRel), true, 'tests/fixtures/manga-filter-golden.json must exist');
  const golden = JSON.parse(readRepoText(goldenRel));
  assert.equal(golden.schemaVersion, 1, 'manga-filter-golden.json must declare schemaVersion 1');
  assert.equal(
    golden.generator,
    'scripts/export-filter-golden.cjs',
    'manga-filter-golden.json generator must match scripts/export-filter-golden.cjs'
  );
  assert.ok(Object.keys(golden.presets || {}).length > 0, 'manga-filter-golden.json must include presets');
  assert.ok(Array.isArray(golden.levelLutCases) && golden.levelLutCases.length > 0, 'levelLutCases must be non-empty');
  assert.ok(Array.isArray(golden.colorCases) && golden.colorCases.length > 0, 'colorCases must be non-empty');
  assert.ok(Array.isArray(golden.spatialCases) && golden.spatialCases.length > 0, 'spatialCases must be non-empty');

  const nodeMajor = Number(process.versions.node.split('.')[0]);
  const exportArgs = nodeMajor === 22
    ? ['--experimental-strip-types', path.join(REPO_ROOT, 'scripts/export-filter-golden.cjs'), '--check']
    : [path.join(REPO_ROOT, 'scripts/export-filter-golden.cjs'), '--check'];
  const checkOut = execFileSync(
    process.execPath,
    exportArgs,
    { cwd: REPO_ROOT, encoding: 'utf8' }
  );
  assert.match(checkOut, /\bOK:/, 'export-filter-golden.cjs --check must report OK (zero drift)');

  const invariantsDoc = readInvariantsLedger();
  assert.match(invariantsDoc, /^###\s+6\.10\s+/m, 'docs/INVARIANTS.md must define §6.10 section heading');
  assert.match(invariantsDoc, /^###\s+6\.11\s+/m, 'docs/INVARIANTS.md must define §6.11 section heading');
});

test('invariant: §6.12/§6.15 bubble_micro_unet_core.cpp preserves double FP centroid division (forbids ARMv7 __aeabi_ldivmod)', () => {
  const codeOnly = stripCLikeComments(readRepoText('android/app/src/main/jni/bubble_micro_unet_core.cpp'));

  assert.equal(
    codeOnly.includes('static_cast<double>(sumX) / static_cast<double>(areaCore)'),
    true,
    'bubble_micro_unet_core.cpp must compute centroid X via double FP division to avoid ARMv7 __aeabi_ldivmod'
  );
  assert.equal(
    codeOnly.includes('static_cast<double>(sumY) / static_cast<double>(areaCore)'),
    true,
    'bubble_micro_unet_core.cpp must compute centroid Y via double FP division to avoid ARMv7 __aeabi_ldivmod'
  );
  assert.equal(
    /\bsum[XY]\s*\/\s*areaCore\b/.test(codeOnly),
    false,
    'bubble_micro_unet_core.cpp must never perform raw 64-bit integer sumX/areaCore or sumY/areaCore division'
  );
});

test('invariant: web/reader apply-host.py line budget, 4-module bridge split, filter hook gating & single ReaderDiagRegistry', () => {
  const applyHost = readAbsText(APPLY_HOST_PATH);
  const applyHostLines = applyHost.split(/\r?\n/).length;
  assert.ok(
    applyHostLines <= 450,
    `web/reader/apply-host.py must stay <= 450 lines (got ${applyHostLines})`,
  );
  assert.match(applyHost, /--verify-anchors-only/, 'apply-host.py must support --verify-anchors-only dry-run mode');
  assert.equal(
    applyHost.includes('navigateToReaderChapterPreserveSearch(ReactRouter.navigate,'),
    false,
    'apply-host.py must not pass unbound ReactRouter.navigate (detaches `this.navigateFn`)',
  );

  const splitBridgeFiles = [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ];
  for (const name of splitBridgeFiles) {
    const filePath = path.join(HOST_DIR, name);
    assert.equal(fs.existsSync(filePath), true, `web/reader/host/${name} must exist`);
    const lineCount = readHostText(name).split(/\r?\n/).length;
    assert.ok(
      lineCount <= 1350,
      `web/reader/host/${name} must stay <= 1350 lines (got ${lineCount})`,
    );
  }

  // CP-M2-P1 #1: ReaderPageHostHook must gate useReaderImageFilter on (display || shouldLoad).
  const pageHookSrc = readHostText('patches/ReaderPageHostHook.ts');
  assert.match(
    pageHookSrc,
    /enabled:\s*Boolean\(\s*target\s*&&\s*\(\s*display\s*\|\|\s*shouldLoad\s*\)\s*\)/,
    'ReaderPageHostHook.ts must gate useReaderImageFilter with enabled: Boolean(target && (display || shouldLoad))',
  );

  // CP-M2-P1 #2: BubbleCoreWasm, ImageSingleflight & WebGLFilterRenderer must share ReaderDiagRegistry.
  assert.equal(fs.existsSync(path.join(HOST_DIR, 'ReaderDiagRegistry.ts')), true, 'ReaderDiagRegistry.ts must exist');
  assert.equal(fs.existsSync(path.join(HOST_DIR, 'reader-diag.d.ts')), true, 'reader-diag.d.ts must exist');
  for (const name of ['BubbleCoreWasm.ts', 'ImageSingleflight.ts', 'WebGLFilterRenderer.ts']) {
    const src = readHostText(name);
    assert.match(
      src,
      /from\s+['"]\.\/ReaderDiagRegistry\.ts['"]/,
      `${name} must import ensureReaderDiagProviders from ./ReaderDiagRegistry.ts`,
    );
    assert.equal(
      /\bfunction\s+ensureReaderDiagProviders\b/.test(src),
      false,
      `${name} must not duplicate ensureReaderDiagProviders inline`,
    );
  }
});

// ---------------------------------------------------------------------------
// Genuine Runtime Behavioral Invariant Gates (WebAssembly / Transpiled TS)
// ---------------------------------------------------------------------------

test('runtime invariant: §6.9/§6.15 bubble_core.wasm instantiates with zero imports, valid memory/ABI exports, heap balance, and golden IEEE CRC32', () => {
  const wasmBytes = readRepoBytes('web/reader/public/models/bubble_core.wasm');
  const mod = new WebAssembly.Module(wasmBytes);

  // Zero host external imports allowed (fully self-contained standalone C++17 WASM module).
  assert.deepEqual(
    WebAssembly.Module.imports(mod),
    [],
    'bubble_core.wasm must declare zero host WebAssembly imports',
  );

  const exportMap = new Map(WebAssembly.Module.exports(mod).map((e) => [e.name, e.kind]));
  assert.equal(exportMap.get('memory'), 'memory', 'bubble_core.wasm must export linear memory');

  const requiredFnExports = [
    'ma_wasm_abi_version',
    'ma_wasm_malloc',
    'ma_wasm_free',
    'ma_wasm_heap_used_bytes',
    'ma_detect_bubbles_rgba',
    'ma_detect_bubbles_rgba_ex',
    'ma_detect_bubbles_rgba_with_context',
    'ma_detect_local_seed_rgba',
    'ma_detect_local_seed_rgba_ex',
    'ma_unet_model_load',
    'ma_unet_model_free',
    'ma_unet_model_input_size',
    'ma_unet_model_out_channels',
    'ma_unet_model_in_channels',
    'ma_unet_model_arch_id',
    'ma_unet_arena_free',
    'ma_unet_build_input_rgba',
    'ma_unet_build_input_rgba_v4',
    'ma_compute_corner_safe_geodesic_ch4',
    'ma_unet_forward_dual',
    'ma_unet_forward_v4',
    'ma_unet_extract_bounds_clipped',
    'ma_unet_extract_bounds_rect_clipped',
    'ma_stage3_extract_tight_bounds_v4',
    'ma_unet_apply_guided_cutout_dual_clipped',
    'ma_unet_refine_alpha_dual',
    'ma_unet_classic_fallback_mask_clipped',
    'ma_unet_guided_filter_snap',
    'ma_unet_crc32',
  ];
  for (const name of requiredFnExports) {
    assert.equal(exportMap.get(name), 'function', `bubble_core.wasm must export function ${name}`);
  }

  const inst = new WebAssembly.Instance(mod, {});
  const ex = inst.exports;
  assert.ok(ex.memory instanceof WebAssembly.Memory);
  const initialPages = ex.memory.buffer.byteLength / 65536;
  assert.ok(initialPages >= 256, `expected bubble_core.wasm initial memory >= 256 pages (16 MiB), got ${initialPages}`);

  const abiVer = ex.ma_wasm_abi_version();
  assert.ok(abiVer >= 1 && abiVer <= 2, `unexpected bubble_core.wasm ABI version: ${abiVer}`);

  // Heap allocator round-trip & golden IEEE-802.3 CRC32("123456789") == 0xcbf43926.
  assert.equal(ex.ma_wasm_heap_used_bytes(), 0, 'fresh WASM instance heap usage must start at 0');
  const ptr = ex.ma_wasm_malloc(9);
  assert.ok(ptr > 0, 'ma_wasm_malloc(9) must return non-zero pointer');
  assert.ok(ex.ma_wasm_heap_used_bytes() >= 9, 'heap_used_bytes must track allocated block');
  try {
    new Uint8Array(ex.memory.buffer, ptr, 9).set(Buffer.from('123456789', 'ascii'));
    const crc = ex.ma_unet_crc32(ptr, 9) >>> 0;
    assert.equal(crc, 0xcbf43926, `ma_unet_crc32("123456789") mismatch: 0x${crc.toString(16)}`);

    // Invalid model header must fail cleanly without leaking state.
    const loadRc = ex.ma_unet_model_load(ptr, 9);
    assert.notEqual(loadRc, 0, 'ma_unet_model_load must reject invalid header bytes');
    assert.equal(ex.ma_unet_model_arch_id(), 0);
  } finally {
    ex.ma_wasm_free(ptr);
  }
  assert.equal(ex.ma_wasm_heap_used_bytes(), 0, 'heap_used_bytes must return to 0 after ma_wasm_free');
});

test('runtime invariant: §6.7 web/reader/host/ReaderDiagRegistry.ts transpiles and executes idempotently as window.__MA_READER_DIAG__ singleton', () => {
  const tsSource = readHostText('ReaderDiagRegistry.ts');
  const ts = loadTypeScriptAPI();
  let jsCode;
  if (ts) {
    const out = ts.transpileModule(tsSource, {
      fileName: 'ReaderDiagRegistry.ts',
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2020,
        strict: true,
      },
    });
    assert.deepEqual(out.diagnostics || [], [], 'ReaderDiagRegistry.ts must transpile cleanly without diagnostics');
    jsCode = out.outputText;
  } else {
    const nodeModule = require('node:module');
    assert.equal(typeof nodeModule.stripTypeScriptTypes, 'function', 'TypeScript compiler API or Node stripTypeScriptTypes required');
    jsCode = nodeModule
      .stripTypeScriptTypes(tsSource, { mode: 'transform' })
      .replace(/export\s+function\s+ensureReaderDiagProviders\b/, 'exports.ensureReaderDiagProviders = function ensureReaderDiagProviders');
  }

  function loadRegistryInSandbox(winObj) {
    const exportsObj = {};
    const moduleObj = { exports: exportsObj };
    const sandbox = {
      exports: exportsObj,
      module: moduleObj,
      Symbol,
      Set,
      Object,
      Error,
    };
    if (winObj !== undefined) sandbox.window = winObj;
    const ctx = vm.createContext(sandbox);
    vm.runInContext(jsCode, ctx, { filename: 'ReaderDiagRegistry.js' });
    return moduleObj.exports;
  }

  // 1. Safe null return outside browser window scope.
  const headlessMod = loadRegistryInSandbox(undefined);
  assert.equal(headlessMod.ensureReaderDiagProviders(), null);

  // 2. Idempotent singleton installation and multi-provider aggregation in browser window scope.
  const mockWindow = {};
  const mod = loadRegistryInSandbox(mockWindow);
  const p1 = mod.ensureReaderDiagProviders();
  assert.ok(p1, 'ensureReaderDiagProviders must return provider registry when window exists');
  const diagRef = mockWindow.__MA_READER_DIAG__;
  assert.equal(typeof diagRef, 'function', 'window.__MA_READER_DIAG__ must be callable');
  assert.deepEqual({ ...diagRef() }, {
    activeTextures: 0,
    activeFramebuffers: 0,
    unclosedImageBitmaps: 0,
    pinnedBlobUrls: 0,
    cachedBlobUrls: 0,
    wasmMemoryBytes: 0,
  });

  // Register WebGL, Singleflight, and WASM providers + overlapping/throwing pinned collectors.
  p1.activeTextures = () => 3;
  p1.activeFramebuffers = () => 1;
  p1.unclosedImageBitmaps = () => 2;
  p1.cachedBlobUrls = () => 5;
  p1.wasmMemoryBytes = () => 16 * 1024 * 1024;
  p1.pinnedBlobCollectors.add(() => ['blob:a', 'blob:b', '']);
  p1.pinnedBlobCollectors.add(() => ['blob:b', 'blob:c']);
  p1.pinnedBlobCollectors.add(() => { throw new Error('isolated collector fault'); });

  // Calling ensureReaderDiagProviders again must return the exact same singleton without resetting providers.
  const p2 = mod.ensureReaderDiagProviders();
  assert.strictEqual(p2, p1, 'ensureReaderDiagProviders must be idempotent and return identical provider registry');
  assert.strictEqual(mockWindow.__MA_READER_DIAG__, diagRef, 'window.__MA_READER_DIAG__ singleton must not be overwritten');

  const expected = {
    activeTextures: 3,
    activeFramebuffers: 1,
    unclosedImageBitmaps: 2,
    pinnedBlobUrls: 3,
    cachedBlobUrls: 5,
    wasmMemoryBytes: 16 * 1024 * 1024,
  };
  assert.deepEqual({ ...diagRef() }, expected);
  assert.deepEqual({ ...diagRef.snapshot() }, expected);
  assert.equal(diagRef.activeTextures, 3);
  assert.equal(diagRef.activeFramebuffers, 1);
  assert.equal(diagRef.unclosedImageBitmaps, 2);
  assert.equal(diagRef.pinnedBlobUrls, 3);
  assert.equal(diagRef.cachedBlobUrls, 5);
  assert.equal(diagRef.wasmMemoryBytes, 16 * 1024 * 1024);
  assert.deepEqual(
    Object.keys(diagRef).sort(),
    ['activeFramebuffers', 'activeTextures', 'cachedBlobUrls', 'pinnedBlobUrls', 'snapshot', 'unclosedImageBitmaps', 'wasmMemoryBytes'],
  );
  const symDesc = Object.getOwnPropertyDescriptor(diagRef, Symbol.for('mangaalpha.readerDiagProviders'));
  assert.ok(symDesc && symDesc.enumerable === false, 'internal provider registry symbol must remain non-enumerable');
});

test('runtime invariant: web/reader/host/KomgaHostBridge.ts auto-webtoon page sampling helpers exclude covers/tiny/wide pages and trigger at >=2x(2.5) or >=1x(3.5)', () => {
  const bridgeTs = readHostText('KomgaHostBridge.ts');
  const ts = loadTypeScriptAPI();
  assert.ok(ts, 'TypeScript compiler API must be available via ui-bundle.cjs loadTypeScriptAPI()');
  const out = ts.transpileModule(bridgeTs, {
    fileName: 'KomgaHostBridge.ts',
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2020,
      strict: true,
    },
  });
  assert.deepEqual(out.diagnostics || [], [], 'KomgaHostBridge.ts must transpile cleanly without syntax diagnostics');

  const exportsObj = {};
  const moduleObj = { exports: exportsObj };
  const sessionStore = createStorageMock();
  const mockWin = {
    location: { pathname: '/reader/b1', search: '', hash: '', href: 'http://127.0.0.1:25600/reader/b1', origin: 'http://127.0.0.1:25600' },
    history: { state: null, replaceState() {}, back() {} },
    document: { referrer: '', addEventListener() {} },
    sessionStorage: sessionStore,
    addEventListener() {},
    setTimeout: () => 0,
    clearTimeout() {},
  };
  const stubRequire = (spec) => {
    if (spec === './ReaderProgressAndStorageSync.ts') {
      return {
        RawLocalStorage: createStorageMock(),
        ReaderProgressAndStorageSync: class {
          cleanupLegacySeriesMapStorage() {}
          hasUnconfirmedProgress() { return false; }
          flushAllProgress() {}
          async flushAllProgressAndWait() { return false; }
        },
      };
    }
    if (spec === './ReaderPageUrlPolicy.ts') {
      return {
        ReaderPageUrlPolicy: class {
          initLowBandwidth() {}
          clearWarmPage() {}
        },
      };
    }
    if (spec === './KomgaGraphqlShim.ts') {
      return { KomgaGraphqlShim: class {} };
    }
    throw new Error(`unexpected runtime import in KomgaHostBridge.ts: ${spec}`);
  };
  const ctx = vm.createContext({
    exports: exportsObj,
    module: moduleObj,
    require: stubRequire,
    window: mockWin,
    document: mockWin.document,
    sessionStorage: sessionStore,
    URL,
    Map,
    Set,
    Number,
    String,
    Boolean,
    Object,
    Array,
    JSON,
    Date,
    encodeURIComponent,
    setTimeout: mockWin.setTimeout,
    clearTimeout: mockWin.clearTimeout,
  });
  vm.runInContext(out.outputText, ctx, { filename: 'KomgaHostBridge.js' });

  const { shouldRecordAutoWebtoonSample, isAutoWebtoonRatioTriggered } = moduleObj.exports;
  assert.equal(typeof shouldRecordAutoWebtoonSample, 'function');
  assert.equal(typeof isAutoWebtoonRatioTriggered, 'function');

  // Cover page (index 0) with totalPages >= 4 and ratio < 2.2 is skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 1400, totalPages: 20 }), null);
  // Short gallery (<4 pages) allows index 0
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2100, totalPages: 3 }), 2.625);
  // Cover with extreme strip ratio >= 2.2 still counts
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 0, naturalWidth: 800, naturalHeight: 2800, totalPages: 20 }), 3.5);
  // Tiny decoration < 200px wide, wide spread (ratio < 1), negative index, or pageIndex >= 5 are skipped
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 150, naturalHeight: 900, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 1, naturalWidth: 1600, naturalHeight: 1100, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: -1, naturalWidth: 800, naturalHeight: 3200, totalPages: 20 }), null);
  assert.equal(shouldRecordAutoWebtoonSample({ pageIndex: 5, naturalWidth: 800, naturalHeight: 3200, totalPages: 20 }), null);

  // Ratio trigger rules: >= 2 pages with ratio >= 2.5 OR >= 1 page with ratio >= 3.5
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.7]])), false);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.49], [2, 2.8]])), false);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[1, 2.5], [2, 2.6]])), true);
  assert.equal(isAutoWebtoonRatioTriggered(new Map([[3, 3.5]])), true);
});
