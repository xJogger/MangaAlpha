'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const { pathToFileURL } = require('node:url');

const REPO_ROOT = path.resolve(__dirname, '..');
const HOST_DIR = path.join(REPO_ROOT, 'web/reader/host');
const APPLY_HOST_PATH = path.join(REPO_ROOT, 'web/reader/apply-host.py');

const typesPromise = import(pathToFileURL(path.join(HOST_DIR, 'BubbleDetectorTypes.ts')).href);
const geometryPromise = import(pathToFileURL(path.join(HOST_DIR, 'BubbleGeometry.ts')).href);
const loupePromise = import(pathToFileURL(path.join(HOST_DIR, 'FreeLoupeGeometry.ts')).href);

function stripCLikeComments(source) {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
}

test('three-mode magnifier migration keeps 100% backward compatibility with legacy JSON', async () => {
  const {
    DEFAULT_BUBBLE_SETTINGS,
    sanitizeBubbleSettings,
    withMagnifierMode,
    resolveEffectiveMagnifierMode,
  } = await typesPromise;

  // Legacy {enabled: true} without magnifierMode maps automatically to 'bubble'.
  const legacyOn = sanitizeBubbleSettings({ enabled: true, showOutlines: true, zoom: '2' });
  assert.equal(legacyOn.magnifierMode, 'bubble');
  assert.equal(legacyOn.enabled, true);
  assert.equal(legacyOn.showOutlines, true);
  assert.equal(legacyOn.zoom, '2');
  assert.equal(legacyOn.freeLoupeKey, 'KeyZ');
  assert.equal(legacyOn.freeLoupeZoom, 2.2);
  assert.equal(legacyOn.freeLoupeSize, 'medium');

  // Legacy {enabled: false} without magnifierMode maps to 'off'.
  const legacyOff = sanitizeBubbleSettings({ enabled: false });
  assert.equal(legacyOff.magnifierMode, 'off');
  assert.equal(legacyOff.enabled, false);

  // Explicit 'loupe' always forces legacy enabled=false so zero AI/WASM runs.
  const loupe = sanitizeBubbleSettings({
    magnifierMode: 'loupe',
    enabled: true,
    freeLoupeKey: 'x',
    freeLoupeZoom: 3.1,
    freeLoupeSize: 'large',
  });
  assert.equal(loupe.magnifierMode, 'loupe');
  assert.equal(loupe.enabled, false);
  assert.equal(loupe.freeLoupeKey, 'KeyX');
  assert.equal(loupe.freeLoupeZoom, 3.1);
  assert.equal(loupe.freeLoupeSize, 'large');

  // Mode alias `mode: 'loupe'` is accepted cleanly.
  const aliasLoupe = sanitizeBubbleSettings({ mode: 'loupe', freeLoupeZoom: 2.75 });
  assert.equal(aliasLoupe.magnifierMode, 'loupe');
  assert.equal(aliasLoupe.enabled, false);
  assert.equal(aliasLoupe.freeLoupeZoom, 2.75);

  // Explicit 'bubble' with stale enabled=false normalizes enabled=true.
  const explicitBubble = sanitizeBubbleSettings({ magnifierMode: 'bubble', enabled: false });
  assert.equal(explicitBubble.magnifierMode, 'bubble');
  assert.equal(explicitBubble.enabled, true);

  // Mode transitions preserve custom loupe settings.
  const s1 = withMagnifierMode(loupe, 'bubble');
  assert.equal(s1.magnifierMode, 'bubble');
  assert.equal(s1.enabled, true);
  assert.equal(s1.freeLoupeKey, 'KeyX');
  assert.equal(s1.freeLoupeZoom, 3.1);
  assert.equal(s1.freeLoupeSize, 'large');

  const s2 = withMagnifierMode(s1, 'off');
  assert.equal(s2.magnifierMode, 'off');
  assert.equal(s2.enabled, false);
  assert.equal(s2.freeLoupeKey, 'KeyX');

  // Simulate APP_METADATA.bubbleMagnifier.convert with legacy JSON and defaultValue=DEFAULT_BUBBLE_SETTINGS.
  const rawLegacy = JSON.parse('{"enabled":true,"showOutlines":false,"zoom":"auto"}');
  const hasExplicitMode =
    typeof rawLegacy.magnifierMode === 'string' || typeof rawLegacy.mode === 'string';
  assert.equal(hasExplicitMode, false);
  const convertedLegacy = sanitizeBubbleSettings({
    ...DEFAULT_BUBBLE_SETTINGS,
    ...rawLegacy,
    magnifierMode: undefined,
    mode: undefined,
  });
  assert.equal(convertedLegacy.magnifierMode, 'bubble');
  assert.equal(convertedLegacy.enabled, true);

  // No-WASM-SIMD hardware gate: 'loupe' remains 100% active while 'bubble' degrades to 'off'.
  assert.equal(resolveEffectiveMagnifierMode(loupe, false), 'loupe');
  assert.equal(resolveEffectiveMagnifierMode(legacyOn, false), 'off');
  assert.equal(resolveEffectiveMagnifierMode(legacyOn, true), 'bubble');
  assert.equal(resolveEffectiveMagnifierMode(legacyOff, false), 'off');
});

test('free loupe capabilities enforce 1C + E1 + no-WASM-SIMD admission rules', async () => {
  const { resolveFreeLoupeCapabilities, shouldAllowNativeContextMenu } = await loupePromise;

  // 'off': zero listeners, native right-click untouched.
  const offCaps = resolveFreeLoupeCapabilities('off', true);
  assert.deepEqual(offCaps, { hotkey: false, rightDrag: false, touchLongPress: false });
  assert.equal(shouldAllowNativeContextMenu({ shiftKey: false }, offCaps), true);

  // 'loupe' with WASM SIMD: full PC hotkey + right-drag + mobile long-press.
  const loupeCaps = resolveFreeLoupeCapabilities('loupe', true);
  assert.deepEqual(loupeCaps, { hotkey: true, rightDrag: true, touchLongPress: true });
  assert.equal(
    shouldAllowNativeContextMenu({ shiftKey: false }, loupeCaps),
    false,
    'plain right-click must be intercepted by loupe in loupe mode',
  );
  assert.equal(
    shouldAllowNativeContextMenu({ shiftKey: true }, loupeCaps),
    true,
    'Shift+Right-Click rescue hatch must always allow native browser menu',
  );

  // 'loupe' WITHOUT WASM SIMD: still 100% enabled!
  const loupeNoSimd = resolveFreeLoupeCapabilities('loupe', false);
  assert.deepEqual(loupeNoSimd, { hotkey: true, rightDrag: true, touchLongPress: true });

  // Decision E1: 'bubble' with WASM SIMD allows temporary Z hotkey while preserving bubble right-click/long-press.
  const bubbleCaps = resolveFreeLoupeCapabilities('bubble', true);
  assert.deepEqual(bubbleCaps, { hotkey: true, rightDrag: false, touchLongPress: false });
  assert.equal(
    shouldAllowNativeContextMenu({ shiftKey: false }, bubbleCaps),
    true,
    'free loupe must not hijack contextmenu in AI bubble mode',
  );

  // Stale 'bubble' on no-WASM-SIMD browser stays inert until user chooses 'loupe'.
  const bubbleNoSimd = resolveFreeLoupeCapabilities('bubble', false);
  assert.deepEqual(bubbleNoSimd, { hotkey: false, rightDrag: false, touchLongPress: false });
});

test('free loupe zoom clamping and mouse-wheel stepping stay bounded in [1.5, 4.0]', async () => {
  const { clampFreeLoupeZoom } = await typesPromise;
  const { stepFreeLoupeZoom, formatFreeLoupeZoom } = await loupePromise;

  assert.equal(clampFreeLoupeZoom(undefined), 2.2);
  assert.equal(clampFreeLoupeZoom(Number.NaN), 2.2);
  assert.equal(clampFreeLoupeZoom(0.5), 1.5);
  assert.equal(clampFreeLoupeZoom(9.9), 4.0);
  assert.equal(clampFreeLoupeZoom('2.75'), 2.75);

  // Wheel up (negative deltaY) zooms in by 0.25x, wheel down zooms out by 0.25x.
  assert.equal(stepFreeLoupeZoom(2.2, -120), 2.45);
  assert.equal(stepFreeLoupeZoom(2.2, 120), 1.95);
  assert.equal(stepFreeLoupeZoom(2.2, 0), 2.2);
  assert.equal(stepFreeLoupeZoom(3.9, -120), 4.0);
  assert.equal(stepFreeLoupeZoom(4.0, -120), 4.0);
  assert.equal(stepFreeLoupeZoom(1.6, 120), 1.5);
  assert.equal(stepFreeLoupeZoom(1.5, 120), 1.5);

  assert.equal(formatFreeLoupeZoom(2.2), '2.2x');
  assert.equal(formatFreeLoupeZoom(2.0), '2x');
  assert.equal(formatFreeLoupeZoom(2.45), '2.45x');
});

test('free loupe hotkey sanitization, conflict rejection, IME code matching, and input focus guard', async () => {
  const {
    DEFAULT_FREE_LOUPE_KEY,
    sanitizeFreeLoupeKey,
    formatFreeLoupeKeyLabel,
    validateFreeLoupeKeyInput,
    matchesFreeLoupeKey,
  } = await typesPromise;
  const { isEditableKeyboardTarget } = await loupePromise;

  assert.equal(sanitizeFreeLoupeKey(undefined), DEFAULT_FREE_LOUPE_KEY);
  assert.equal(sanitizeFreeLoupeKey('z'), 'KeyZ');
  assert.equal(sanitizeFreeLoupeKey('KeyX'), 'KeyX');
  assert.equal(sanitizeFreeLoupeKey('5'), 'Digit5');
  assert.equal(sanitizeFreeLoupeKey('['), 'BracketLeft');

  // Paging / Escape / WASD / chapter / modifier keys must fall back to KeyZ.
  for (const forbidden of [
    'Escape',
    'ArrowLeft',
    'ArrowRight',
    'ArrowUp',
    'ArrowDown',
    'PageUp',
    'PageDown',
    'Space',
    'KeyA',
    'KeyD',
    'KeyW',
    'KeyS',
    'Comma',
    'Period',
    'Enter',
    'Tab',
    'ShiftLeft',
  ]) {
    assert.equal(sanitizeFreeLoupeKey(forbidden), 'KeyZ', `forbidden key ${forbidden} must sanitize to KeyZ`);
    const v = validateFreeLoupeKeyInput(forbidden, forbidden);
    assert.equal(v.ok, false, `validateFreeLoupeKeyInput must reject ${forbidden}`);
    assert.equal(v.reason, 'forbidden');
  }

  // Reader hotkey conflict rejection (e.g. 'm' toggles menu, 'q' magnifies bubble).
  const conflictM = validateFreeLoupeKeyInput('KeyM', 'm', ['m', 'q', 'c']);
  assert.deepEqual(conflictM, { ok: false, reason: 'conflict' });
  const okX = validateFreeLoupeKeyInput('KeyX', 'x', ['m', 'q', 'c']);
  assert.deepEqual(okX, { ok: true, code: 'KeyX', label: 'X' });

  assert.equal(formatFreeLoupeKeyLabel('KeyZ'), 'Z');
  assert.equal(formatFreeLoupeKeyLabel('Digit3'), '3');
  assert.equal(formatFreeLoupeKeyLabel('BracketLeft'), '[');

  // IME active: event.key is 'Process' while physical code is 'KeyZ'.
  assert.equal(matchesFreeLoupeKey({ code: 'KeyZ', key: 'Process' }, 'KeyZ'), true);
  assert.equal(matchesFreeLoupeKey({ code: 'KeyX', key: 'x' }, 'KeyZ'), false);
  assert.equal(matchesFreeLoupeKey({ code: '', key: 'z' }, 'KeyZ'), true);
  assert.equal(matchesFreeLoupeKey({ code: '', key: 'Z' }, 'KeyZ'), true);

  // Editable target guard prevents stealing Z while typing.
  assert.equal(isEditableKeyboardTarget({ tagName: 'INPUT' }), true);
  assert.equal(isEditableKeyboardTarget({ tagName: 'TEXTAREA' }), true);
  assert.equal(isEditableKeyboardTarget({ tagName: 'SELECT' }), true);
  assert.equal(isEditableKeyboardTarget({ tagName: 'DIV', isContentEditable: true }), true);
  assert.equal(
    isEditableKeyboardTarget({
      tagName: 'SPAN',
      getAttribute: () => null,
      closest: (sel) => (sel.includes('contenteditable') ? {} : null),
    }),
    true,
  );
  assert.equal(isEditableKeyboardTarget({ tagName: 'IMG' }), false);
  assert.equal(isEditableKeyboardTarget({ tagName: 'DIV', isContentEditable: false }), false);
  assert.equal(isEditableKeyboardTarget(null), false);
});

test('free loupe dimensions and placement adapt to desktop, mobile finger avoidance, top-edge flip, and short landscape', async () => {
  const { computeFreeLoupeDimensions, computeFreeLoupePlacement } = await loupePromise;

  // Desktop default size = 320x220.
  const deskDims = computeFreeLoupeDimensions({
    viewportWidth: 1280,
    viewportHeight: 800,
    sizePreset: 'medium',
    isTouch: false,
  });
  assert.deepEqual(deskDims, { width: 320, height: 220 });

  // Desktop centered over cursor and clamped against reservedLeft sidebar and edges.
  const deskCenter = computeFreeLoupePlacement({
    pointerX: 640,
    pointerY: 400,
    lensWidth: deskDims.width,
    lensHeight: deskDims.height,
    viewportWidth: 1280,
    viewportHeight: 800,
    reservedLeft: 260,
    isTouch: false,
  });
  assert.equal(deskCenter.placement, 'centered');
  assert.equal(deskCenter.x, 480);
  assert.equal(deskCenter.y, 290);

  const deskLeftEdge = computeFreeLoupePlacement({
    pointerX: 270,
    pointerY: 20,
    lensWidth: deskDims.width,
    lensHeight: deskDims.height,
    viewportWidth: 1280,
    viewportHeight: 800,
    reservedLeft: 260,
    margin: 10,
    isTouch: false,
  });
  assert.ok(deskLeftEdge.x >= 270, `expected x >= reservedLeft+margin (270), got ${deskLeftEdge.x}`);
  assert.ok(deskLeftEdge.y >= 10, `expected y >= margin (10), got ${deskLeftEdge.y}`);

  // Mobile adaptive dimensions stay strictly inside 360x640 and 390x844 viewports.
  const mobDims = computeFreeLoupeDimensions({
    viewportWidth: 360,
    viewportHeight: 640,
    sizePreset: 'medium',
    isTouch: true,
  });
  assert.ok(mobDims.width <= 340 && mobDims.width >= 200, `unexpected mobile width: ${mobDims.width}`);
  assert.ok(mobDims.height <= 230 && mobDims.height >= 120, `unexpected mobile height: ${mobDims.height}`);

  // Mobile touch in middle of screen -> placed ABOVE finger to avoid occlusion.
  const touchAbove = computeFreeLoupePlacement({
    pointerX: 195,
    pointerY: 500,
    lensWidth: mobDims.width,
    lensHeight: mobDims.height,
    viewportWidth: 390,
    viewportHeight: 844,
    isTouch: true,
  });
  assert.equal(touchAbove.placement, 'above');
  assert.ok(
    touchAbove.y + mobDims.height <= 500 - 70,
    `loupe bottom ${touchAbove.y + mobDims.height} must clear fingertip at y=500`,
  );
  assert.ok(touchAbove.x >= 10 && touchAbove.x + mobDims.width <= 380);

  // Mobile touch near top edge -> smoothly flips BELOW finger and stays in bounds.
  const touchNearTop = computeFreeLoupePlacement({
    pointerX: 60,
    pointerY: 60,
    lensWidth: mobDims.width,
    lensHeight: mobDims.height,
    viewportWidth: 390,
    viewportHeight: 844,
    isTouch: true,
  });
  assert.equal(touchNearTop.placement, 'below');
  assert.ok(touchNearTop.y >= 60 + 70, `near-top loupe y=${touchNearTop.y} must clear finger below`);
  assert.ok(touchNearTop.x >= 10 && touchNearTop.x + mobDims.width <= 380);
  assert.ok(touchNearTop.y + mobDims.height <= 834);

  // Short landscape phone where neither above nor below fits with clearance -> shifts to side.
  const shortLandscape = computeFreeLoupePlacement({
    pointerX: 140,
    pointerY: 160,
    lensWidth: 220,
    lensHeight: 110,
    viewportWidth: 640,
    viewportHeight: 300,
    isTouch: true,
  });
  assert.equal(shortLandscape.placement, 'right');
  assert.ok(shortLandscape.x >= 140 + 50);
  assert.ok(shortLandscape.x + 220 <= 630);
});

test('free loupe draw plan maps object-fit contain pixels accurately and clamps strictly inside image bounds', async () => {
  const { computeImageContentRect, clientToNatural } = await geometryPromise;
  const { computeFreeLoupeDrawPlan } = await loupePromise;

  const img = {
    naturalWidth: 1000,
    naturalHeight: 1500,
    getBoundingClientRect: () => ({ left: 200, top: 0, width: 600, height: 750 }),
  };
  const content = computeImageContentRect(img, () => ({ objectPosition: '50% 50%' }));
  assert.deepEqual(content, { x: 250, y: 0, w: 500, h: 750, scale: 0.5 });

  // Interior point: cursor at (500, 375) -> natural (500, 750) dead-center.
  const nat = clientToNatural(img, 500, 375, content);
  assert.deepEqual(nat, { x: 500, y: 750 });
  const plan = computeFreeLoupeDrawPlan({
    naturalX: nat.x,
    naturalY: nat.y,
    naturalWidth: img.naturalWidth,
    naturalHeight: img.naturalHeight,
    contentScale: content.scale,
    lensWidth: 320,
    lensHeight: 220,
    zoom: 2.0,
    devicePixelRatio: 2,
  });
  assert.ok(plan);
  assert.equal(plan.canvasWidth, 640);
  assert.equal(plan.canvasHeight, 440);
  // natSpanW = 320 / (0.5 * 2.0) = 320, natSpanH = 220 / (0.5 * 2.0) = 220.
  assert.equal(plan.sw, 320);
  assert.equal(plan.sh, 220);
  assert.equal(plan.sx, 340);
  assert.equal(plan.sy, 640);
  assert.equal(plan.dx, 0);
  assert.equal(plan.dy, 0);
  assert.equal(plan.dw, 640);
  assert.equal(plan.dh, 440);

  // Corner edge point (0, 0): source crop MUST stay strictly >= 0 (WebKit safe) and shift into right/bottom half of canvas.
  const cornerPlan = computeFreeLoupeDrawPlan({
    naturalX: 0,
    naturalY: 0,
    naturalWidth: img.naturalWidth,
    naturalHeight: img.naturalHeight,
    contentScale: content.scale,
    lensWidth: 320,
    lensHeight: 220,
    zoom: 2.0,
    devicePixelRatio: 1,
  });
  assert.ok(cornerPlan);
  assert.equal(cornerPlan.sx, 0);
  assert.equal(cornerPlan.sy, 0);
  assert.equal(cornerPlan.sw, 160);
  assert.equal(cornerPlan.sh, 110);
  assert.equal(cornerPlan.dx, 160);
  assert.equal(cornerPlan.dy, 110);
  assert.equal(cornerPlan.dw, 160);
  assert.equal(cornerPlan.dh, 110);
});

test('touch long-press movement tolerance and two-finger pinch cancel predicates behave deterministically', async () => {
  const { shouldCancelTouchLongPress, shouldCancelActiveTouchLoupe } = await loupePromise;

  // Small fingertip tremor (<= 12px) does NOT cancel long-press.
  assert.equal(shouldCancelTouchLongPress(200, 300, 206, 305, 1), false);
  // Normal swipe (> 12px) cancels long-press immediately so page turns stay responsive.
  assert.equal(shouldCancelTouchLongPress(200, 300, 220, 300, 1), true);
  // Second finger landing cancels pending long-press AND cancels active loupe immediately.
  assert.equal(shouldCancelTouchLongPress(200, 300, 200, 300, 2), true);
  assert.equal(shouldCancelActiveTouchLoupe(1), false);
  assert.equal(shouldCancelActiveTouchLoupe(2), true);
  assert.equal(shouldCancelActiveTouchLoupe(3), true);
  assert.equal(shouldCancelActiveTouchLoupe(0), true);
});

test('free loupe modules enforce zero AI, zero WASM, zero refetch, no CSS drop-shadow, and apply-host.py wiring', () => {
  const applyHost = fs.readFileSync(APPLY_HOST_PATH, 'utf8');

  assert.equal(
    applyHost.includes('for name in HOST_MODULES:') && applyHost.includes('shutil.copy2(host_src_dir / name, target_host / name)'),
    true,
    'apply-host.py must copy all HOST_MODULES into src/host/',
  );
  for (const name of ['FreeLoupeGeometry.ts', 'ReaderFreeLoupe.tsx']) {
    assert.equal(
      applyHost.includes(`"${name}"`),
      true,
      `apply-host.py HOST_MODULES must include ${name}`,
    );

    const raw = fs.readFileSync(path.join(HOST_DIR, name), 'utf8');
    const code = stripCLikeComments(raw);

    // Zero AI / zero WASM / zero Worker dependencies.
    for (const forbidden of [
      'BubbleCoreWasm',
      'BubbleModelAssetLoader',
      'BubbleDetectionService',
      'BubbleDetectorWorker',
      'NaturalBubbleStickerEngine',
      'bubble_core.wasm',
      'bubble_micro_unet_v2.mabm',
      'WebAssembly',
      'new Worker(',
    ]) {
      assert.equal(
        code.includes(forbidden),
        false,
        `${name} must stay 100% zero-AI / zero-WASM (found ${forbidden})`,
      );
    }

    // Zero extra network page fetch or CSS drop-shadow.
    for (const forbidden of [
      'fetch(',
      'XMLHttpRequest',
      'requestManager.requestImage',
      'useReaderPageURL',
      'URL.createObjectURL',
      'drop-shadow',
    ]) {
      assert.equal(
        code.includes(forbidden),
        false,
        `${name} must reuse decoded <img> pixels without ${forbidden}`,
      );
    }
  }

  assert.equal(
    applyHost.includes('<ReaderFreeLoupe scrollElementRef={scrollElementRef} />'),
    true,
    'apply-host.py must mount <ReaderFreeLoupe scrollElementRef={scrollElementRef} /> in Reader.tsx',
  );

  // ReaderBubbleQuickControl must remain visible on no-WASM-SIMD browsers so 'loupe' is usable.
  const quickSrc = stripCLikeComments(
    fs.readFileSync(path.join(HOST_DIR, 'ReaderBubbleQuickControl.tsx'), 'utf8'),
  );
  assert.equal(
    quickSrc.includes('data-reader-magnifier-mode="loupe"'),
    true,
    'ReaderBubbleQuickControl must expose the loupe mode button',
  );
  assert.equal(
    quickSrc.includes('data-reader-magnifier-mode="bubble"'),
    true,
    'ReaderBubbleQuickControl must expose the bubble mode button',
  );
  assert.equal(
    quickSrc.includes('data-reader-magnifier-mode="off"'),
    true,
    'ReaderBubbleQuickControl must expose the off mode button',
  );

  // ReaderBubbleSettings must keep loupe controls usable without WASM SIMD and expose E1 hint.
  const settingsSrc = stripCLikeComments(
    fs.readFileSync(path.join(HOST_DIR, 'ReaderBubbleSettings.tsx'), 'utf8'),
  );
  assert.equal(
    settingsSrc.includes('data-reader-bubble-e1-hint="true"'),
    true,
    'ReaderBubbleSettings must display the E1 temporary loupe hint in bubble mode',
  );
  assert.equal(
    settingsSrc.includes('data-reader-loupe-key-button="true"'),
    true,
    'ReaderBubbleSettings must allow customizing the PC free loupe hotkey',
  );
  assert.equal(
    settingsSrc.includes('data-reader-loupe-key-reset="true"'),
    true,
    'ReaderBubbleSettings must provide a one-click reset to default Z key',
  );
});
