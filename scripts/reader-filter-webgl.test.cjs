'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const {
  loadFilterTypes,
  loadRenderer,
  clampIntJs,
  roundClampU8Js,
  buildExtendedB4ZoneAChartJs,
  sampleLumaRgbaJs,
  measureFuriganaValleyModulationJs,
  measureKnifeEdgeJs,
  runWebGLTiledSpatialJs,
} = require('./helpers/reader-filter-test-helpers.cjs');

test('reader filter: GLSL and CPU keep premultiplied convolutions and sharpen overlap', () => {
  const fs = require('node:fs');
  const renderer = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/WebGLFilterRenderer.ts'),
    'utf8',
  );
  assert.match(renderer, /dot\(c, row0\), dot\(c, row1\), dot\(c, row2\)/);
  assert.match(renderer, /samplePremultiplied\s*\(/);
  assert.match(renderer, /unpremultiplyColor\s*\(/);
  assert.match(renderer, /sharpenRadiusPx\s*\+\s*1/);
  assert.match(renderer, /applyCpuDescreen\s*\(/);
  assert.match(renderer, /max\(uSelect\.z \/ 100\.0, 1\.0e-4\)/);
  assert.match(renderer, /\* saturation \* hsv\.y/);
  assert.match(renderer, /image\/webp'?,\s*0\.96/);
  assert.match(renderer, /glInitAttempts/);
});

test('reader filter: visible blob URLs are pinned and the CSS filter is kept until baked', () => {
  const fs = require('node:fs');
  const service = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/ReaderImageFilterService.ts'),
    'utf8',
  );
  assert.match(service, /const pinnedUrls = new Map/);
  assert.match(service, /function pinUrl\s*\(/);
  assert.match(service, /function unpinUrl\s*\(/);
  assert.match(service, /isCachedUrl\(url\)/);
  assert.match(service, /FILTER_BAKE_MAX_RETRIES/);
  assert.match(service, /useReaderFilterViewport/);
  assert.match(service, /measureSafeAreaInsets/);

  const applyHost = fs.readFileSync(path.join(__dirname, '..', 'web/reader/apply-host.py'), 'utf8');
  const pageHook = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/patches/ReaderPageHostHook.ts'),
    'utf8',
  );
  assert.match(applyHost, /filter:\s*(?:host\.)?overrideSrc \? '' : getCustomFilterString/);
  assert.match(pageHook, /shouldBypassBakedFilterForPinchZoom/);
  assert.match(pageHook, /scrollbar\?\.ySize/);
  assert.match(pageHook, /scrollbar\?\.xSize/);
  assert.match(pageHook, /useReaderFilterViewport/);
  assert.match(pageHook, /measureSafeAreaInsets/);
  assert.match(pageHook, /\(priority \?\? 0\) \+ \(display \|\| isPrimaryPage \? 100 : 0\)/);
  assert.match(pageHook, /enabled:\s*Boolean\(\s*target\s*&&\s*\(\s*display\s*\|\|\s*shouldLoad\s*\)\s*\)/);
  assert.match(service, /resolveFilterBakeDebounceMs/);
  assert.match(service, /isReaderFilterViewportEqual/);
  assert.match(service, /pinchZoomed/);
});

test('reader filter: page turns bake with 0ms delay while same-page slider tweaks debounce 75ms', async () => {
  const { resolveFilterBakeDebounceMs, FILTER_BAKE_DEBOUNCE_MS } = await loadFilterTypes();
  assert.equal(FILTER_BAKE_DEBOUNCE_MS, 75);

  // Initial mount / prefetch -> 0ms.
  assert.equal(resolveFilterBakeDebounceMs(null, '/pages/1', 'am:mitchell:0:0:0:45:1.2:4'), 0);
  assert.equal(resolveFilterBakeDebounceMs(undefined, '/pages/1', 'am:mitchell:0:0:0:45:1.2:4'), 0);

  // Page turn (src changes, signature same or different) -> 0ms.
  assert.equal(
    resolveFilterBakeDebounceMs({ src: '/pages/1', signature: 'am:lanczos3:25' }, '/pages/2', 'am:lanczos3:25'),
    0,
  );
  assert.equal(
    resolveFilterBakeDebounceMs({ src: '/pages/1', signature: 'am:lanczos3:25' }, '/pages/2', 'am:lanczos3:40'),
    0,
  );

  // Same page, same signature (e.g. viewport resize after its own debounce) -> 0ms.
  assert.equal(
    resolveFilterBakeDebounceMs({ src: '/pages/1', signature: 'am:lanczos3:25' }, '/pages/1', 'am:lanczos3:25'),
    0,
  );

  // Same page, different signature (dragging a filter slider) -> 75ms.
  assert.equal(
    resolveFilterBakeDebounceMs({ src: '/pages/1', signature: 'am:lanczos3:25' }, '/pages/1', 'am:lanczos3:30'),
    75,
  );
});

test('reader filter: pinchZoomed viewport dedup and high-res original fallback rules', async () => {
  const {
    isPinchZoomedScale,
    isReaderFilterViewportEqual,
    shouldBypassBakedFilterForPinchZoom,
    DEFAULT_MANGA_FILTER,
    MANGA_FILTER_PRESETS,
    sanitizeMangaFilter,
  } = await loadFilterTypes();

  assert.equal(isPinchZoomedScale(1), false);
  assert.equal(isPinchZoomedScale(1.14), false);
  assert.equal(isPinchZoomedScale(1.15), true);
  assert.equal(isPinchZoomedScale(2.5), true);
  assert.equal(isPinchZoomedScale(undefined), false);
  assert.equal(isPinchZoomedScale(NaN), false);

  const baseVp = { width: 390, height: 844, devicePixelRatio: 3, pinchZoomed: false };
  assert.equal(isReaderFilterViewportEqual(undefined, baseVp), false);
  assert.equal(isReaderFilterViewportEqual(baseVp, { ...baseVp }), true);
  assert.equal(isReaderFilterViewportEqual(baseVp, { ...baseVp, width: 391 }), false);
  assert.equal(isReaderFilterViewportEqual(baseVp, { ...baseVp, height: 845 }), false);
  assert.equal(isReaderFilterViewportEqual(baseVp, { ...baseVp, devicePixelRatio: 2 }), false);
  assert.equal(isReaderFilterViewportEqual(baseVp, { ...baseVp, pinchZoomed: true }), false);

  const pure = MANGA_FILTER_PRESETS.pureAntiMoire.filter;
  assert.equal(shouldBypassBakedFilterForPinchZoom(true, pure, 1600, 1170), true);
  assert.equal(shouldBypassBakedFilterForPinchZoom(false, pure, 1600, 1170), false);
  assert.equal(shouldBypassBakedFilterForPinchZoom(true, pure, 1170, 1170), false);
  assert.equal(shouldBypassBakedFilterForPinchZoom(true, pure, 800, 1170), false);
  assert.equal(shouldBypassBakedFilterForPinchZoom(true, DEFAULT_MANGA_FILTER, 1600, 1170), false);

  // Any enabled color-changing stage must keep the baked overrideSrc.
  for (const stage of ['level', 'monochrome', 'colorTone', 'hsv', 'colorSelect']) {
    const withColor = sanitizeMangaFilter({
      ...pure,
      [stage]: { ...pure[stage], enabled: true },
    });
    assert.equal(
      shouldBypassBakedFilterForPinchZoom(true, withColor, 1600, 1170),
      false,
      `enabled ${stage} must not bypass baked image on pinch zoom`,
    );
  }
});

test('reader filter: releaseCanvas zeroes dimensions safely and leaves caller source untouched', async () => {
  const { releaseCanvas, WebGLFilterRendererImpl } = await loadRenderer();
  const { MANGA_FILTER_PRESETS } = await loadFilterTypes();

  releaseCanvas(null);
  releaseCanvas(undefined);
  const fake = { width: 1200, height: 1800 };
  releaseCanvas(fake);
  assert.equal(fake.width, 0);
  assert.equal(fake.height, 0);

  const throwing = {};
  Object.defineProperty(throwing, 'width', {
    set() {
      throw new Error('locked');
    },
  });
  assert.doesNotThrow(() => releaseCanvas(throwing));

  // Verify temporary 2D canvases (prepareSource, progressive stages, output)
  // are released in finally while the external caller source is never touched.
  const createdCanvases = [];
  const originalOffscreen = globalThis.OffscreenCanvas;
  class MockCanvas {
    constructor(width, height) {
      this.width = width;
      this.height = height;
      createdCanvases.push(this);
    }
    getContext(kind) {
      if (kind === 'webgl2') return null;
      return {
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        drawImage() {},
        getImageData: () => ({ data: new Uint8ClampedArray(this.width * this.height * 4) }),
        putImageData() {},
        createImageData: (w, h) => ({ data: new Uint8ClampedArray(w * h * 4) }),
      };
    }
    convertToBlob() {
      return Promise.resolve(new Blob([new Uint8Array([1, 2, 3])], { type: 'image/webp' }));
    }
  }
  globalThis.OffscreenCanvas = MockCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const externalSource = { width: 4000, height: 4000 };
    const result = await renderer.render({
      source: externalSource,
      sourceWidth: 4000,
      sourceHeight: 4000,
      targetWidth: 100,
      targetHeight: 100,
      mangaFilter: MANGA_FILTER_PRESETS.pureAntiMoire.filter,
      customFilter: {},
    });
    assert.equal(result.renderer, 'canvas2d');
    assert.equal(externalSource.width, 4000);
    assert.equal(externalSource.height, 4000);
    assert.ok(createdCanvases.length >= 3, `expected temp canvases created, got ${createdCanvases.length}`);
    for (const canvas of createdCanvases) {
      assert.equal(canvas.width, 0, 'temporary canvas width must be cleared');
      assert.equal(canvas.height, 0, 'temporary canvas height must be cleared');
    }
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }
});

test('reader filter: WebGL2 context loss recovers up to 6 times before permanently falling back', async () => {
  const { WebGLFilterRendererImpl } = await loadRenderer();
  const originalOffscreen = globalThis.OffscreenCanvas;
  const createdContexts = [];
  const createdCanvases = [];

  class MockGLCanvas {
    constructor(width, height) {
      this.width = width;
      this.height = height;
      this.listeners = new Map();
      createdCanvases.push(this);
    }
    addEventListener(type, fn) {
      this.listeners.set(type, fn);
    }
    removeEventListener(type, fn) {
      if (this.listeners.get(type) === fn) this.listeners.delete(type);
    }
    getContext(kind) {
      if (kind !== 'webgl2') return null;
      const ctx = {
        lost: false,
        VERTEX_SHADER: 1,
        FRAGMENT_SHADER: 2,
        COMPILE_STATUS: 3,
        LINK_STATUS: 4,
        ARRAY_BUFFER: 5,
        STATIC_DRAW: 6,
        UNPACK_FLIP_Y_WEBGL: 7,
        UNPACK_PREMULTIPLY_ALPHA_WEBGL: 8,
        BLEND: 9,
        DEPTH_TEST: 10,
        isContextLost() {
          return this.lost;
        },
        getExtension: () => ({}),
        createShader: () => ({}),
        shaderSource() {},
        compileShader() {},
        getShaderParameter: () => true,
        createProgram: () => ({}),
        attachShader() {},
        linkProgram() {},
        deleteShader() {},
        getProgramParameter: () => true,
        createBuffer: () => ({}),
        bindBuffer() {},
        bufferData() {},
        pixelStorei() {},
        disable() {},
      };
      createdContexts.push(ctx);
      return ctx;
    }
  }

  globalThis.OffscreenCanvas = MockGLCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const initial = renderer.ensureGL();
    assert.ok(initial, 'initial WebGL2 context should succeed');
    assert.equal(createdContexts.length, 1);

    // Recover 6 times across simulated mobile background context losses.
    for (let cycle = 1; cycle <= 6; cycle += 1) {
      const prevCanvas = createdCanvases[createdCanvases.length - 1];
      const prevCtx = createdContexts[createdContexts.length - 1];
      if (cycle % 2 === 1) {
        prevCtx.lost = true;
      } else {
        const lostListener = prevCanvas.listeners.get('webglcontextlost');
        assert.equal(typeof lostListener, 'function');
        lostListener({ preventDefault() {} });
      }
      const rebuilt = renderer.ensureGL();
      assert.ok(rebuilt && rebuilt !== prevCtx, `recovery #${cycle} must allocate a fresh WebGL2 context`);
      assert.equal(prevCanvas.width, 0, `old GL canvas #${cycle} must be released`);
      assert.equal(prevCanvas.height, 0, `old GL canvas #${cycle} must be released`);
      assert.equal(prevCanvas.listeners.size, 0, `old GL canvas #${cycle} listeners must be detached`);
    }

    // 7th loss exceeds the 6-recovery ceiling and permanently disables WebGL2.
    const lastCanvas = createdCanvases[createdCanvases.length - 1];
    createdContexts[createdContexts.length - 1].lost = true;
    assert.equal(renderer.ensureGL(), null, '7th context loss must disable WebGL2 permanently');
    assert.equal(lastCanvas.width, 0);
    assert.equal(lastCanvas.height, 0);
    assert.equal(renderer.ensureGL(), null, 'subsequent calls remain on Canvas2D fallback');
    assert.equal(createdContexts.length, 7);
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }
});

test('reader filter: separable 1D applyCpuUnsharpMask matches 2D Gaussian reference and honours AbortSignal', async () => {
  const { applyCpuUnsharpMask } = await loadRenderer();

  function reference2dUsm(source, width, height, amount, radius, threshold) {
    const out = new Uint8ClampedArray(source);
    const count = width * height;
    const luma = new Float32Array(count);
    for (let i = 0; i < count; i += 1) {
      const o = i * 4;
      luma[i] = (0.2126 * out[o] + 0.7152 * out[o + 1] + 0.0722 * out[o + 2]) / 255;
    }
    const sigma = Math.max(0.5, radius);
    const r = Math.min(6, Math.max(1, Math.ceil(sigma * 2)));
    const kernel = [];
    let sumW = 0;
    for (let dy = -r; dy <= r; dy += 1) {
      for (let dx = -r; dx <= r; dx += 1) {
        const w = Math.exp(-(dx * dx + dy * dy) / (2 * sigma * sigma));
        kernel.push(w);
        sumW += w;
      }
    }
    const blurred = new Float32Array(count);
    for (let y = 0; y < height; y += 1) {
      for (let x = 0; x < width; x += 1) {
        let sum = 0;
        let k = 0;
        for (let dy = -r; dy <= r; dy += 1) {
          const sy = Math.min(height - 1, Math.max(0, y + dy));
          for (let dx = -r; dx <= r; dx += 1) {
            const sx = Math.min(width - 1, Math.max(0, x + dx));
            sum += luma[sy * width + sx] * kernel[k++];
          }
        }
        blurred[y * width + x] = sum / sumW;
      }
    }
    const gain = amount / 100;
    const cutoff = threshold / 255;
    for (let i = 0; i < count; i += 1) {
      const delta = luma[i] - blurred[i];
      if (Math.abs(delta) <= cutoff) continue;
      const adj = delta * gain * 255;
      const o = i * 4;
      out[o] = out[o] + adj;
      out[o + 1] = out[o + 1] + adj;
      out[o + 2] = out[o + 2] + adj;
    }
    return out;
  }

  const width = 23;
  const height = 19;
  const seed = new Uint8ClampedArray(width * height * 4);
  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      const i = (y * width + x) * 4;
      seed[i] = ((x * 37 + y * 19) % 256);
      seed[i + 1] = ((x * 13 + y * 53 + ((x + y) % 2) * 120) % 256);
      seed[i + 2] = ((x * 29 + y * 7) % 256);
      seed[i + 3] = 255;
    }
  }

  for (const [amount, radius, threshold] of [
    [45, 1.2, 4],
    [120, 3.0, 2],
    [80, 0.5, 0],
    [150, 2.4, 12],
  ]) {
    const actual = new Uint8ClampedArray(seed);
    const expected = reference2dUsm(seed, width, height, amount, radius, threshold);
    applyCpuUnsharpMask(actual, width, height, amount, radius, threshold, new AbortController().signal);
    for (let i = 0; i < actual.length; i += 1) {
      assert.ok(
        Math.abs(actual[i] - expected[i]) <= 1,
        `USM mismatch (amount=${amount}, radius=${radius}, threshold=${threshold}) at byte ${i}: ${actual[i]} vs ${expected[i]}`,
      );
    }
  }

  const aborted = new AbortController();
  aborted.abort(new DOMException('cancelled', 'AbortError'));
  assert.throws(
    () => applyCpuUnsharpMask(new Uint8ClampedArray(seed), width, height, 60, 1.2, 4, aborted.signal),
    (err) => err && err.name === 'AbortError',
  );
});

test('reader filter: WebGL2 tile plan keeps every tile region <= 2048 across scale 1..8 and sharpenRadius 0..3.0', async () => {
  const { computeWebGLTilePlan } = await loadRenderer();
  const { sanitizeMangaFilter, DEFAULT_MANGA_FILTER } = await loadFilterTypes();

  const TILE_OVERLAP = 16;
  const TILE_LIMIT = 2048;

  const verifyAllTilesWithinLimit = (sourceWidth, sourceHeight, targetWidth, targetHeight, sharpenRadius, descreen = 25) => {
    const filter = sanitizeMangaFilter({
      ...DEFAULT_MANGA_FILTER,
      antiMoire: {
        ...DEFAULT_MANGA_FILTER.antiMoire,
        enabled: true,
        descreen,
        sharpenEnabled: sharpenRadius > 0,
        sharpenAmount: sharpenRadius > 0 ? 45 : 0,
        sharpenRadius: Math.max(0.5, sharpenRadius),
      },
    });
    const plan = computeWebGLTilePlan(sourceWidth, sourceHeight, targetWidth, targetHeight, filter, TILE_LIMIT);
    assert.equal(plan.fitsTileLimit, true, `expected fitsTileLimit=true for ${sourceWidth}x${sourceHeight}->${targetWidth}x${targetHeight} r=${sharpenRadius}`);
    assert.ok(plan.maxCoreWidth >= 16, `maxCoreWidth >= 16 for ${sourceWidth}->${targetWidth}`);
    assert.ok(plan.maxCoreHeight >= 16, `maxCoreHeight >= 16 for ${sourceHeight}->${targetHeight}`);

    let tileCount = 0;
    for (let coreY0 = 0; coreY0 < targetHeight; coreY0 += plan.maxCoreHeight) {
      const coreY1 = Math.min(targetHeight, coreY0 + plan.maxCoreHeight);
      for (let coreX0 = 0; coreX0 < targetWidth; coreX0 += plan.maxCoreWidth) {
        const coreX1 = Math.min(targetWidth, coreX0 + plan.maxCoreWidth);
        tileCount += 1;
        const expandedX0 = Math.max(0, coreX0 - plan.padTargetX);
        const expandedY0 = Math.max(0, coreY0 - plan.padTargetY);
        const expandedX1 = Math.min(targetWidth, coreX1 + plan.padTargetX);
        const expandedY1 = Math.min(targetHeight, coreY1 + plan.padTargetY);
        const expandedWidth = expandedX1 - expandedX0;
        const expandedHeight = expandedY1 - expandedY0;

        const sourceX0 = plan.needsResample
          ? Math.max(0, Math.floor(expandedX0 * plan.scaleX - plan.supportX - TILE_OVERLAP))
          : expandedX0;
        const sourceY0 = plan.needsResample
          ? Math.max(0, Math.floor(expandedY0 * plan.scaleY - plan.supportY - TILE_OVERLAP))
          : expandedY0;
        const sourceX1 = plan.needsResample
          ? Math.min(sourceWidth, Math.ceil(expandedX1 * plan.scaleX + plan.supportX + TILE_OVERLAP))
          : expandedX1;
        const sourceY1 = plan.needsResample
          ? Math.min(sourceHeight, Math.ceil(expandedY1 * plan.scaleY + plan.supportY + TILE_OVERLAP))
          : expandedY1;
        const regionWidth = sourceX1 - sourceX0;
        const regionHeight = sourceY1 - sourceY0;

        const label = `src=${sourceWidth}x${sourceHeight} dst=${targetWidth}x${targetHeight} r=${sharpenRadius} tile=(${coreX0},${coreY0})-(${coreX1},${coreY1})`;
        assert.ok(expandedWidth > 0 && expandedWidth <= TILE_LIMIT, `expandedWidth=${expandedWidth} > ${TILE_LIMIT} (${label})`);
        assert.ok(expandedHeight > 0 && expandedHeight <= TILE_LIMIT, `expandedHeight=${expandedHeight} > ${TILE_LIMIT} (${label})`);
        assert.ok(regionWidth > 0 && regionWidth <= TILE_LIMIT, `regionWidth=${regionWidth} > ${TILE_LIMIT} (${label})`);
        assert.ok(regionHeight > 0 && regionHeight <= TILE_LIMIT, `regionHeight=${regionHeight} > ${TILE_LIMIT} (${label})`);
      }
    }
    assert.ok(tileCount > 0);
  };

  // Exhaustive grid: scale in [1..8.0004] (integer, fractional, and prepareSource 8x boundary) x sharpenRadius in [0..3.0]
  const scales = [1, 1.25, 1.5, 2, 2.5, 3, 3.7, 4, 5, 6, 7.5, 7.99, 8, 8.0004];
  const radii = [0, 0.5, 1.2, 1.4, 2.0, 2.5, 3.0];
  for (const scale of scales) {
    const targetDim = scale === 8.0004 ? 2500 : 800;
    const sourceDim = Math.round(targetDim * scale);
    for (const radius of radii) {
      verifyAllTilesWithinLimit(sourceDim, sourceDim, targetDim, targetDim, radius);
    }
  }

  // Explicit high-downscale manga / long-strip dimensions (including 7.99 and 8.0004 boundary pairs).
  const explicitPairs = [
    [6000, 6000, 800, 800],
    [4800, 4800, 800, 800],
    [8000, 8000, 1000, 1000],
    [6392, 6392, 800, 800],
    [7990, 7990, 1000, 1000],
    [6400, 6400, 800, 800],
    [20001, 20001, 2500, 2500],
    [20001, 100, 2500, 100],
    [6000, 9600, 800, 1280],
    [2400, 4800, 2400, 800],
  ];
  for (const [sw, sh, tw, th] of explicitPairs) {
    for (const radius of [0, 1.2, 3.0]) {
      verifyAllTilesWithinLimit(sw, sh, tw, th, radius);
    }
  }
});

test('reader filter: WebGL2 renderTile renders 6000->800 without exceeding 2048 and frees all GL resources on abort/error', async () => {
  const { WebGLFilterRendererImpl } = await loadRenderer();
  const { sanitizeMangaFilter, DEFAULT_MANGA_FILTER } = await loadFilterTypes();
  const originalOffscreen = globalThis.OffscreenCanvas;

  const createMockEnv = ({ abortOnDrawCall = -1, throwOnDrawCall = -1, controller = null } = {}) => {
    const liveTextures = new Set();
    const liveFramebuffers = new Set();
    let doubleDeletedTextures = 0;
    let doubleDeletedFramebuffers = 0;
    let maxTexDim = 0;
    let drawCalls = 0;
    let nextId = 1;

    class MockCanvas {
      constructor(width, height) {
        this.width = width;
        this.height = height;
      }
      addEventListener() {}
      removeEventListener() {}
      getContext(kind) {
        if (kind === '2d') {
          return {
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            drawImage() {},
            createImageData: (w, h) => ({ data: new Uint8ClampedArray(w * h * 4) }),
            putImageData() {},
            getImageData: () => ({ data: new Uint8ClampedArray(this.width * this.height * 4) }),
          };
        }
        if (kind !== 'webgl2') return null;
        return {
          MAX_TEXTURE_SIZE: 0x0d33,
          VERTEX_SHADER: 1,
          FRAGMENT_SHADER: 2,
          COMPILE_STATUS: 3,
          LINK_STATUS: 4,
          ARRAY_BUFFER: 5,
          STATIC_DRAW: 6,
          UNPACK_FLIP_Y_WEBGL: 7,
          UNPACK_PREMULTIPLY_ALPHA_WEBGL: 8,
          BLEND: 9,
          DEPTH_TEST: 10,
          TEXTURE_2D: 11,
          RGBA8: 12,
          RGBA16F: 13,
          RGBA: 14,
          UNSIGNED_BYTE: 15,
          HALF_FLOAT: 16,
          TEXTURE_MIN_FILTER: 17,
          TEXTURE_MAG_FILTER: 18,
          TEXTURE_WRAP_S: 19,
          TEXTURE_WRAP_T: 20,
          NEAREST: 21,
          CLAMP_TO_EDGE: 22,
          FRAMEBUFFER: 23,
          COLOR_ATTACHMENT0: 24,
          FRAMEBUFFER_COMPLETE: 25,
          TEXTURE0: 26,
          FLOAT: 27,
          TRIANGLE_STRIP: 28,
          isContextLost: () => false,
          getParameter: (p) => (p === 0x0d33 ? 4096 : 0),
          getExtension: () => ({}),
          createShader: () => ({}),
          shaderSource() {},
          compileShader() {},
          getShaderParameter: () => true,
          createProgram: () => ({}),
          attachShader() {},
          linkProgram() {},
          deleteShader() {},
          getProgramParameter: () => true,
          getUniformLocation: () => ({}),
          uniform1f() {},
          uniform1i() {},
          uniform2fv() {},
          uniform3fv() {},
          uniform4fv() {},
          createBuffer: () => ({}),
          bindBuffer() {},
          bufferData() {},
          pixelStorei() {},
          disable() {},
          createTexture: () => {
            const tex = { id: nextId++ };
            liveTextures.add(tex);
            return tex;
          },
          deleteTexture: (tex) => {
            if (!tex) return;
            if (!liveTextures.delete(tex)) doubleDeletedTextures += 1;
          },
          createFramebuffer: () => {
            const fb = { id: nextId++ };
            liveFramebuffers.add(fb);
            return fb;
          },
          deleteFramebuffer: (fb) => {
            if (!fb) return;
            if (!liveFramebuffers.delete(fb)) doubleDeletedFramebuffers += 1;
          },
          bindTexture() {},
          texImage2D(...args) {
            if (args.length === 9) {
              maxTexDim = Math.max(maxTexDim, args[3], args[4]);
            } else if (args.length === 6 && args[5]) {
              maxTexDim = Math.max(maxTexDim, args[5].width || 0, args[5].height || 0);
            }
          },
          texParameteri() {},
          bindFramebuffer() {},
          framebufferTexture2D() {},
          checkFramebufferStatus: () => 25,
          viewport() {},
          useProgram() {},
          activeTexture() {},
          enableVertexAttribArray() {},
          vertexAttribPointer() {},
          drawArrays() {
            drawCalls += 1;
            if (drawCalls === abortOnDrawCall && controller) {
              controller.abort(new DOMException('aborted mid-tile', 'AbortError'));
            }
            if (drawCalls === throwOnDrawCall) {
              throw new Error('simulated GPU draw failure');
            }
          },
          readPixels() {},
        };
      }
      convertToBlob() {
        return Promise.resolve(new Blob([new Uint8Array([1, 2, 3])], { type: 'image/webp' }));
      }
    }

    return {
      MockCanvas,
      stats: () => ({
        liveTextures: liveTextures.size,
        liveFramebuffers: liveFramebuffers.size,
        doubleDeletedTextures,
        doubleDeletedFramebuffers,
        maxTexDim,
        drawCalls,
      }),
    };
  };

  const strongSharpen = sanitizeMangaFilter({
    ...DEFAULT_MANGA_FILTER,
    antiMoire: {
      ...DEFAULT_MANGA_FILTER.antiMoire,
      enabled: true,
      descreen: 25,
      sharpenEnabled: true,
      sharpenAmount: 55,
      sharpenRadius: 3.0,
      sharpenThreshold: 4,
    },
  });

  // 1. Happy path: 6000x6000 -> 800x800 with max sharpenRadius=3.0 succeeds on WebGL2 with zero leaks.
  const okEnv = createMockEnv();
  globalThis.OffscreenCanvas = okEnv.MockCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const res = await renderer.render({
      source: { width: 6000, height: 6000 },
      sourceWidth: 6000,
      sourceHeight: 6000,
      targetWidth: 800,
      targetHeight: 800,
      mangaFilter: strongSharpen,
      customFilter: {},
    });
    assert.equal(res.renderer, 'webgl2');
    const st = okEnv.stats();
    assert.ok(st.maxTexDim > 0 && st.maxTexDim <= 2048, `maxTexDim=${st.maxTexDim} exceeded 2048`);
    assert.equal(st.liveTextures, 0, 'all WebGL textures must be deleted');
    assert.equal(st.liveFramebuffers, 0, 'all WebGL framebuffers must be deleted');
    assert.equal(st.doubleDeletedTextures, 0, 'no texture may be double-deleted');
    assert.equal(st.doubleDeletedFramebuffers, 0, 'no framebuffer may be double-deleted');
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }

  // 2. Abort mid-renderTile (after resampleH pass) frees every live texture & FBO cleanly.
  const abortController = new AbortController();
  const abortEnv = createMockEnv({ abortOnDrawCall: 3, controller: abortController });
  globalThis.OffscreenCanvas = abortEnv.MockCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    await assert.rejects(
      () =>
        renderer.render({
          source: { width: 2000, height: 2000 },
          sourceWidth: 2000,
          sourceHeight: 2000,
          targetWidth: 500,
          targetHeight: 500,
          mangaFilter: strongSharpen,
          customFilter: {},
          signal: abortController.signal,
        }),
      (err) => err && err.name === 'AbortError',
    );
    const st = abortEnv.stats();
    assert.equal(st.liveTextures, 0, 'aborted renderTile leaked WebGL textures');
    assert.equal(st.liveFramebuffers, 0, 'aborted renderTile leaked WebGL framebuffers');
    assert.equal(st.doubleDeletedTextures, 0, 'aborted renderTile double-deleted textures');
    assert.equal(st.doubleDeletedFramebuffers, 0, 'aborted renderTile double-deleted framebuffers');
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }

  // 3. Throw inside drawPass cleans up both previous live target and newly allocated target.
  const throwEnv = createMockEnv({ throwOnDrawCall: 4 });
  globalThis.OffscreenCanvas = throwEnv.MockCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const fallbackRes = await renderer.render({
      source: { width: 2000, height: 2000 },
      sourceWidth: 2000,
      sourceHeight: 2000,
      targetWidth: 500,
      targetHeight: 500,
      mangaFilter: strongSharpen,
      customFilter: {},
    });
    assert.equal(fallbackRes.renderer, 'canvas2d', 'GPU draw failure should fall back to Canvas2D');
    const st = throwEnv.stats();
    assert.equal(st.liveTextures, 0, 'failed drawPass leaked WebGL textures');
    assert.equal(st.liveFramebuffers, 0, 'failed drawPass leaked WebGL framebuffers');
    assert.equal(st.doubleDeletedTextures, 0, 'failed drawPass double-deleted textures');
    assert.equal(st.doubleDeletedFramebuffers, 0, 'failed drawPass double-deleted framebuffers');
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }

  // 4. Extreme downscale (e.g. prepareSource failed so scale >= 57) pre-checks before the
  // tile loop and routes straight to Canvas2D with zero GPU draw calls or tile uploads.
  const { computeWebGLTilePlan } = await loadRenderer();
  const extremePlan = computeWebGLTilePlan(57000, 100, 1000, 100, strongSharpen, 2048);
  assert.equal(extremePlan.fitsTileLimit, false, 'scale=57 with sharpenRadius=3.0 must be rejected before tiling');

  const extremeEnv = createMockEnv();
  let createdTextures = 0;
  let failedPrepare2d = false;
  class ExtremeMockCanvas extends extremeEnv.MockCanvas {
    getContext(kind) {
      if (kind === '2d' && !failedPrepare2d && this.width >= 8000) {
        // Simulate prepareSource 2D canvas allocation failing so WebGL sees raw scale=57.
        failedPrepare2d = true;
        return null;
      }
      const ctx = super.getContext(kind);
      if (kind === 'webgl2' && ctx) {
        const origCreateTex = ctx.createTexture;
        ctx.createTexture = () => {
          createdTextures += 1;
          return origCreateTex();
        };
      }
      return ctx;
    }
  }
  globalThis.OffscreenCanvas = ExtremeMockCanvas;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const res = await renderer.render({
      source: { width: 57000, height: 100 },
      sourceWidth: 57000,
      sourceHeight: 100,
      targetWidth: 1000,
      targetHeight: 100,
      mangaFilter: strongSharpen,
      customFilter: {},
    });
    assert.equal(res.renderer, 'canvas2d', 'extreme scale must fall back cleanly to Canvas2D');
    const st = extremeEnv.stats();
    assert.equal(st.drawCalls, 0, 'extreme scale pre-check must avoid wasting GPU draw calls');
    assert.equal(createdTextures, 0, 'extreme scale pre-check must avoid uploading any GPU tile textures');
    assert.equal(st.liveTextures, 0);
    assert.equal(st.liveFramebuffers, 0);
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }
});

test('reader filter: aborting or clearing cache during decoded.decode() revokes baked blob URL with zero leak', async () => {
  const fs = require('node:fs');
  const { stripTypeScriptTypes } = require('node:module');
  const filterTypes = await loadFilterTypes();

  const rawSource = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/ReaderImageFilterService.ts'),
    'utf8',
  );
  // Strip TS annotations and rewrite imports to injectable test doubles so we execute
  // the real bakeToEntry / createInflightBake / requestFilterBake / clearReaderImageFilterCache code.
  const jsSource = stripTypeScriptTypes(rawSource, { mode: 'strip' })
    .replace(/import\s+[\s\S]*?from\s+['"][^'"]+['"];?/g, '')
    .replace(/export\s+\{[\s\S]*?\}\s+from\s+['"][^'"]+['"];?/g, '')
    .replace(/\bexport\s+(?=(?:async\s+)?function|const|let|var|class)/g, '');

  const factory = new Function(
    'deps',
    `
    const {
      useEffect, useRef, useState,
      requestManager, KomgaHostBridge, useReaderPageURL,
      WebGLFilterRenderer,
      getMangaFilterSignature, hasActiveAdvancedFilter,
      isPinchZoomedScale, isReaderFilterViewportEqual, resolveFilterBakeDebounceMs,
      Image, URL, DOMException, AbortController,
    } = deps;
    ${jsSource}
    return { bakeToEntry, requestFilterBake, clearReaderImageFilterCache, buildFilterCacheKey };
    `,
  );

  const runDecodeCancelScenario = async (mode) => {
    const activeBlobUrls = new Set();
    const revokedBlobUrls = [];
    let blobSeq = 0;
    let resolveDecode;
    let rejectDecode;
    let decodeEnteredResolve;
    const decodeEntered = new Promise((r) => {
      decodeEnteredResolve = r;
    });

    const mockURL = {
      createObjectURL() {
        blobSeq += 1;
        const url = `blob:mock-baked-${mode}-${blobSeq}`;
        activeBlobUrls.add(url);
        return url;
      },
      revokeObjectURL(url) {
        revokedBlobUrls.push(url);
        activeBlobUrls.delete(url);
      },
    };

    class MockImage {
      constructor() {
        this.naturalWidth = 800;
        this.naturalHeight = 1200;
        this.width = 800;
        this.height = 1200;
        this._src = '';
      }
      set src(value) {
        this._src = value;
        if (!value) return;
        queueMicrotask(() => {
          this.onload?.();
        });
      }
      get src() {
        return this._src;
      }
      decode() {
        if (this._src.startsWith('blob:mock-baked-')) {
          decodeEnteredResolve();
          return new Promise((resolve, reject) => {
            resolveDecode = resolve;
            rejectDecode = reject;
          });
        }
        return Promise.resolve();
      }
    }

    const svc = factory({
      useEffect: () => {},
      useRef: (v) => ({ current: v }),
      useState: (v) => [typeof v === 'function' ? v() : v, () => {}],
      requestManager: {
        requestImage: async (src) => ({
          response: Promise.resolve(src),
          abortRequest() {},
          cleanup() {},
        }),
      },
      KomgaHostBridge: { subscribeLowBandwidthInvalidation: () => () => {} },
      useReaderPageURL: (src) => src,
      WebGLFilterRenderer: {
        render: async ({ targetWidth, targetHeight }) => ({
          blob: new Blob([new Uint8Array([9, 8, 7])], { type: 'image/webp' }),
          width: targetWidth,
          height: targetHeight,
          renderer: 'webgl2',
        }),
      },
      ...filterTypes,
      Image: MockImage,
      URL: mockURL,
      DOMException: globalThis.DOMException,
      AbortController: globalThis.AbortController,
    });

    const customFilter = { mangaFilter: filterTypes.MANGA_FILTER_PRESETS.antiMoire.filter };
    const controller = new AbortController();
    const bakePromise = svc.requestFilterBake(
      `key-${mode}`,
      'data:image/png;base64,AA==',
      customFilter,
      800,
      1200,
      10,
      controller.signal,
    );

    // Wait until bakeToEntry has created bakedUrl and suspended inside decoded.decode().
    await decodeEntered;
    assert.equal(activeBlobUrls.size, 1, `${mode}: expected 1 live baked blob URL during decode()`);

    if (mode === 'consumer-abort') {
      controller.abort(new DOMException('page turned during decode', 'AbortError'));
      resolveDecode();
    } else if (mode === 'clear-cache') {
      svc.clearReaderImageFilterCache();
      resolveDecode();
    } else if (mode === 'clear-cache-decode-reject') {
      svc.clearReaderImageFilterCache();
      rejectDecode(new Error('decode failed'));
    }

    await assert.rejects(
      () => bakePromise,
      (err) => err && err.name === 'AbortError',
      `${mode}: cancelled bake must reject with AbortError`,
    );

    // Allow bake.promise finally/cleanup microtasks to drain.
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(activeBlobUrls.size, 0, `${mode}: leaked blob URLs: ${Array.from(activeBlobUrls)}`);
    assert.equal(revokedBlobUrls.length, 1, `${mode}: expected URL.revokeObjectURL called once, got ${revokedBlobUrls.length}`);
  };

  await runDecodeCancelScenario('consumer-abort');
  await runDecodeCancelScenario('clear-cache');
  await runDecodeCancelScenario('clear-cache-decode-reject');

  // Directly invoke bakeToEntry (bypassing createInflightBake's outer fallback) to prove
  // bakeToEntry itself revokes bakedUrl immediately after decoded.decode() when cancelled.
  const runDirectBakeToEntryDecodeCancel = async (rejectDuringDecode) => {
    const activeBlobUrls = new Set();
    const revokedBlobUrls = [];
    let blobSeq = 0;
    let resolveDecode;
    let rejectDecode;
    let decodeEnteredResolve;
    const decodeEntered = new Promise((r) => {
      decodeEnteredResolve = r;
    });

    const mockURL = {
      createObjectURL() {
        blobSeq += 1;
        const url = `blob:mock-direct-${rejectDuringDecode ? 'rej' : 'res'}-${blobSeq}`;
        activeBlobUrls.add(url);
        return url;
      },
      revokeObjectURL(url) {
        revokedBlobUrls.push(url);
        activeBlobUrls.delete(url);
      },
    };

    class MockImage {
      constructor() {
        this.naturalWidth = 800;
        this.naturalHeight = 1200;
        this.width = 800;
        this.height = 1200;
        this._src = '';
      }
      set src(value) {
        this._src = value;
        if (!value) return;
        queueMicrotask(() => {
          this.onload?.();
        });
      }
      get src() {
        return this._src;
      }
      decode() {
        if (this._src.startsWith('blob:mock-direct-')) {
          decodeEnteredResolve();
          return new Promise((resolve, reject) => {
            resolveDecode = resolve;
            rejectDecode = reject;
          });
        }
        return Promise.resolve();
      }
    }

    const svc = factory({
      useEffect: () => {},
      useRef: (v) => ({ current: v }),
      useState: (v) => [typeof v === 'function' ? v() : v, () => {}],
      requestManager: {
        requestImage: async (src) => ({
          response: Promise.resolve(src),
          abortRequest() {},
          cleanup() {},
        }),
      },
      KomgaHostBridge: { subscribeLowBandwidthInvalidation: () => () => {} },
      useReaderPageURL: (src) => src,
      WebGLFilterRenderer: {
        render: async ({ targetWidth, targetHeight }) => ({
          blob: new Blob([new Uint8Array([9, 8, 7])], { type: 'image/webp' }),
          width: targetWidth,
          height: targetHeight,
          renderer: 'webgl2',
        }),
      },
      ...filterTypes,
      Image: MockImage,
      URL: mockURL,
      DOMException: globalThis.DOMException,
      AbortController: globalThis.AbortController,
    });

    const customFilter = { mangaFilter: filterTypes.MANGA_FILTER_PRESETS.antiMoire.filter };
    const bake = {
      key: `direct-${rejectDuringDecode ? 'rej' : 'res'}`,
      controller: new AbortController(),
      consumers: new Set(),
      priority: 10,
      cancelled: false,
    };
    const directPromise = svc.bakeToEntry(bake, 'data:image/png;base64,AA==', customFilter, 800, 1200);

    await decodeEntered;
    assert.equal(activeBlobUrls.size, 1, 'direct bakeToEntry should hold 1 live blob URL while decoding');

    bake.cancelled = true;
    bake.controller.abort(new DOMException('cancelled during decode', 'AbortError'));
    if (rejectDuringDecode) {
      rejectDecode(new Error('decode interrupted'));
    } else {
      resolveDecode();
    }

    await assert.rejects(
      () => directPromise,
      (err) => err && err.name === 'AbortError',
      'bakeToEntry itself must reject with AbortError after decode cancellation',
    );
    assert.equal(activeBlobUrls.size, 0, 'bakeToEntry itself must revoke bakedUrl immediately before throwing');
    assert.equal(revokedBlobUrls.length, 1, 'bakeToEntry itself must invoke URL.revokeObjectURL exactly once');
  };

  await runDirectBakeToEntryDecodeCancel(false);
  await runDirectBakeToEntryDecodeCancel(true);
});

test('reader filter: B4 furigana micro-doublet, knife-edge W_10_90, and anti-halo gate', async () => {
  const { resolveScaleAdaptiveSpatial } = await loadFilterTypes();
  const { runSpatialPipeline } = require('./export-filter-golden.cjs');

  const srcW = 1200;
  const srcH = 1200;
  const chart = buildExtendedB4ZoneAChartJs(srcW, srcH);
  const presets = [
    { name: 'crisp_bw', descreen: 25, usm: 40, radius: 1.15, threshold: 4, isBalanced: false },
    { name: 'balanced', descreen: 20, usm: 30, radius: 1.1, threshold: 4, isBalanced: true },
  ];
  const ratios = [1.0, 0.88, 0.72, 0.52];

  for (const preset of presets) {
    const antiMoire = {
      enabled: true,
      interpolation: 'mitchell',
      descreen: preset.descreen,
      scaleAdaptive: true,
      dotKeep: false,
      sharpenEnabled: true,
      sharpenAmount: preset.usm,
      sharpenRadius: preset.radius,
      sharpenThreshold: preset.threshold,
    };
    for (const r of ratios) {
      const dstW = Math.round(srcW * r);
      const dstH = Math.round(srcH * r);
      const out = runSpatialPipeline(chart.rgba, srcW, srcH, dstW, dstH, antiMoire, resolveScaleAdaptiveSpatial);
      const scaleX = dstW / srcW;
      const scaleY = dstH / srcH;

      let checked = 0;
      for (const sp of chart.doublets) {
        if ((sp.strokeW + sp.gap) * r < 2.5) continue;
        const mod = measureFuriganaValleyModulationJs(out, dstW, dstH, sp, scaleX, scaleY);
        checked += 1;
        const minReq = r >= 0.85 ? 0.85 : 0.45;
        assert.ok(
          mod >= minReq,
          `[${preset.name} r=${r} ${sp.name}] ValleyModulation=${mod.toFixed(4)} < ${minReq}`,
        );
      }
      assert.ok(checked > 0);

      for (const ed of chart.edges) {
        const em = measureKnifeEdgeJs(out, dstW, dstH, ed, scaleX, scaleY);
        if (ed.lo === 0 && ed.hi === 255) {
          assert.equal(em.overshoot, 0, `[${preset.name} r=${r} ${ed.name}] 0->255 overshoot=${em.overshoot}`);
          assert.equal(em.undershoot, 0, `[${preset.name} r=${r} ${ed.name}] 0->255 undershoot=${em.undershoot}`);
        } else {
          const maxW = r >= 0.85 ? 1.35 : 1.65;
          assert.ok(em.w1090 <= maxW, `[${preset.name} r=${r} ${ed.name}] W_10_90=${em.w1090.toFixed(3)} > ${maxW}`);
          assert.ok(
            em.outerOvershoot <= 6.0 && em.outerUndershoot <= 6.0,
            `[${preset.name} r=${r} ${ed.name}] outerHalo=(+${em.outerOvershoot.toFixed(2)}/-${em.outerUndershoot.toFixed(2)}) > 6.0`,
          );
          const peakLim = r >= 0.85 ? 6.0 : preset.isBalanced ? 9.5 : 12.0;
          assert.ok(
            em.overshoot <= peakLim && em.undershoot <= peakLim,
            `[${preset.name} r=${r} ${ed.name}] peak1px=(+${em.overshoot.toFixed(2)}/-${em.undershoot.toFixed(2)}) > ${peakLim}`,
          );
        }
      }
    }
  }
});

test('reader filter: 800x3600 webtoon tiled seam (maxTextureSize=1536 vs untiled) <= 1 LSB', async () => {
  const { resolveScaleAdaptiveSpatial, sanitizeMangaFilter } = await loadFilterTypes();
  const { computeWebGLTilePlan } = await loadRenderer();
  const goldenMod = require('./export-filter-golden.cjs');

  const srcW = 800;
  const srcH = 3600;
  const dstW = 400;
  const dstH = 1800;
  const src = new Uint8Array(srcW * srcH * 4);
  for (let y = 0; y < srcH; y += 1) {
    let phase = (y + 100) % 400;
    if (phase > 200) phase = 400 - phase;
    const gy = 32 + (180 * phase) / 200;
    for (let x = 0; x < srcW; x += 1) {
      const gx = (35 * x) / (srcW - 1);
      const v = roundClampU8Js(gy + gx);
      const off = (y * srcW + x) * 4;
      src[off] = v;
      src[off + 1] = v;
      src[off + 2] = v;
      src[off + 3] = 255;
    }
  }
  const drawLine = (xStart, slope, thickness) => {
    const span = 430;
    for (let y = 0; y < srcH; y += 1) {
      const fx = xStart + y * slope;
      let m = (fx - 340) % span;
      if (m < 0) m += span;
      const ix = Math.round(340 + m);
      for (let dt = 0; dt < thickness; dt += 1) {
        const px = ix + dt;
        if (px >= 340 && px < 780) {
          const off = (y * srcW + px) * 4;
          src[off] = 10;
          src[off + 1] = 10;
          src[off + 2] = 10;
          src[off + 3] = 255;
        }
      }
    }
  };
  const rad = Math.PI / 180;
  drawLine(360, Math.tan(30 * rad), 1);
  drawLine(450, Math.tan(45 * rad), 2);
  drawLine(560, Math.tan(60 * rad), 3);
  drawLine(680, -Math.tan(45 * rad), 2);

  const mangaFilter = sanitizeMangaFilter({
    antiMoire: {
      enabled: true,
      interpolation: 'mitchell',
      descreen: 25,
      scaleAdaptive: true,
      dotKeep: false,
      sharpenEnabled: true,
      sharpenAmount: 40,
      sharpenRadius: 1.15,
      sharpenThreshold: 4,
    },
  });

  const untiled = goldenMod.runSpatialPipeline(
    src,
    srcW,
    srcH,
    dstW,
    dstH,
    mangaFilter.antiMoire,
    resolveScaleAdaptiveSpatial,
  );
  const tiledRes = runWebGLTiledSpatialJs(src, srcW, srcH, dstW, dstH, mangaFilter, 1536, {
    computeWebGLTilePlan,
    resolveScaleAdaptiveSpatial,
    descreenRgbaBySigma: goldenMod.descreenRgbaBySigma,
    usmSharpenRgba: goldenMod.usmSharpenRgba,
    evalAxisWeight: goldenMod.evalAxisWeight,
    computeAxisRadius: goldenMod.computeAxisRadius,
  });
  assert.ok(tiledRes.tileCount >= 3, `expected >= 3 vertical tiles at maxTextureSize=1536, got ${tiledRes.tileCount}`);

  const seams = [];
  for (let sy = tiledRes.plan.maxCoreHeight; sy < dstH; sy += tiledRes.plan.maxCoreHeight) {
    seams.push(sy);
  }
  assert.ok(seams.length >= 2, `expected >= 2 internal seams, got ${seams.join(',')}`);

  const rowMean = (buf, y) => {
    let sum = 0;
    for (let x = 20; x < 140; x += 1) sum += sampleLumaRgbaJs(buf, dstW, x, y);
    return sum / 120;
  };

  let maxSeamDiff = 0;
  for (const sy of seams) {
    for (let y = Math.max(0, sy - 2); y <= Math.min(dstH - 1, sy + 1); y += 1) {
      for (let x = 0; x < dstW; x += 1) {
        const off = (y * dstW + x) * 4;
        for (let c = 0; c < 4; c += 1) {
          const d = Math.abs(tiledRes.output[off + c] - untiled[off + c]);
          if (d > maxSeamDiff) maxSeamDiff = d;
        }
      }
    }
    const seamGrad = Math.abs(rowMean(tiledRes.output, sy) - rowMean(tiledRes.output, sy - 1));
    const adj = [];
    for (let dy = -8; dy <= 7; dy += 1) {
      if (dy === -1) continue;
      if (sy + dy >= 0 && sy + dy + 1 < dstH) {
        adj.push(Math.abs(rowMean(tiledRes.output, sy + dy + 1) - rowMean(tiledRes.output, sy + dy)));
      }
    }
    adj.sort((a, b) => a - b);
    const med = adj[Math.floor(adj.length / 2)];
    const ratio = med > 1e-6 ? seamGrad / med : 1.0;
    assert.ok(
      ratio >= 0.95 && ratio <= 1.05,
      `Webtoon seam y=${sy} gradient 1st-diff ratio=${ratio.toFixed(4)} outside [0.95, 1.05]`,
    );
  }
  assert.ok(maxSeamDiff <= 1, `Webtoon 800x3600 maxSeamAbsDiff=${maxSeamDiff} > 1 LSB`);
});

test('reader filter: 200 deterministic odd-prime / extreme-aspect geometry parity (seed 0x4D415031)', async () => {
  const { resolveScaleAdaptiveSpatial, sanitizeMangaFilter } = await loadFilterTypes();
  const { computeWebGLTilePlan } = await loadRenderer();
  const goldenMod = require('./export-filter-golden.cjs');

  const kernels = ['lanczos3', 'spline36', 'mitchell', 'bicubic', 'bilinear', 'area'];
  const primes = [
    7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53, 59, 61, 67, 71, 73, 79, 83,
    89, 97, 101, 103, 107, 109, 113, 127, 131, 137, 139, 149, 151, 157, 163, 167,
    173, 179, 181, 191, 193, 197, 199, 211, 223, 227, 229, 233, 239, 241,
  ];
  const descreenChoices = [0, 20, 25, 40];
  const usmChoices = [0, 30, 40];

  const cases = [
    { srcW: 19, srcH: 1023, dstW: 13, dstH: 697, kernel: 'mitchell', descreen: 25, usm: 40, seed: 1 },
    { srcW: 777, srcH: 31, dstW: 419, dstH: 17, kernel: 'lanczos3', descreen: 20, usm: 30, seed: 2 },
    { srcW: 1403, srcH: 1871, dstW: 659, dstH: 879, kernel: 'mitchell', descreen: 25, usm: 40, seed: 3 },
    { srcW: 61, srcH: 2053, dstW: 37, dstH: 1249, kernel: 'spline36', descreen: 25, usm: 35, seed: 4 },
  ];

  let state = 0x4d415031 >>> 0;
  const nextU32 = () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return state;
  };
  for (let i = 4; i < 200; i += 1) {
    let sw = primes[nextU32() % primes.length];
    let sh = primes[nextU32() % primes.length];
    if (i % 9 === 0) {
      sw = primes[nextU32() % 8];
      sh = 251 + (nextU32() % 250);
      if (sh % 2 === 0) sh += 1;
    } else if (i % 9 === 4) {
      sw = 251 + (nextU32() % 250);
      if (sw % 2 === 0) sw += 1;
      sh = primes[nextU32() % 8];
    }
    const bucket = i % 10;
    let r = 1.0;
    if (bucket === 0) r = 0.11 + (nextU32() % 50) / 1000;
    else if (bucket <= 3) r = 0.25 + (nextU32() % 350) / 1000;
    else if (bucket <= 6) r = 0.6 + (nextU32() % 350) / 1000;
    else r = 0.95 + (nextU32() % 1551) / 1000;
    let dw = Math.max(2, Math.round(sw * r));
    let dh = Math.max(2, Math.round(sh * r));
    if (dw * dh > 350000) {
      dw = Math.max(2, Math.round(sw * 0.73));
      dh = Math.max(2, Math.round(sh * 0.73));
    }
    cases.push({
      srcW: sw,
      srcH: sh,
      dstW: dw,
      dstH: dh,
      kernel: kernels[nextU32() % kernels.length],
      descreen: descreenChoices[nextU32() % 4],
      usm: usmChoices[nextU32() % 3],
      seed: i + 1,
    });
  }
  assert.equal(cases.length, 200);

  const buildSrc = (w, h, seed) => {
    const buf = new Uint8Array(w * h * 4);
    const denX = Math.max(1, w - 1);
    const denY = Math.max(1, h - 1);
    for (let y = 0; y < h; y += 1) {
      const fy = y / denY;
      for (let x = 0; x < w; x += 1) {
        const fx = x / denX;
        const phase = (x * 37 + y * 91 + seed * 131) & 0xff;
        let r = roundClampU8Js(30 + 180 * fx + 30 * Math.sin((x + y + seed) * 0.35));
        let g = roundClampU8Js(25 + 190 * fy + 25 * Math.cos((x * 2 - y + seed) * 0.27));
        let b = roundClampU8Js(40 + 140 * 0.5 * (fx + fy) + (phase % 32));
        if ((x + y + seed) % 17 === 0) {
          r = 18;
          g = 22;
          b = 26;
        }
        const off = (y * w + x) * 4;
        buf[off] = r;
        buf[off + 1] = g;
        buf[off + 2] = b;
        buf[off + 3] = 255;
      }
    }
    return buf;
  };

  let tiledVerified = 0;
  let maxTiledDiff = 0;
  for (let i = 0; i < cases.length; i += 1) {
    const tc = cases[i];
    const mangaFilter = sanitizeMangaFilter({
      antiMoire: {
        enabled: true,
        interpolation: tc.kernel,
        descreen: tc.descreen,
        scaleAdaptive: true,
        dotKeep: false,
        sharpenEnabled: tc.usm > 0,
        sharpenAmount: tc.usm,
        sharpenRadius: 1.15,
        sharpenThreshold: 0,
      },
    });
    const plan = computeWebGLTilePlan(tc.srcW, tc.srcH, tc.dstW, tc.dstH, mangaFilter, 2048);
    assert.ok(plan.maxCoreWidth >= 16 && plan.maxCoreHeight >= 16, `case ${i} invalid tile plan`);
    assert.ok(Number.isFinite(plan.scaleX) && Number.isFinite(plan.scaleY), `case ${i} NaN scale`);

    const src = buildSrc(tc.srcW, tc.srcH, tc.seed);
    const out = goldenMod.runSpatialPipeline(
      src,
      tc.srcW,
      tc.srcH,
      tc.dstW,
      tc.dstH,
      mangaFilter.antiMoire,
      resolveScaleAdaptiveSpatial,
    );
    assert.equal(out.length, tc.dstW * tc.dstH * 4, `case ${i} output length`);
    for (let j = 0; j < out.length; j += 4) {
      assert.equal(out[j + 3], 255, `case ${i} opaque alpha drift`);
    }

    // Cross-check tiled WebGL pipeline vs untiled on all 4 extreme-aspect cases plus every 25th case.
    if (i < 4 || i % 25 === 0) {
      const tileCap = Math.max(256, Math.min(1024, Math.max(tc.srcW, tc.srcH, tc.dstW, tc.dstH) - 1));
      const smallPlan = computeWebGLTilePlan(tc.srcW, tc.srcH, tc.dstW, tc.dstH, mangaFilter, tileCap);
      if (smallPlan.fitsTileLimit) {
        const tiled = runWebGLTiledSpatialJs(src, tc.srcW, tc.srcH, tc.dstW, tc.dstH, mangaFilter, tileCap, {
          computeWebGLTilePlan,
          resolveScaleAdaptiveSpatial,
          descreenRgbaBySigma: goldenMod.descreenRgbaBySigma,
          usmSharpenRgba: goldenMod.usmSharpenRgba,
          evalAxisWeight: goldenMod.evalAxisWeight,
          computeAxisRadius: goldenMod.computeAxisRadius,
        });
        for (let j = 0; j < out.length; j += 1) {
          const d = Math.abs(tiled.output[j] - out[j]);
          if (d > maxTiledDiff) maxTiledDiff = d;
          assert.ok(d <= 1, `case ${i} (${tc.srcW}x${tc.srcH}->${tc.dstW}x${tc.dstH}) tiled diff=${d} > 1`);
        }
        tiledVerified += 1;
      }
    }
  }
  assert.ok(tiledVerified >= 6, `expected >= 6 tiled odd-prime parity checks, got ${tiledVerified}`);
  assert.ok(maxTiledDiff <= 1, `maxTiledDiff=${maxTiledDiff} > 1`);
});
