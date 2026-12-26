'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const FILTER_TYPES = pathToFileURL(
  path.join(__dirname, '..', 'web/reader/host/ReaderFilterTypes.ts')
).href;

function loadFilterTypes() {
  return import(FILTER_TYPES);
}

const LEVEL_LIMITS = { enabled: true, black: 0, white: 100, center: 50, minimum: 0, maximum: 100 };

test('reader filter: Level bias and channel formula follow NeeView', async () => {
  const { computeLevelBias, evaluateLevelChannel, computeLevelCurveLUT } = await loadFilterTypes();

  assert.ok(Math.abs(computeLevelBias(0.5, 0.5) - 0.5) < 1e-12);
  assert.ok(Math.abs(computeLevelBias(0.5, 0) - 0) < 1e-12);
  assert.ok(Math.abs(computeLevelBias(0.5, 1) - 1) < 1e-12);

  for (const center of [0.05, 0.25, 0.5, 0.75, 0.95]) {
    let previous = -1;
    for (let step = 0; step <= 100; step += 1) {
      const value = computeLevelBias(center, step / 100);
      assert.ok(value >= previous - 1e-9, `bias must be monotonic for center=${center}`);
      assert.ok(value >= 0 && value <= 1 + 1e-9);
      previous = value;
    }
  }

  assert.ok(Math.abs(evaluateLevelChannel(0, LEVEL_LIMITS) - 0) < 1e-9);
  assert.ok(Math.abs(evaluateLevelChannel(1, LEVEL_LIMITS) - 1) < 1e-9);
  assert.ok(Math.abs(evaluateLevelChannel(0.5, LEVEL_LIMITS) - 0.5) < 1e-9);

  const clipped = { ...LEVEL_LIMITS, black: 20, white: 80 };
  assert.ok(Math.abs(evaluateLevelChannel(0.2, clipped) - 0) < 1e-9);
  assert.ok(Math.abs(evaluateLevelChannel(0.8, clipped) - 1) < 1e-9);

  const ranged = { ...LEVEL_LIMITS, minimum: 10, maximum: 90 };
  assert.ok(Math.abs(evaluateLevelChannel(0, ranged) - 0.1) < 1e-9);
  assert.ok(Math.abs(evaluateLevelChannel(1, ranged) - 0.9) < 1e-9);

  const lut = computeLevelCurveLUT(LEVEL_LIMITS, 65);
  assert.equal(lut.length, 65);
  assert.ok(Math.abs(lut[0] - 0) < 1e-9);
  assert.ok(Math.abs(lut[lut.length - 1] - 1) < 1e-9);
  for (let index = 1; index < lut.length; index += 1) {
    assert.ok(lut[index] >= lut[index - 1] - 1e-9, 'identity level LUT must be monotonic');
  }
});

test('reader filter: sanitizeMangaFilter clamps ranges and enforces level ordering', async () => {
  const { sanitizeMangaFilter, DEFAULT_MANGA_FILTER, MANGA_FILTER_LIMITS } = await loadFilterTypes();

  assert.deepEqual(sanitizeMangaFilter(undefined), DEFAULT_MANGA_FILTER);
  assert.deepEqual(sanitizeMangaFilter({}), DEFAULT_MANGA_FILTER);

  const sanitized = sanitizeMangaFilter({
    antiMoire: {
      enabled: 'yes',
      interpolation: 'nearest',
      descreen: 999,
      dotKeep: 1,
      sharpenEnabled: null,
      sharpenAmount: -50,
      sharpenRadius: 99,
      sharpenThreshold: 999,
    },
    level: {
      enabled: true,
      black: 100,
      white: 0,
      center: -20,
      minimum: 95,
      maximum: 0,
    },
    monochrome: { enabled: true, intensity: 999, tintColor: 'red' },
    colorTone: { enabled: true, darkColor: '#GGGGGG', lightColor: '#ABCDEF', toneAmount: -5, desaturation: 500 },
    hsv: { enabled: true, hue: -999, saturation: 999, value: -999 },
    colorSelect: { enabled: true, hue: 999, range: -5, curve: 0 },
  });

  assert.equal(sanitized.antiMoire.enabled, false);
  assert.equal(sanitized.antiMoire.interpolation, 'lanczos3');
  assert.equal(sanitized.antiMoire.descreen, MANGA_FILTER_LIMITS.antiMoire.descreen.max);
  assert.equal(sanitized.antiMoire.dotKeep, false);
  assert.equal(sanitized.antiMoire.sharpenEnabled, true);
  assert.equal(sanitized.antiMoire.sharpenAmount, MANGA_FILTER_LIMITS.antiMoire.sharpenAmount.min);
  assert.equal(sanitized.antiMoire.sharpenRadius, MANGA_FILTER_LIMITS.antiMoire.sharpenRadius.max);
  assert.equal(sanitized.antiMoire.sharpenThreshold, MANGA_FILTER_LIMITS.antiMoire.sharpenThreshold.max);

  assert.ok(sanitized.level.white >= sanitized.level.black + 5);
  assert.ok(sanitized.level.maximum >= sanitized.level.minimum + 1);
  assert.equal(sanitized.level.center, MANGA_FILTER_LIMITS.level.center.min);

  assert.equal(sanitized.monochrome.intensity, 100);
  assert.equal(sanitized.monochrome.tintColor, '#ffffff');
  assert.equal(sanitized.colorTone.darkColor, DEFAULT_MANGA_FILTER.colorTone.darkColor);
  assert.equal(sanitized.colorTone.lightColor, '#abcdef');
  assert.equal(sanitized.colorTone.toneAmount, 0);
  assert.equal(sanitized.colorTone.desaturation, 100);
  assert.equal(sanitized.hsv.hue, MANGA_FILTER_LIMITS.hsv.hue.min);
  assert.equal(sanitized.hsv.saturation, MANGA_FILTER_LIMITS.hsv.saturation.max);
  assert.equal(sanitized.hsv.value, MANGA_FILTER_LIMITS.hsv.value.min);
  assert.equal(sanitized.colorSelect.hue, MANGA_FILTER_LIMITS.colorSelect.hue.max);
  assert.equal(sanitized.colorSelect.range, MANGA_FILTER_LIMITS.colorSelect.range.min);
  assert.equal(sanitized.colorSelect.curve, MANGA_FILTER_LIMITS.colorSelect.curve.min);

  const inverted = sanitizeMangaFilter({ level: { black: 90, white: 10 } });
  assert.ok(inverted.level.white >= inverted.level.black + 5);
  assert.ok(inverted.level.black >= 0 && inverted.level.black <= 95);

  const tinyRange = sanitizeMangaFilter({ level: { minimum: 95, maximum: 5 } });
  assert.ok(tinyRange.level.maximum >= tinyRange.level.minimum + 1);
});

test('reader filter: hasActiveAdvancedFilter keeps the zero-cost CSS fast path', async () => {
  const { hasActiveAdvancedFilter, DEFAULT_MANGA_FILTER, sanitizeMangaFilter } = await loadFilterTypes();

  assert.equal(hasActiveAdvancedFilter(), false);
  assert.equal(hasActiveAdvancedFilter(null), false);
  assert.equal(hasActiveAdvancedFilter(DEFAULT_MANGA_FILTER), false);

  for (const moduleName of ['antiMoire', 'level', 'monochrome', 'colorTone', 'hsv', 'colorSelect']) {
    const enabled = sanitizeMangaFilter({
      ...DEFAULT_MANGA_FILTER,
      [moduleName]: { ...DEFAULT_MANGA_FILTER[moduleName], enabled: true },
    });
    assert.equal(hasActiveAdvancedFilter(enabled), true, `${moduleName} must activate the bake path`);
  }

  const basicOnly = {
    ...DEFAULT_MANGA_FILTER,
    brightness: { value: 130, enabled: true },
    sepia: true,
  };
  assert.equal(hasActiveAdvancedFilter(basicOnly), false);
});

test('reader filter: cache signature is stable and excludes rgba/disabled stages', async () => {
  const { getMangaFilterSignature, DEFAULT_MANGA_FILTER, sanitizeMangaFilter } = await loadFilterTypes();

  assert.equal(getMangaFilterSignature(DEFAULT_MANGA_FILTER), 'none');
  assert.equal(getMangaFilterSignature({ mangaFilter: DEFAULT_MANGA_FILTER }), 'none');

  const antiMoire = sanitizeMangaFilter({
    ...DEFAULT_MANGA_FILTER,
    antiMoire: { ...DEFAULT_MANGA_FILTER.antiMoire, enabled: true, descreen: 35 },
  });
  const antiMoireSignature = getMangaFilterSignature(antiMoire);
  assert.equal(antiMoireSignature, getMangaFilterSignature({ mangaFilter: antiMoire }));
  assert.equal(antiMoireSignature, getMangaFilterSignature({ ...antiMoire }));
  assert.match(antiMoireSignature, /^am:lanczos3:35:/);

  const rgbaOnly = {
    mangaFilter: DEFAULT_MANGA_FILTER,
    rgba: { value: { r: 20, g: 30, b: 40, a: 50 }, enabled: true },
  };
  assert.equal(getMangaFilterSignature(rgbaOnly), 'none');

  const disabledTweak = sanitizeMangaFilter({
    ...DEFAULT_MANGA_FILTER,
    antiMoire: { ...DEFAULT_MANGA_FILTER.antiMoire, enabled: false, descreen: 90 },
  });
  assert.equal(getMangaFilterSignature(disabledTweak), 'none');

  const basicDisabled = {
    mangaFilter: DEFAULT_MANGA_FILTER,
    brightness: { value: 180, enabled: false },
  };
  assert.equal(getMangaFilterSignature(basicDisabled), 'none');

  const basicEnabled = {
    mangaFilter: DEFAULT_MANGA_FILTER,
    brightness: { value: 180, enabled: true },
    rgba: { value: { r: 1, g: 2, b: 3, a: 4 }, enabled: true },
  };
  assert.equal(getMangaFilterSignature(basicEnabled), 'b:180');

  const changed = sanitizeMangaFilter({
    ...antiMoire,
    antiMoire: { ...antiMoire.antiMoire, sharpenAmount: 60 },
  });
  assert.notEqual(getMangaFilterSignature(changed), antiMoireSignature);
  assert.equal(getMangaFilterSignature(changed), getMangaFilterSignature(changed));
});

test('reader filter: presets are valid, sanitized and expose the expected values', async () => {
  const {
    MANGA_FILTER_PRESETS,
    MANGA_FILTER_PRESET_LIST,
    sanitizeMangaFilter,
    DEFAULT_MANGA_FILTER,
    matchMangaFilterPreset,
  } = await loadFilterTypes();

  const ids = MANGA_FILTER_PRESET_LIST.map((preset) => preset.id);
  assert.deepEqual(ids, ['reset', 'pureAntiMoire', 'antiMoire', 'strongDescreen', 'bwClean', 'warmPaper', 'nightSoft']);
  assert.deepEqual(
    MANGA_FILTER_PRESET_LIST.map((preset) => preset.id),
    Object.keys(MANGA_FILTER_PRESETS)
  );

  for (const preset of MANGA_FILTER_PRESET_LIST) {
    assert.deepEqual(sanitizeMangaFilter(preset.filter), preset.filter, `${preset.id} must already be sanitized`);
    assert.ok(preset.label.length > 0);
  }

  assert.deepEqual(MANGA_FILTER_PRESETS.reset.filter, DEFAULT_MANGA_FILTER);

  const pure = MANGA_FILTER_PRESETS.pureAntiMoire.filter;
  assert.equal(MANGA_FILTER_PRESETS.pureAntiMoire.label, '纯净抗撞网');
  assert.equal(pure.antiMoire.enabled, true);
  assert.equal(pure.antiMoire.interpolation, 'mitchell');
  assert.equal(pure.antiMoire.descreen, 0);
  assert.equal(pure.antiMoire.sharpenEnabled, false);
  assert.equal(pure.level.enabled, false);
  assert.equal(pure.monochrome.enabled, false);
  assert.equal(pure.colorTone.enabled, false);
  assert.equal(pure.hsv.enabled, false);
  assert.equal(pure.colorSelect.enabled, false);

  const antiMoire = MANGA_FILTER_PRESETS.antiMoire.filter;
  assert.equal(antiMoire.antiMoire.enabled, true);
  assert.equal(antiMoire.antiMoire.interpolation, 'lanczos3');
  assert.equal(antiMoire.antiMoire.descreen, 25);
  assert.equal(antiMoire.antiMoire.sharpenAmount, 45);
  assert.equal(antiMoire.antiMoire.sharpenRadius, 1.2);
  assert.equal(antiMoire.antiMoire.sharpenThreshold, 4);

  const strong = MANGA_FILTER_PRESETS.strongDescreen.filter;
  assert.equal(strong.antiMoire.enabled, true);
  assert.equal(strong.antiMoire.interpolation, 'mitchell');
  assert.equal(strong.antiMoire.descreen, 55);
  assert.equal(strong.antiMoire.scaleAdaptive, false);
  assert.equal(strong.antiMoire.sharpenAmount, 35);
  assert.equal(strong.antiMoire.sharpenRadius, 1.4);
  assert.equal(strong.antiMoire.sharpenThreshold, 6);
  assert.equal(strong.level.enabled, true);
  assert.equal(strong.level.black, 4);
  assert.equal(strong.level.white, 96);

  assert.equal(antiMoire.antiMoire.scaleAdaptive, true);
  assert.equal(pure.antiMoire.scaleAdaptive, true);

  const areaSanitized = sanitizeMangaFilter({ antiMoire: { enabled: true, interpolation: 'area' } });
  assert.equal(areaSanitized.antiMoire.interpolation, 'area');
  assert.equal(areaSanitized.antiMoire.scaleAdaptive, true);

  const bw = MANGA_FILTER_PRESETS.bwClean.filter;
  assert.equal(bw.antiMoire.enabled, true);
  assert.equal(bw.level.enabled, true);
  assert.equal(bw.level.black, 10);
  assert.equal(bw.level.white, 90);
  assert.equal(bw.monochrome.enabled, true);
  assert.equal(bw.monochrome.intensity, 100);
  assert.equal(bw.monochrome.tintColor, '#ffffff');

  const warm = MANGA_FILTER_PRESETS.warmPaper.filter;
  assert.equal(warm.colorTone.enabled, true);
  assert.equal(warm.colorTone.darkColor, '#1f1b16');
  assert.equal(warm.colorTone.lightColor, '#f2ead9');
  assert.equal(warm.colorTone.toneAmount, 55);
  assert.equal(warm.colorTone.desaturation, 85);
  assert.equal(warm.antiMoire.enabled, true);

  const night = MANGA_FILTER_PRESETS.nightSoft.filter;
  assert.equal(night.level.enabled, true);
  assert.equal(night.level.black, 0);
  assert.equal(night.level.white, 100);
  assert.equal(night.level.center, 48);
  assert.equal(night.level.minimum, 4);
  assert.equal(night.level.maximum, 84);
  assert.equal(night.antiMoire.enabled, true);

  assert.equal(matchMangaFilterPreset(DEFAULT_MANGA_FILTER), 'reset');
  assert.equal(matchMangaFilterPreset(pure), 'pureAntiMoire');
  assert.equal(matchMangaFilterPreset(antiMoire), 'antiMoire');
  assert.equal(matchMangaFilterPreset(strong), 'strongDescreen');
  assert.equal(matchMangaFilterPreset(warm), 'warmPaper');
  assert.equal(matchMangaFilterPreset(night), 'nightSoft');
});

// ---------------------------------------------------------------------------
// Target layout parity with upstream ReaderPager.utils / ReaderSettings.
// ---------------------------------------------------------------------------

const FILTER_RENDERER = pathToFileURL(
  path.join(__dirname, '..', 'web/reader/host/WebGLFilterRenderer.ts')
).href;

const PAGE_SCALE = { WIDTH: 0, HEIGHT: 1, SCREEN: 2, ORIGINAL: 3 };
const READING_MODE = {
  SINGLE_PAGE: 0,
  DOUBLE_PAGE: 1,
  CONTINUOUS_VERTICAL: 2,
  CONTINUOUS_HORIZONTAL: 3,
  WEBTOON: 4,
};
const MAX_DIMENSION = 8192;
const MAX_PIXELS = 32_000_000;

function loadRenderer() {
  return import(FILTER_RENDERER);
}

async function computeSize(overrides = {}) {
  const { computeTargetFilterSize } = await loadFilterTypes();
  const {
    sourceWidth = 800,
    sourceHeight = 1200,
    pageScaleMode = PAGE_SCALE.WIDTH,
    readingMode = READING_MODE.SINGLE_PAGE,
    doublePage = false,
    readerWidth,
    shouldStretchPage = false,
    viewport = { width: 1000, height: 800 },
    devicePixelRatio = 2,
    options = {},
  } = overrides;
  return computeTargetFilterSize(
    sourceWidth,
    sourceHeight,
    pageScaleMode,
    readingMode,
    doublePage,
    readerWidth,
    shouldStretchPage,
    0,
    0,
    viewport,
    devicePixelRatio,
    options,
  );
}

function assertBudget(size, sourceWidth, sourceHeight, extra = '') {
  assert.ok(size.width >= 1 && size.height >= 1, `positive size ${extra}`);
  assert.ok(size.width <= MAX_DIMENSION, `width <= 8192 ${extra}: ${size.width}`);
  assert.ok(size.height <= MAX_DIMENSION, `height <= 8192 ${extra}: ${size.height}`);
  assert.ok(size.width * size.height <= MAX_PIXELS, `pixels <= 32M ${extra}: ${size.width}x${size.height}`);
  if (sourceWidth) assert.ok(size.width <= sourceWidth, `width <= source ${extra}: ${size.width} > ${sourceWidth}`);
  if (sourceHeight) assert.ok(size.height <= sourceHeight, `height <= source ${extra}: ${size.height} > ${sourceHeight}`);
}

test('reader filter: WIDTH respects reader width without shouldStretchPage override', async () => {
  const noStretch = await computeSize({ shouldStretchPage: false });
  assertBudget(noStretch, 800, 1200, 'width/no-stretch');
  assert.deepEqual({ width: noStretch.width, height: noStretch.height }, { width: 800, height: 1200 });

  const stretched = await computeSize({ shouldStretchPage: true });
  assert.deepEqual({ width: stretched.width, height: stretched.height }, { width: 2000, height: 3000 });

  const halfWidth = await computeSize({
    shouldStretchPage: true,
    readerWidth: { value: 50, enabled: true },
  });
  assert.deepEqual({ width: halfWidth.width, height: halfWidth.height }, { width: 1000, height: 1500 });

  // Reader width is WIDTH/SCREEN-only; HEIGHT must ignore it.
  const heightIgnoringWidth = await computeSize({
    pageScaleMode: PAGE_SCALE.HEIGHT,
    shouldStretchPage: true,
    readerWidth: { value: 40, enabled: true },
  });
  const heightPlain = await computeSize({
    pageScaleMode: PAGE_SCALE.HEIGHT,
    shouldStretchPage: true,
  });
  assert.deepEqual(heightIgnoringWidth, heightPlain);
  assert.equal(heightIgnoringWidth.width, 1067);
  assert.equal(heightIgnoringWidth.height, 1601);
});

test('reader filter: HEIGHT / SCREEN / ORIGINAL follow the upstream scale modes', async () => {
  const heightStretched = await computeSize({
    pageScaleMode: PAGE_SCALE.HEIGHT,
    shouldStretchPage: true,
  });
  assert.equal(heightStretched.width, 1067);
  assert.equal(heightStretched.height, 1601);

  const heightShrunk = await computeSize({
    pageScaleMode: PAGE_SCALE.HEIGHT,
    shouldStretchPage: false,
  });
  assert.deepEqual({ width: heightShrunk.width, height: heightShrunk.height }, { width: 800, height: 1200 });

  const screenStretched = await computeSize({
    pageScaleMode: PAGE_SCALE.SCREEN,
    shouldStretchPage: true,
  });
  assert.equal(screenStretched.width, 1067);
  assert.equal(screenStretched.height, 1601);

  const screenHalf = await computeSize({
    pageScaleMode: PAGE_SCALE.SCREEN,
    shouldStretchPage: true,
    readerWidth: { value: 50, enabled: true },
  });
  assert.deepEqual({ width: screenHalf.width, height: screenHalf.height }, { width: 1000, height: 1500 });

  const original = await computeSize({
    pageScaleMode: PAGE_SCALE.ORIGINAL,
    shouldStretchPage: true,
    devicePixelRatio: 3,
  });
  // ORIGINAL returns `{}` in CSS (`naturalWidth` CSS px), so baking must stay
  // at 1:1 source pixels even on Retina screens instead of enlarging visually.
  assert.deepEqual({ width: original.width, height: original.height }, { width: 800, height: 1200 });
  assert.equal(original.devicePixelRatio, 3);
});

test('reader filter: DOUBLE_PAGE halves the WIDTH slot and vertical modes keep pageScaleMode', async () => {
  const single = await computeSize({ shouldStretchPage: true });
  const double = await computeSize({ shouldStretchPage: true, doublePage: true });
  assert.equal(double.width * 2, single.width);
  assert.equal(double.height * 2, single.height);

  const webtoonHeight = await computeSize({
    readingMode: READING_MODE.WEBTOON,
    pageScaleMode: PAGE_SCALE.HEIGHT,
    shouldStretchPage: true,
  });
  assert.equal(webtoonHeight.width, 1067);
  assert.equal(webtoonHeight.height, 1601);

  const continuousOriginal = await computeSize({
    readingMode: READING_MODE.CONTINUOUS_VERTICAL,
    pageScaleMode: PAGE_SCALE.ORIGINAL,
    shouldStretchPage: true,
  });
  assert.deepEqual(
    { width: continuousOriginal.width, height: continuousOriginal.height },
    { width: 800, height: 1200 },
  );

  const webtoonHalf = await computeSize({
    readingMode: READING_MODE.WEBTOON,
    pageScaleMode: PAGE_SCALE.WIDTH,
    shouldStretchPage: true,
    readerWidth: { value: 50, enabled: true },
  });
  assert.equal(webtoonHalf.width, 1000);
});

test('reader filter: every scale mode is capped for a 1200x60000 strip with anti-moire on or off', async () => {
  for (const antiMoireEnabled of [true, false]) {
    for (const pageScaleMode of Object.values(PAGE_SCALE)) {
      for (const readingMode of [
        READING_MODE.SINGLE_PAGE,
        READING_MODE.CONTINUOUS_VERTICAL,
        READING_MODE.WEBTOON,
      ]) {
        for (const shouldStretchPage of [true, false]) {
          const size = await computeSize({
            sourceWidth: 1200,
            sourceHeight: 60000,
            pageScaleMode,
            readingMode,
            shouldStretchPage,
            options: { antiMoireEnabled },
          });
          assert.ok(size.width <= MAX_DIMENSION, `strip width ${size.width}`);
          assert.ok(size.height <= MAX_DIMENSION, `strip height ${size.height}`);
          assert.ok(size.width * size.height <= MAX_PIXELS, `strip pixels ${size.width}x${size.height}`);
          assert.ok(size.width >= 1 && size.height >= 1);
        }
      }
    }
  }
});

test('reader filter: 3x flagship phone aligns 1:1 physical pixels and preserves aspect ratio', async () => {
  const mobile3x = await computeSize({
    sourceWidth: 1600,
    sourceHeight: 2264,
    pageScaleMode: PAGE_SCALE.WIDTH,
    viewport: { width: 390, height: 844 },
    devicePixelRatio: 3,
    shouldStretchPage: false,
  });
  assert.equal(mobile3x.devicePixelRatio, 3);
  assert.equal(mobile3x.width, 1170);
  assert.equal(mobile3x.height, Math.round((1170 * 2264) / 1600));
  const sourceAspect = 1600 / 2264;
  const targetAspect = mobile3x.width / mobile3x.height;
  assert.ok(Math.abs(targetAspect - sourceAspect) < 0.001, `aspect drift: ${targetAspect} vs ${sourceAspect}`);

  // DPR > 3 is still capped at 3.0.
  const mobile4x = await computeSize({
    sourceWidth: 2400,
    sourceHeight: 3600,
    pageScaleMode: PAGE_SCALE.WIDTH,
    viewport: { width: 390, height: 844 },
    devicePixelRatio: 4,
    shouldStretchPage: false,
  });
  assert.equal(mobile4x.devicePixelRatio, 3);
  assert.equal(mobile4x.width, 1170);
  assert.equal(mobile4x.height, 1755);

  // Odd-ratio pages keep exact proportional height without 8px phase distortion.
  const oddRatio = await computeSize({
    sourceWidth: 1417,
    sourceHeight: 2013,
    pageScaleMode: PAGE_SCALE.WIDTH,
    viewport: { width: 393, height: 852 },
    devicePixelRatio: 3,
    shouldStretchPage: false,
  });
  assert.equal(oddRatio.width, 1179);
  assert.equal(oddRatio.height, Math.round((1179 * 2013) / 1417));
});

test('reader filter: dotKeep and !shouldStretchPage never exceed source dimensions', async () => {
  const dotKeep = await computeSize({
    sourceWidth: 400,
    sourceHeight: 300,
    viewport: { width: 2000, height: 2000 },
    shouldStretchPage: true,
    options: { dotKeep: true },
  });
  assertBudget(dotKeep, 400, 300, 'dotKeep');
  assert.deepEqual({ width: dotKeep.width, height: dotKeep.height }, { width: 400, height: 300 });

  const tiny = await computeSize({
    sourceWidth: 12,
    sourceHeight: 10,
    shouldStretchPage: false,
    options: { antiMoireEnabled: false },
  });
  assert.deepEqual({ width: tiny.width, height: tiny.height }, { width: 12, height: 10 });

  const smallerThanEight = await computeSize({
    sourceWidth: 5,
    sourceHeight: 5,
    options: { antiMoireEnabled: false },
  });
  assert.deepEqual({ width: smallerThanEight.width, height: smallerThanEight.height }, { width: 5, height: 5 });
});

test('reader filter: anti-moire off still honours the dimension and pixel budget', async () => {
  const longStrip = await computeSize({
    sourceWidth: 1200,
    sourceHeight: 60000,
    shouldStretchPage: true,
    options: { antiMoireEnabled: false },
  });
  assert.ok(longStrip.width <= MAX_DIMENSION);
  assert.ok(longStrip.height <= MAX_DIMENSION);
  assert.ok(longStrip.width * longStrip.height <= MAX_PIXELS);

  const square = await computeSize({
    sourceWidth: 20000,
    sourceHeight: 20000,
    options: { antiMoireEnabled: false },
  });
  assert.ok(square.width <= MAX_DIMENSION);
  assert.ok(square.height <= MAX_DIMENSION);
  assert.ok(square.width * square.height <= MAX_PIXELS);

  const normal = await computeSize({
    sourceWidth: 800,
    sourceHeight: 1200,
    shouldStretchPage: true,
    options: { antiMoireEnabled: false },
  });
  assert.deepEqual({ width: normal.width, height: normal.height }, { width: 800, height: 1200 });
});

// ---------------------------------------------------------------------------
// Color math parity with NeeView HsvEffect.fx / ColorSelectEffect.fx.
// ---------------------------------------------------------------------------

function clamp01(value) {
  return Math.min(1, Math.max(0, value));
}

function rgbToHsvRef(r, g, b) {
  const maximum = Math.max(r, g, b);
  const minimum = Math.min(r, g, b);
  const delta = maximum - minimum;
  let hue = 0;
  if (delta > 1e-10) {
    if (maximum === r) hue = ((g - b) / delta) % 6;
    else if (maximum === g) hue = (b - r) / delta + 2;
    else hue = (r - g) / delta + 4;
    hue /= 6;
    if (hue < 0) hue += 1;
  }
  return [hue, maximum > 1e-10 ? delta / maximum : 0, maximum];
}

function hsvToRgbRef(hue, saturation, value) {
  const wrapped = hue - Math.floor(hue);
  const sector = Math.floor(wrapped * 6);
  const fraction = wrapped * 6 - sector;
  const p = value * (1 - saturation);
  const q = value * (1 - fraction * saturation);
  const t = value * (1 - (1 - fraction) * saturation);
  switch (((sector % 6) + 6) % 6) {
    case 0:
      return [value, t, p];
    case 1:
      return [q, value, p];
    case 2:
      return [p, value, t];
    case 3:
      return [p, q, value];
    case 4:
      return [t, p, value];
    default:
      return [value, p, q];
  }
}

function hsvEffectRef(r, g, b, hue, saturation, value) {
  const hsv = rgbToHsvRef(r, g, b);
  hsv[0] = hsv[0] + hue / 360 + 1;
  hsv[0] -= Math.floor(hsv[0]);
  const sat = saturation / 100;
  hsv[1] = sat >= 0 ? hsv[1] + (1 - hsv[1]) * sat * hsv[1] : hsv[1] * (1 + sat);
  const val = value / 100;
  hsv[2] = val >= 0 ? hsv[2] + (1 - hsv[2]) * val * hsv[2] : hsv[2] * (1 + val);
  return hsvToRgbRef(clamp01(hsv[0]), clamp01(hsv[1]), clamp01(hsv[2]));
}

function assertClose(actual, expected, tolerance, message) {
  for (let index = 0; index < actual.length; index += 1) {
    assert.ok(
      Math.abs(actual[index] - expected[index]) <= tolerance,
      `${message} channel ${index}: ${actual[index]} != ${expected[index]}`,
    );
  }
}

test('reader filter: HSV positive/negative adjustments match HsvEffect.fx', async () => {
  const { applyHsvPixel } = await loadRenderer();
  const colors = [
    [0.8, 0.2, 0.2],
    [0.2, 0.8, 0.4],
    [0.1, 0.1, 0.1],
    [0.9, 0.9, 0.2],
    [0.35, 0.5, 0.75],
  ];
  const adjustments = [
    [0, 50, 0],
    [30, -40, 0],
    [0, 0, 40],
    [0, -50, -25],
    [120, 20, 20],
  ];
  for (const color of colors) {
    for (const [hue, saturation, value] of adjustments) {
      const actual = applyHsvPixel(...color, hue, saturation, value);
      const expected = hsvEffectRef(...color, hue, saturation, value);
      assertClose(actual, expected, 1e-9, `HSV ${color} ${hue}/${saturation}/${value}`);
    }
  }

  // Positive saturation must scale by the current saturation (`s + (1-s)*s*x`),
  // not the legacy `s + (1-s)*x` which over-brightens already saturated pixels.
  const legacy = (() => {
    const hsv = rgbToHsvRef(0.8, 0.2, 0.2);
    return hsv[1] + (1 - hsv[1]) * 0.5;
  })();
  const neeview = (() => {
    const hsv = rgbToHsvRef(0.8, 0.2, 0.2);
    return hsv[1] + (1 - hsv[1]) * 0.5 * hsv[1];
  })();
  assert.ok(neeview < legacy);
  const actual = applyHsvPixel(0.8, 0.2, 0.2, 0, 50, 0);
  assertClose(actual, hsvToRgbRef(rgbToHsvRef(0.8, 0.2, 0.2)[0], neeview, 0.8), 1e-9, 'NeeView HSV');
});

test('reader filter: ColorSelect curve/100 strongly desaturates opposite hues', async () => {
  const { applyColorSelectPixel } = await loadRenderer();
  const source = [0.9, 0.1, 0.1];
  const desaturated = applyColorSelectPixel(...source, 180, 10, 10);
  const desaturatedHsv = rgbToHsvRef(...desaturated);
  assert.ok(desaturatedHsv[1] < 0.02, `opposite hue saturation ${desaturatedHsv[1]}`);

  // If the curve were passed through as 10 (instead of 0.1) the opposite hue
  // would only lose a few percent of saturation.
  const legacyRadius = (Math.PI * (Math.abs(0.5 - 0.05)) / 10);
  const legacyScale = Math.cos(legacyRadius) * 0.5 + 0.5;
  assert.ok(legacyScale > 0.97);

  const sameHue = applyColorSelectPixel(...source, 0, 100, 10);
  const sameHueHsv = rgbToHsvRef(...sameHue);
  assertClose([sameHueHsv[1]], [rgbToHsvRef(...source)[1]], 1e-9, 'same hue preserved');
});

test('reader filter: hue rotation uses row-major dot products, not a transposed mat3', async () => {
  const { applyBasicHueMatrix, basicHueRotationMatrix } = await loadRenderer();
  const matrix = basicHueRotationMatrix(90);
  assertClose(matrix.slice(0, 3), [0, 0, 1], 1e-9, 'row0');
  assertClose(matrix.slice(3, 6), [0.356, 0.855, -0.211], 1e-9, 'row1');
  assertClose(matrix.slice(6, 9), [-0.574, 1.43, 0.144], 1e-9, 'row2');

  const rotatedRed = applyBasicHueMatrix(1, 0, 0, 90);
  assertClose(rotatedRed, [0, 0.356, -0.574], 1e-9, 'red rotation');
  // A transposed mat3 would have produced [0, 0, 1] here.
  assert.ok(Math.abs(rotatedRed[2] - 1) > 0.5);
});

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

// ---------------------------------------------------------------------------
// Mobile polish: debounce, pinchZoomed, Canvas release, GL recovery, 1D USM.
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Legacy Chromium 115 inline head polyfill + Vite target contract.
// ---------------------------------------------------------------------------

test('reader compat: inline polyfill is < 1.8 KB, wired in index.html <head>, and Vite targets es2022/chrome95/safari15.4', () => {
  const fs = require('node:fs');
  const polyfillPath = path.join(__dirname, '..', 'web/reader/host/reader-compat-polyfill.js');
  const polyfill = fs.readFileSync(polyfillPath, 'utf8').trim();
  const byteSize = Buffer.byteLength(polyfill, 'utf8');
  assert.ok(byteSize < 1800, `inline polyfill must be strictly < 1800 bytes, got ${byteSize}`);
  assert.equal(/Map\.groupBy/.test(polyfill), false, 'polyfill must not inject Map.groupBy');

  const applyHost = fs.readFileSync(path.join(__dirname, '..', 'web/reader/apply-host.py'), 'utf8');
  const vitePatch = fs.readFileSync(path.join(__dirname, '..', 'web/reader/host/patches/vite.config.ts'), 'utf8');
  assert.match(vitePatch, /target:\s*\['es2022',\s*'chrome95',\s*'safari15\.4'\]/);
  assert.match(applyHost, /"vite\.config\.ts":\s*"vite\.config\.ts"/);
  assert.match(applyHost, /reader-compat-polyfill\.js/);
  assert.match(applyHost, /<script>\{compat_polyfill\}<\/script>/);
  const indexTsxPatchIdx = applyHost.indexOf('"src/index.tsx"');
  assert.ok(indexTsxPatchIdx >= 0);
  const indexTsxBlock = applyHost.slice(indexTsxPatchIdx, applyHost.indexOf('"src/features/theme/services/ThemeCreator.ts"', indexTsxPatchIdx));
  assert.equal(/reader-compat-polyfill/.test(indexTsxBlock), false);

  for (const bridgeFile of [
    'KomgaHostBridge.ts',
    'ReaderProgressAndStorageSync.ts',
    'ReaderPageUrlPolicy.ts',
    'KomgaGraphqlShim.ts',
  ]) {
    const bridge = fs.readFileSync(path.join(__dirname, '..', 'web/reader/host', bridgeFile), 'utf8');
    assert.equal(/\bObject\.hasOwn\b/.test(bridge), false, `${bridgeFile} must not use Object.hasOwn`);
  }
});

test('reader compat: polyfill satisfies ES2023/ES2024 semantics with zero for..in pollution', async () => {
  const fs = require('node:fs');
  const vm = require('node:vm');
  const polyfillSource = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/reader-compat-polyfill.js'),
    'utf8',
  );

  // Create a fresh realm and strip all polyfilled methods to simulate Chromium 115 / older WebView.
  const sandbox = {
    setTimeout,
    clearTimeout,
    DOMException: globalThis.DOMException,
    AbortController: globalThis.AbortController,
    AbortSignal: globalThis.AbortSignal,
  };
  const ctx = vm.createContext(sandbox);

  // Use a clean local AbortSignal/AbortController subclass so deleting static methods
  // in the VM does not touch the host Node realm's AbortSignal.
  vm.runInContext(
    `
    globalThis.AbortController = class MockAbortController {
      constructor() {
        const listeners = new Map();
        this.signal = {
          aborted: false,
          reason: undefined,
          _listeners: listeners,
          addEventListener(type, fn, opts) {
            if (!listeners.has(type)) listeners.set(type, []);
            listeners.get(type).push({ fn, once: Boolean(opts && opts.once) });
          },
          removeEventListener(type, fn) {
            const list = listeners.get(type);
            if (!list) return;
            listeners.set(type, list.filter((entry) => entry.fn !== fn));
          },
          _dispatch(type) {
            const list = (listeners.get(type) || []).slice();
            for (const entry of list) {
              if (entry.once) this.removeEventListener(type, entry.fn);
              entry.fn({ type, target: this });
            }
          },
        };
      }
      abort(reason) {
        if (this.signal.aborted) return;
        this.signal.aborted = true;
        this.signal.reason = reason === undefined
          ? new DOMException('Aborted', 'AbortError')
          : reason;
        this.signal._dispatch('abort');
      }
    };
    globalThis.AbortSignal = function AbortSignal() {};

    delete Object.groupBy;
    delete Map.groupBy;
    delete Object.hasOwn;
    delete Promise.withResolvers;
    for (const k of ['toSorted', 'toReversed', 'toSpliced', 'with', 'findLast', 'findLastIndex', 'at']) {
      delete Array.prototype[k];
    }
    for (const k of ['at', 'replaceAll']) {
      delete String.prototype[k];
    }
    `,
    ctx,
  );

  vm.runInContext(polyfillSource, ctx);

  // 1. Object.groupBy null-prototype + arbitrary iterable + special keys.
  const groupCheck = vm.runInContext(
    `
    const g1 = Object.groupBy(new Set([1, 2, 3, 4]), (n, idx) => (n % 2 ? '__proto__' : 'even:' + idx));
    const protoIsNull = Object.getPrototypeOf(g1) === null;
    const protoValues = g1.__proto__;
    let threwNonFn = false;
    try { Object.groupBy([1], null); } catch (e) { threwNonFn = e instanceof TypeError; }
    ({ protoIsNull, protoValues, even1: g1['even:1'], even3: g1['even:3'], threwNonFn, hasMapGroupBy: 'groupBy' in Map });
    `,
    ctx,
  );
  assert.equal(groupCheck.protoIsNull, true);
  assert.deepEqual(Array.from(groupCheck.protoValues), [1, 3]);
  assert.deepEqual(Array.from(groupCheck.even1), [2]);
  assert.deepEqual(Array.from(groupCheck.even3), [4]);
  assert.equal(groupCheck.threwNonFn, true);
  assert.equal(groupCheck.hasMapGroupBy, false);

  // 2. Object.hasOwn.
  const hasOwnCheck = vm.runInContext(
    `
    const nullProto = Object.create(null);
    nullProto.x = 1;
    let nullThrew = false;
    try { Object.hasOwn(null, 'a'); } catch (e) { nullThrew = e instanceof TypeError; }
    ({
      own: Object.hasOwn({ a: 1 }, 'a'),
      inherited: Object.hasOwn({ a: 1 }, 'toString'),
      nullProtoOwn: Object.hasOwn(nullProto, 'x'),
      nullProtoMiss: Object.hasOwn(nullProto, 'y'),
      nullThrew,
    });
    `,
    ctx,
  );
  assert.deepEqual({ ...hasOwnCheck }, {
    own: true,
    inherited: false,
    nullProtoOwn: true,
    nullProtoMiss: false,
    nullThrew: true,
  });

  // 3. Zero for..in pollution + non-enumerable descriptors.
  const enumCheck = vm.runInContext(
    `
    const emptyKeys = [];
    for (const k in []) emptyKeys.push(k);
    const arrKeys = [];
    for (const k in ['a', 'b']) arrKeys.push(k);
    const strKeys = [];
    for (const k in 'hi') strKeys.push(k);
    const arrayMethods = ['toSorted', 'toReversed', 'toSpliced', 'with', 'findLast', 'findLastIndex', 'at'];
    const arrayDescsOk = arrayMethods.every((k) => {
      const d = Object.getOwnPropertyDescriptor(Array.prototype, k);
      return d && d.writable === true && d.configurable === true && d.enumerable === false;
    });
    const strDescsOk = ['at', 'replaceAll'].every((k) => {
      const d = Object.getOwnPropertyDescriptor(String.prototype, k);
      return d && d.writable === true && d.configurable === true && d.enumerable === false;
    });
    ({ emptyKeys, arrKeys, strKeys, arrayDescsOk, strDescsOk });
    `,
    ctx,
  );
  assert.deepEqual(Array.from(enumCheck.emptyKeys), []);
  assert.deepEqual(Array.from(enumCheck.arrKeys), ['0', '1']);
  assert.deepEqual(Array.from(enumCheck.strKeys), ['0', '1']);
  assert.equal(enumCheck.arrayDescsOk, true);
  assert.equal(enumCheck.strDescsOk, true);

  // 4. Array & String methods edge cases: toSorted TypeError, with RangeError, toSpliced, toReversed, findLast*, at, replaceAll.
  const protoCheck = vm.runInContext(
    `
    const orig = [3, 1, 2];
    const sorted = orig.toSorted((a, b) => a - b);
    const reversed = orig.toReversed();
    const spliced = orig.toSpliced(1, 1, 9, 8);
    const replaced = orig.with(-1, 7);
    let toSortedNullThrew = false;
    try { orig.toSorted(null); } catch (e) { toSortedNullThrew = e instanceof TypeError; }
    let toSortedNumThrew = false;
    try { orig.toSorted(42); } catch (e) { toSortedNumThrew = e instanceof TypeError; }
    let withHighThrew = false;
    try { orig.with(3, 0); } catch (e) { withHighThrew = e instanceof RangeError; }
    let withLowThrew = false;
    try { orig.with(-4, 0); } catch (e) { withLowThrew = e instanceof RangeError; }
    let withInfThrew = false;
    try { orig.with(Infinity, 0); } catch (e) { withInfThrew = e instanceof RangeError; }
    let withEmptyThrew = false;
    try { [].with(0, 1); } catch (e) { withEmptyThrew = e instanceof RangeError; }
    let nonGlobalReThrew = false;
    try { 'aaa'.replaceAll(/a/, 'b'); } catch (e) { nonGlobalReThrew = e instanceof TypeError; }
    ({
      orig: orig.slice(),
      sorted,
      reversed,
      spliced,
      replaced,
      toSortedNullThrew,
      toSortedNumThrew,
      withHighThrew,
      withLowThrew,
      withInfThrew,
      withEmptyThrew,
      findLastVal: [1, 2, 3, 2].findLast((x) => x === 2),
      findLastIdx: [1, 2, 3, 2].findLastIndex((x) => x === 2),
      findLastMiss: [1, 2].findLastIndex((x) => x === 9),
      arrAtNeg: [10, 20, 30].at(-1),
      arrAtOob: [10, 20].at(5),
      strAtNeg: 'xyz'.at(-1),
      strAtOob: 'xyz'.at(-4),
      repLit: 'a.b.c'.replaceAll('.', '-'),
      repEmpty: 'ab'.replaceAll('', '_'),
      repDollar: 'x y x'.replaceAll('x', '$$1'),
      repFn: 'a1a'.replaceAll('a', (m, off) => String(off)),
      repGlobalRe: 'aba'.replaceAll(/a/g, 'z'),
      nonGlobalReThrew,
    });
    `,
    ctx,
  );
  assert.deepEqual(Array.from(protoCheck.orig), [3, 1, 2]);
  assert.deepEqual(Array.from(protoCheck.sorted), [1, 2, 3]);
  assert.deepEqual(Array.from(protoCheck.reversed), [2, 1, 3]);
  assert.deepEqual(Array.from(protoCheck.spliced), [3, 9, 8, 2]);
  assert.deepEqual(Array.from(protoCheck.replaced), [3, 1, 7]);
  assert.equal(protoCheck.toSortedNullThrew, true);
  assert.equal(protoCheck.toSortedNumThrew, true);
  assert.equal(protoCheck.withHighThrew, true);
  assert.equal(protoCheck.withLowThrew, true);
  assert.equal(protoCheck.withInfThrew, true);
  assert.equal(protoCheck.withEmptyThrew, true);
  assert.equal(protoCheck.findLastVal, 2);
  assert.equal(protoCheck.findLastIdx, 3);
  assert.equal(protoCheck.findLastMiss, -1);
  assert.equal(protoCheck.arrAtNeg, 30);
  assert.equal(protoCheck.arrAtOob, undefined);
  assert.equal(protoCheck.strAtNeg, 'z');
  assert.equal(protoCheck.strAtOob, undefined);
  assert.equal(protoCheck.repLit, 'a-b-c');
  assert.equal(protoCheck.repEmpty, '_a_b_');
  assert.equal(protoCheck.repDollar, '$1 y $1');
  assert.equal(protoCheck.repFn, '012');
  assert.equal(protoCheck.repGlobalRe, 'zbz');
  assert.equal(protoCheck.nonGlobalReThrew, true);

  // 5. AbortSignal.any: immediate pre-aborted return with 0 listeners, plus cleanup on active abort.
  const abortAnyCheck = vm.runInContext(
    `
    let addCountPre = 0;
    const c1 = new AbortController();
    const c2 = new AbortController();
    const reason1 = new Error('already-aborted');
    c2.abort(reason1);
    const origAdd1 = c1.signal.addEventListener.bind(c1.signal);
    c1.signal.addEventListener = (...args) => { addCountPre += 1; return origAdd1(...args); };
    const pre = AbortSignal.any([c1.signal, c2.signal]);

    const a1 = new AbortController();
    const a2 = new AbortController();
    const a3 = new AbortController();
    const combined = AbortSignal.any(new Set([a1.signal, a2.signal, a3.signal]));
    const beforeCounts = [
      (a1.signal._listeners.get('abort') || []).length,
      (a2.signal._listeners.get('abort') || []).length,
      (a3.signal._listeners.get('abort') || []).length,
    ];
    const reason2 = new Error('second-fired');
    a2.abort(reason2);
    const afterCounts = [
      (a1.signal._listeners.get('abort') || []).length,
      (a2.signal._listeners.get('abort') || []).length,
      (a3.signal._listeners.get('abort') || []).length,
    ];
    ({
      preAborted: pre.aborted,
      preReasonMatch: pre.reason === reason1,
      addCountPre,
      beforeCounts,
      afterCounts,
      combinedAborted: combined.aborted,
      combinedReasonMatch: combined.reason === reason2,
    });
    `,
    ctx,
  );
  assert.equal(abortAnyCheck.preAborted, true);
  assert.equal(abortAnyCheck.preReasonMatch, true);
  assert.equal(abortAnyCheck.addCountPre, 0);
  assert.deepEqual(Array.from(abortAnyCheck.beforeCounts), [1, 1, 1]);
  assert.deepEqual(Array.from(abortAnyCheck.afterCounts), [0, 0, 0]);
  assert.equal(abortAnyCheck.combinedAborted, true);
  assert.equal(abortAnyCheck.combinedReasonMatch, true);

  // 6. AbortSignal.timeout with DOMException and with DOMException removed.
  const timeoutNormal = await vm.runInContext(
    `
    new Promise((resolve) => {
      const s = AbortSignal.timeout(10);
      s.addEventListener('abort', () => resolve({ aborted: s.aborted, name: s.reason.name, message: s.reason.message }), { once: true });
    });
    `,
    ctx,
  );
  assert.deepEqual({ ...timeoutNormal }, {
    aborted: true,
    name: 'TimeoutError',
    message: 'Signal timed out.',
  });

  const timeoutFallback = await vm.runInContext(
    `
    const savedDOMException = globalThis.DOMException;
    globalThis.DOMException = undefined;
    new Promise((resolve) => {
      const s = AbortSignal.timeout(10);
      s.addEventListener('abort', () => {
        globalThis.DOMException = savedDOMException;
        resolve({ aborted: s.aborted, name: s.reason.name, message: s.reason.message, isError: s.reason instanceof Error });
      }, { once: true });
    });
    `,
    ctx,
  );
  assert.deepEqual({ ...timeoutFallback }, {
    aborted: true,
    name: 'TimeoutError',
    message: 'Signal timed out.',
    isError: true,
  });

  // 7. Promise.withResolvers + idempotence on modern environments.
  const resolversValue = await vm.runInContext(
    `
    const { promise, resolve } = Promise.withResolvers();
    resolve('ok-42');
    promise;
    `,
    ctx,
  );
  assert.equal(resolversValue, 'ok-42');

  const idempotent = vm.runInContext(
    `
    const prevGroupBy = Object.groupBy;
    const prevToSorted = Array.prototype.toSorted;
    ${polyfillSource}
    ({ sameGroupBy: Object.groupBy === prevGroupBy, sameToSorted: Array.prototype.toSorted === prevToSorted });
    `,
    ctx,
  );
  assert.equal(idempotent.sameGroupBy, true);
  assert.equal(idempotent.sameToSorted, true);
});

// ---------------------------------------------------------------------------
// P1-3 & P1-4: WebGL2 tile budget bounds, GPU cleanup on abort, and decode()
// cancellation zero-blob-leak regression tests.
// ---------------------------------------------------------------------------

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

test('reader filter: golden test vectors match ReaderFilterTypes and reference pipeline with zero drift', async () => {
  const fs = require('node:fs');
  const {
    GOLDEN_PATH,
    buildGoldenDocument,
    serializeGoldenDocument,
    hexToRgbaBytes,
  } = require('./export-filter-golden.cjs');
  const {
    MANGA_FILTER_PRESETS,
    MANGA_FILTER_PRESET_LIST,
    computeLevelCurveLUT,
    getMangaFilterSignature,
  } = await loadFilterTypes();
  const { applyColorPipelinePixel, applyCpuUnsharpMask } = await loadRenderer();

  assert.equal(fs.existsSync(GOLDEN_PATH), true, 'tests/fixtures/manga-filter-golden.json must exist');
  const rawDisk = fs.readFileSync(GOLDEN_PATH, 'utf8');
  const diskBytes = Buffer.byteLength(rawDisk, 'utf8');
  assert.ok(
    diskBytes >= 30_000 && diskBytes <= 120_000,
    `golden fixture size ${diskBytes} bytes must stay within 30..120 KB`,
  );

  const generated = await buildGoldenDocument();
  const serialized = serializeGoldenDocument(generated);
  assert.equal(
    rawDisk,
    serialized,
    'tests/fixtures/manga-filter-golden.json drifted from current ReaderFilterTypes/reference; run `node scripts/export-filter-golden.cjs --write`',
  );

  const doc = JSON.parse(rawDisk);
  assert.equal(doc.schemaVersion, 1);

  // 1. All 7 presets match ReaderFilterTypes verbatim.
  const expectedIds = MANGA_FILTER_PRESET_LIST.map((item) => item.id);
  assert.deepEqual(Object.keys(doc.presets), expectedIds);
  for (const id of expectedIds) {
    assert.deepEqual(doc.presets[id], MANGA_FILTER_PRESETS[id].filter, `preset ${id} mismatch`);
    assert.equal(doc.presetSignatures[id], getMangaFilterSignature(MANGA_FILTER_PRESETS[id].filter));
  }

  // 2. Level LUT cases cover 3 representative sets of 256 bytes.
  assert.equal(doc.levelLutCases.length, 3);
  for (const lutCase of doc.levelLutCases) {
    assert.equal(lutCase.lut.length, 256, `LUT ${lutCase.id} must have 256 entries`);
    const refLut = computeLevelCurveLUT(lutCase.level, 256).map((v) => Math.round(Math.min(1, Math.max(0, v)) * 255));
    assert.deepEqual(lutCase.lut, refLut, `LUT ${lutCase.id} mismatch`);
  }

  // 3. Color cases cover 16 samples (including A=128) and match applyColorPipelinePixel.
  assert.equal(doc.colorSamples.length, 16);
  assert.ok(doc.colorSamples.some((sample) => sample.rgba[3] === 128), 'must include A=128 edge sample');
  const colorCaseIds = new Set(doc.colorCases.map((c) => c.id));
  for (const requiredId of [
    'preset_bwClean',
    'preset_warmPaper',
    'preset_nightSoft',
    'custom_level',
    'custom_monochrome',
    'custom_colorTone',
    'custom_hsv_pos50_neg40',
    'custom_colorSelect_red',
    'custom_chain_all',
  ]) {
    assert.equal(colorCaseIds.has(requiredId), true, `missing colorCase ${requiredId}`);
  }
  for (const colorCase of doc.colorCases) {
    assert.equal(colorCase.expectedRgba.length, doc.colorSamples.length);
    for (let i = 0; i < doc.colorSamples.length; i += 1) {
      const [r, g, b, a] = doc.colorSamples[i].rgba;
      const [outR, outG, outB] = applyColorPipelinePixel(r / 255, g / 255, b / 255, colorCase.mangaFilter, {});
      const expected = [
        Math.round(Math.min(1, Math.max(0, outR)) * 255),
        Math.round(Math.min(1, Math.max(0, outG)) * 255),
        Math.round(Math.min(1, Math.max(0, outB)) * 255),
        a,
      ];
      assert.deepEqual(colorCase.expectedRgba[i], expected, `${colorCase.id} sample ${i} mismatch`);
    }
  }

  // 4. Spatial cases cover 5 kernels, descreen=40, USM, and combined pipeline.
  assert.equal(doc.spatialInput.width, 32);
  assert.equal(doc.spatialInput.height, 32);
  assert.equal(doc.spatialInput.rgbaHex.length, 32 * 32 * 8);

  const spatialById = new Map(doc.spatialCases.map((entry) => [entry.id, entry]));
  for (const id of [
    'resample_lanczos3_16x16',
    'resample_spline36_16x16',
    'resample_mitchell_16x16',
    'resample_bicubic_16x16',
    'resample_bilinear_16x16',
    'descreen_40_32x32',
    'usm_100_1p2_4_32x32',
    'descreen40_spline36_usm_16x16',
  ]) {
    const entry = spatialById.get(id);
    assert.ok(entry, `missing spatialCase ${id}`);
    assert.equal(
      entry.rgbaHex.length,
      entry.targetWidth * entry.targetHeight * 8,
      `${id} hex length mismatch`,
    );
  }

  // Premultiplied alpha edge safety: bilinear downscale of row 30 (A=32, B=60) + row 31 (A=0, B=255)
  // must NOT bleed row 31's hidden magenta blue=255 into the bottom output row.
  const bilinearBytes = hexToRgbaBytes(spatialById.get('resample_bilinear_16x16').rgbaHex);
  const bottomRowOffset = 15 * 16 * 4;
  assert.ok(
    bilinearBytes[bottomRowOffset + 2] < 100,
    `transparent magenta leaked into bilinear bottom edge: B=${bilinearBytes[bottomRowOffset + 2]}`,
  );

  // Opaque interior parity between golden 1D separable USM and WebGLFilterRenderer.applyCpuUnsharpMask.
  const srcBytes = hexToRgbaBytes(doc.spatialInput.rgbaHex);
  const cpuUsm = new Uint8ClampedArray(srcBytes);
  applyCpuUnsharpMask(cpuUsm, 32, 32, 100, 1.2, 4);
  const goldenUsm = hexToRgbaBytes(spatialById.get('usm_100_1p2_4_32x32').rgbaHex);
  for (let y = 0; y < 24; y += 1) {
    for (let x = 0; x < 32; x += 1) {
      const off = (y * 32 + x) * 4;
      for (let c = 0; c < 4; c += 1) {
        assert.ok(
          Math.abs(goldenUsm[off + c] - cpuUsm[off + c]) <= 1,
          `opaque USM mismatch at (${x},${y}) ch=${c}: golden=${goldenUsm[off + c]} cpu=${cpuUsm[off + c]}`,
        );
      }
    }
  }

  // 5. Scale-adaptive cases cover canonical downscale ratios, area kernel, and fixed control.
  assert.ok(Array.isArray(doc.scaleAdaptiveCases) && doc.scaleAdaptiveCases.length >= 10);
  const { resolveScaleAdaptiveSpatial } = await loadFilterTypes();
  const { runSpatialPipeline } = require('./export-filter-golden.cjs');
  const adaptiveById = new Map(doc.scaleAdaptiveCases.map((entry) => [entry.id, entry]));
  for (const requiredId of [
    'adaptive_r100_1200x1600',
    'adaptive_r088_1280x1706',
    'adaptive_r070_1000x1000',
    'adaptive_r047_2400x3200',
    'adaptive_r030_1000x1000',
    'adaptive_r020_2400x3200',
    'raster_adaptive_r100_32x32',
    'raster_adaptive_area_16x16',
    'raster_fixed_r100_32x32',
  ]) {
    assert.ok(adaptiveById.has(requiredId), `missing scaleAdaptiveCase ${requiredId}`);
  }
  for (const entry of doc.scaleAdaptiveCases) {
    const actual = resolveScaleAdaptiveSpatial(
      entry.srcW,
      entry.srcH,
      entry.dstW,
      entry.dstH,
      entry.descreen,
      entry.usmAmount,
      entry.scaleAdaptive,
    );
    assert.ok(Math.abs(actual.effSigma - entry.expectedEffSigma) < 1e-6, `${entry.id} effSigma drift`);
    assert.equal(actual.hasDescreen, entry.expectedHasDescreen, `${entry.id} hasDescreen drift`);
    assert.equal(actual.effUSM, entry.expectedEffUSM, `${entry.id} effUSM drift`);
    if (entry.rgbaHex) {
      const antiMoire = {
        enabled: true,
        interpolation: entry.interpolation,
        descreen: entry.descreen,
        scaleAdaptive: entry.scaleAdaptive,
        dotKeep: false,
        sharpenEnabled: entry.usmAmount > 0,
        sharpenAmount: entry.usmAmount,
        sharpenRadius: entry.usmRadius,
        sharpenThreshold: entry.usmThreshold,
      };
      const computed = runSpatialPipeline(
        srcBytes,
        entry.srcW,
        entry.srcH,
        entry.dstW,
        entry.dstH,
        antiMoire,
        resolveScaleAdaptiveSpatial,
      );
      const expectedBytes = hexToRgbaBytes(entry.rgbaHex);
      assert.deepEqual(computed, expectedBytes, `${entry.id} raster mismatch`);
    }
  }
  // r=1.00 adaptive must produce bit-exact identity against spatialInput.
  assert.equal(adaptiveById.get('raster_adaptive_r100_32x32').rgbaHex, doc.spatialInput.rgbaHex);
});

test('reader filter: resolveScaleAdaptiveSpatial, :fixed signature, Area kernel, and Canvas2D target-space sigma', async () => {
  const fs = require('node:fs');
  const {
    resolveScaleAdaptiveSpatial,
    getMangaFilterSignature,
    MANGA_FILTER_PRESETS,
    sanitizeMangaFilter,
  } = await loadFilterTypes();
  const { resolveCanvas2DDescreenSigma, WebGLFilterRendererImpl } = await loadRenderer();

  // Signature backward compatibility: adaptive keeps 8-part am:..., fixed appends :fixed.
  assert.equal(getMangaFilterSignature(MANGA_FILTER_PRESETS.antiMoire.filter), 'am:lanczos3:25:0:1:45:1.2:4');
  assert.equal(
    getMangaFilterSignature(MANGA_FILTER_PRESETS.strongDescreen.filter),
    'am:mitchell:55:0:1:35:1.4:6:fixed|lv:4:96:50:0:100',
  );
  const fixedCustom = sanitizeMangaFilter({
    antiMoire: { enabled: true, interpolation: 'area', descreen: 25, scaleAdaptive: false, sharpenEnabled: true, sharpenAmount: 40 },
  });
  assert.match(getMangaFilterSignature(fixedCustom), /^am:area:25:0:1:40:1\.2:4:fixed$/);

  // Both numeric and object overload forms must match identically.
  const numR047 = resolveScaleAdaptiveSpatial(2400, 3200, 1128, 1504, 25, 40, true);
  const objR047 = resolveScaleAdaptiveSpatial(2400, 3200, 1128, 1504, {
    enabled: true,
    descreen: 25,
    sharpenEnabled: true,
    sharpenAmount: 40,
    scaleAdaptive: true,
  });
  assert.deepEqual(numR047, objR047);
  assert.ok(Math.abs(numR047.effSigma * numR047.scaleRatio - 0.42) < 1e-6);
  assert.equal(numR047.hasDescreen, true);
  assert.equal(numR047.effUSM, 40);

  // Near 1:1 (r >= 0.85) completely bypasses descreen & USM.
  const r100 = resolveScaleAdaptiveSpatial(1200, 1600, 1200, 1600, 25, 40, true);
  assert.equal(r100.alpha, 0);
  assert.equal(r100.effSigma, 0);
  assert.equal(r100.hasDescreen, false);
  assert.equal(r100.effUSM, 0);

  // Transition point r = 0.80 produces raw effSigma = 0.0875 < 0.30 -> Pass 1 skipped.
  const r080 = resolveScaleAdaptiveSpatial(1000, 1000, 800, 800, 25, 40, true);
  assert.equal(r080.hasDescreen, false);
  assert.equal(r080.effSigma, 0);
  assert.equal(r080.effUSM, Math.round(40 * ((0.85 - 0.80) / 0.30)));

  // Fixed mode preserves legacy formula even at r = 1.00.
  const fixedR100 = resolveScaleAdaptiveSpatial(1200, 1600, 1200, 1600, 25, 40, false);
  assert.equal(fixedR100.hasDescreen, true);
  assert.ok(Math.abs(fixedR100.effSigma - 0.90) < 1e-9);
  assert.equal(fixedR100.effUSM, 40);

  // Canvas2D target-space sigma projection (`effSigma * r`, skip when < 0.25).
  const adaptiveAm = sanitizeMangaFilter({
    antiMoire: { enabled: true, interpolation: 'mitchell', descreen: 25, scaleAdaptive: true, sharpenEnabled: true, sharpenAmount: 40 },
  }).antiMoire;
  assert.equal(resolveCanvas2DDescreenSigma(1200, 1600, 1200, 1600, adaptiveAm), 0);
  assert.equal(resolveCanvas2DDescreenSigma(1000, 1000, 700, 700, adaptiveAm), 0);
  const c2d047 = resolveCanvas2DDescreenSigma(2400, 3200, 1128, 1504, adaptiveAm);
  assert.ok(Math.abs(c2d047 - 0.42) < 1e-6, `expected Canvas2D target sigma 0.42, got ${c2d047}`);
  assert.equal(resolveCanvas2DDescreenSigma(2400, 3200, 480, 640, adaptiveAm), 0);

  // Verify Canvas2D fallback at r = 1.00 leaves crisp 1px black line untouched (0 LSB drift).
  const originalOffscreen = globalThis.OffscreenCanvas;
  const w = 16;
  const h = 16;
  const linePixels = new Uint8ClampedArray(w * h * 4);
  for (let i = 0; i < w * h; i += 1) {
    const x = i % w;
    const v = x === 8 ? 0 : 255;
    linePixels[i * 4] = v;
    linePixels[i * 4 + 1] = v;
    linePixels[i * 4 + 2] = v;
    linePixels[i * 4 + 3] = 255;
  }
  let capturedPixels = null;
  class MockCanvas2D {
    constructor(width, height) {
      this.width = width;
      this.height = height;
      this._buf = new Uint8ClampedArray(linePixels);
    }
    getContext(kind) {
      if (kind === 'webgl2') return null;
      return {
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        drawImage() {},
        getImageData: () => ({ data: new Uint8ClampedArray(this._buf) }),
        putImageData: (imgData) => {
          capturedPixels = new Uint8ClampedArray(imgData.data);
        },
        createImageData: (cw, ch) => ({ data: new Uint8ClampedArray(cw * ch * 4) }),
      };
    }
    convertToBlob() {
      return Promise.resolve(new Blob([new Uint8Array([1, 2, 3])], { type: 'image/webp' }));
    }
  }
  globalThis.OffscreenCanvas = MockCanvas2D;
  try {
    const renderer = new WebGLFilterRendererImpl();
    const res = await renderer.render({
      source: { width: w, height: h },
      sourceWidth: w,
      sourceHeight: h,
      targetWidth: w,
      targetHeight: h,
      mangaFilter: sanitizeMangaFilter({ antiMoire: adaptiveAm }),
      customFilter: {},
    });
    assert.equal(res.renderer, 'canvas2d');
    assert.deepEqual(capturedPixels, linePixels, 'Canvas2D r=1.00 adaptive must be 0-LSB identity');
  } finally {
    globalThis.OffscreenCanvas = originalOffscreen;
  }

  // GLSL & UI wiring checks for Area kernel (mode == 5) and scaleAdaptive toggle.
  const rendererSrc = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/WebGLFilterRenderer.ts'),
    'utf8',
  );
  assert.match(rendererSrc, /if\s*\(mode\s*==\s*5\)/);
  assert.match(rendererSrc, /case\s+'area':\s*return\s+5/);
  assert.match(rendererSrc, /resolveCanvas2DDescreenSigma/);

  const settingsSrc = fs.readFileSync(
    path.join(__dirname, '..', 'web/reader/host/MangaFilterSettings.tsx'),
    'utf8',
  );
  assert.match(settingsSrc, /value:\s*'area'/);
  assert.match(settingsSrc, /scaleAdaptive/);
});

// ---------------------------------------------------------------------------
// M2-P1-Quality: B4 Furigana micro-doublet, knife-edge W_10_90, anti-halo,
// 800x3600 WebGL tiled seam (maxTextureSize=1536 vs 4096), and 200 odd-prime
// geometry parity (fixed seed 0x4D415031).
// ---------------------------------------------------------------------------

function clampIntJs(v, lo, hi) {
  return v < lo ? lo : v > hi ? hi : v;
}

function roundClampU8Js(v) {
  if (!Number.isFinite(v) || v <= 0) return 0;
  if (v >= 255) return 255;
  return Math.round(v);
}

function buildExtendedB4ZoneAChartJs(w, h) {
  const rgba = new Uint8Array(w * h * 4);
  const fillRect = (x0, y0, x1, y1, val) => {
    const cx0 = clampIntJs(x0, 0, w);
    const cx1 = clampIntJs(x1, 0, w);
    const cy0 = clampIntJs(y0, 0, h);
    const cy1 = clampIntJs(y1, 0, h);
    for (let y = cy0; y < cy1; y += 1) {
      let off = (y * w + cx0) * 4;
      for (let x = cx0; x < cx1; x += 1) {
        rgba[off] = val;
        rgba[off + 1] = val;
        rgba[off + 2] = val;
        rgba[off + 3] = 255;
        off += 4;
      }
    }
  };
  fillRect(0, 0, w, h, 255);

  const combos = [
    [1, 2],
    [1, 3],
    [2, 2],
    [2, 3],
  ];
  const rows = [
    { bg: 255, horizontal: false, tag: 'w255_V' },
    { bg: 255, horizontal: true, tag: 'w255_H' },
    { bg: 232, horizontal: false, tag: 'g232_V' },
    { bg: 232, horizontal: true, tag: 'g232_H' },
  ];

  const margin = 24;
  const gridH = Math.floor((h * 5) / 8);
  const cellW = Math.floor((w - 2 * margin) / 4);
  const cellH = Math.floor((gridH - margin) / 4);
  const doublets = [];

  for (let ri = 0; ri < rows.length; ri += 1) {
    const rcfg = rows[ri];
    for (let ci = 0; ci < combos.length; ci += 1) {
      const [sw, gap] = combos[ci];
      const x0 = margin + ci * cellW + 8;
      const y0 = margin + ri * cellH + 8;
      const x1 = margin + (ci + 1) * cellW - 8;
      const y1 = margin + (ri + 1) * cellH - 8;
      fillRect(x0, y0, x1, y1, rcfg.bg);

      const totalSpan = sw * 2 + gap;
      if (!rcfg.horizontal) {
        const sx1 = x0 + Math.floor((x1 - x0 - totalSpan) / 2);
        const sx2 = sx1 + sw + gap;
        const syStart = y0 + 16;
        const syEnd = y1 - 16;
        fillRect(sx1, syStart, sx1 + sw, syEnd, 0);
        fillRect(sx2, syStart, sx2 + sw, syEnd, 0);
        doublets.push({
          name: `${rcfg.tag}_${sw}px_g${gap}`,
          bg: rcfg.bg,
          strokeW: sw,
          gap,
          horizontal: false,
          stroke1Pos: sx1 + sw * 0.5,
          stroke2Pos: sx2 + sw * 0.5,
          valleyPos: sx1 + sw + gap * 0.5,
          spanStart: syStart + 8,
          spanEnd: syEnd - 8,
        });
      } else {
        const sy1 = y0 + Math.floor((y1 - y0 - totalSpan) / 2);
        const sy2 = sy1 + sw + gap;
        const sxStart = x0 + 16;
        const sxEnd = x1 - 16;
        fillRect(sxStart, sy1, sxEnd, sy1 + sw, 0);
        fillRect(sxStart, sy2, sxEnd, sy2 + sw, 0);
        doublets.push({
          name: `${rcfg.tag}_${sw}px_g${gap}`,
          bg: rcfg.bg,
          strokeW: sw,
          gap,
          horizontal: true,
          stroke1Pos: sy1 + sw * 0.5,
          stroke2Pos: sy2 + sw * 0.5,
          valleyPos: sy1 + sw + gap * 0.5,
          spanStart: sxStart + 8,
          spanEnd: sxEnd - 8,
        });
      }
    }
  }

  const edgeTop = gridH + 16;
  const edgeBot = h - margin;
  const edgeCellW = Math.floor((w - 2 * margin) / 4);
  const edgeDefs = [
    { name: 'edge_0_255_V', lo: 0, hi: 255, horizontal: false, slant: 0.0 },
    { name: 'edge_32_224_V', lo: 32, hi: 224, horizontal: false, slant: 1.0 / 16.0 },
    { name: 'edge_0_255_H', lo: 0, hi: 255, horizontal: true, slant: 0.0 },
    { name: 'edge_32_224_H', lo: 32, hi: 224, horizontal: true, slant: 1.0 / 16.0 },
  ];
  const edges = [];
  for (let i = 0; i < edgeDefs.length; i += 1) {
    const ed = edgeDefs[i];
    const x0 = margin + i * edgeCellW + 8;
    const x1 = margin + (i + 1) * edgeCellW - 8;
    if (!ed.horizontal) {
      const midX = (x0 + x1) * 0.5;
      const span0 = edgeTop + 16;
      const span1 = edgeBot - 16;
      for (let y = edgeTop; y < edgeBot; y += 1) {
        const ex = midX + ed.slant * (y - span0);
        for (let x = x0; x < x1; x += 1) {
          const v = x + 0.5 < ex ? ed.lo : ed.hi;
          const off = (y * w + x) * 4;
          rgba[off] = v;
          rgba[off + 1] = v;
          rgba[off + 2] = v;
          rgba[off + 3] = 255;
        }
      }
      edges.push({ ...ed, edgePos: midX, spanStart: span0, spanEnd: span1 });
    } else {
      const midY = (edgeTop + edgeBot) * 0.5;
      const span0 = x0 + 16;
      const span1 = x1 - 16;
      for (let y = edgeTop; y < edgeBot; y += 1) {
        for (let x = x0; x < x1; x += 1) {
          const ey = midY + ed.slant * (x - span0);
          const v = y + 0.5 < ey ? ed.lo : ed.hi;
          const off = (y * w + x) * 4;
          rgba[off] = v;
          rgba[off + 1] = v;
          rgba[off + 2] = v;
          rgba[off + 3] = 255;
        }
      }
      edges.push({ ...ed, edgePos: midY, spanStart: span0, spanEnd: span1 });
    }
  }
  return { rgba, doublets, edges };
}

function sampleLumaRgbaJs(rgba, w, x, y) {
  const off = (y * w + x) * 4;
  return 0.2126 * rgba[off] + 0.7152 * rgba[off + 1] + 0.0722 * rgba[off + 2];
}

function measureFuriganaValleyModulationJs(rgba, w, h, sp, scaleX, scaleY) {
  const scaleCross = sp.horizontal ? scaleY : scaleX;
  const scaleAlong = sp.horizontal ? scaleX : scaleY;
  const maxCross = (sp.horizontal ? h : w) - 1;
  const maxAlong = (sp.horizontal ? w : h) - 1;

  const a0 = clampIntJs(Math.ceil(sp.spanStart * scaleAlong) + 2, 0, maxAlong);
  const a1 = clampIntJs(Math.floor(sp.spanEnd * scaleAlong) - 2, a0 + 1, maxAlong + 1);
  if (a1 <= a0) return 0;

  const c1 = sp.stroke1Pos * scaleCross;
  const c2 = sp.stroke2Pos * scaleCross;
  const pitchDst = Math.abs(c2 - c1);
  const winHalf = Math.ceil(pitchDst) + 4;
  const midDst = Math.round(sp.valleyPos * scaleCross);
  const p0 = clampIntJs(midDst - winHalf, 0, maxCross);
  const p1 = clampIntJs(midDst + winHalf, p0 + 2, maxCross);
  const profile = new Float64Array(p1 - p0 + 1);

  for (let i = 0; i < profile.length; i += 1) {
    const pos = p0 + i;
    let sum = 0;
    for (let a = a0; a < a1; a += 1) {
      sum += sp.horizontal ? sampleLumaRgbaJs(rgba, w, a, pos) : sampleLumaRgbaJs(rgba, w, pos, a);
    }
    profile[i] = sum / (a1 - a0);
  }

  const searchRad = Math.max(1, Math.ceil(pitchDst * 0.42));
  let idx1Center = clampIntJs(Math.round(c1 - 0.5) - p0, 0, profile.length - 1);
  let idx2Center = clampIntJs(Math.round(c2 - 0.5) - p0, 0, profile.length - 1);
  if (idx2Center <= idx1Center + 1) {
    idx1Center = clampIntJs(Math.floor(c1 - 0.5) - p0, 0, profile.length - 2);
    idx2Center = clampIntJs(Math.ceil(c2 - 0.5) - p0, idx1Center + 2, profile.length - 1);
  }

  let minIdx1 = idx1Center;
  let minVal1 = 256;
  for (let i = Math.max(0, idx1Center - searchRad); i <= Math.min(idx2Center - 1, idx1Center + searchRad); i += 1) {
    if (profile[i] < minVal1) {
      minVal1 = profile[i];
      minIdx1 = i;
    }
  }
  let minIdx2 = idx2Center;
  let minVal2 = 256;
  for (let i = Math.max(minIdx1 + 1, idx2Center - searchRad); i <= Math.min(profile.length - 1, idx2Center + searchRad); i += 1) {
    if (profile[i] < minVal2) {
      minVal2 = profile[i];
      minIdx2 = i;
    }
  }
  if (minIdx2 <= minIdx1 + 1) return 0;
  let valleyVal = -1;
  for (let i = minIdx1 + 1; i < minIdx2; i += 1) {
    if (profile[i] > valleyVal) valleyVal = profile[i];
  }
  const iCore = 0.5 * (minVal1 + minVal2);
  return (valleyVal - iCore) / Math.max(1, sp.bg - iCore);
}

function measureKnifeEdgeJs(rgba, w, h, ed, scaleX, scaleY) {
  const scaleCross = ed.horizontal ? scaleY : scaleX;
  const scaleAlong = ed.horizontal ? scaleX : scaleY;
  const maxCross = (ed.horizontal ? h : w) - 1;
  const maxAlong = (ed.horizontal ? w : h) - 1;
  const a0 = clampIntJs(Math.ceil(ed.spanStart * scaleAlong) + 4, 0, maxAlong);
  const a1 = clampIntJs(Math.floor(ed.spanEnd * scaleAlong) - 4, a0 + 1, maxAlong + 1);
  const lvl10 = ed.lo + 0.1 * (ed.hi - ed.lo);
  const lvl90 = ed.lo + 0.9 * (ed.hi - ed.lo);

  const m = { w1090: 99, overshoot: 0, undershoot: 0, outerOvershoot: 0, outerUndershoot: 0 };
  if (Math.abs(ed.slant) > 1e-6) {
    const oversample = 8;
    const halfRange = 12;
    const numBins = halfRange * 2 * oversample;
    const binSum = new Float64Array(numBins);
    const binCnt = new Int32Array(numBins);
    const cosTheta = 1.0 / Math.hypot(1.0, ed.slant * (scaleCross / scaleAlong));

    for (let a = a0; a < a1; a += 1) {
      const srcAlong = (a + 0.5) / scaleAlong;
      const edgeCrossDst = (ed.edgePos + ed.slant * (srcAlong - ed.spanStart)) * scaleCross;
      const cMin = clampIntJs(Math.floor(edgeCrossDst) - halfRange, 0, maxCross);
      const cMax = clampIntJs(Math.ceil(edgeCrossDst) + halfRange, cMin, maxCross);
      for (let c = cMin; c <= cMax; c += 1) {
        const v = ed.horizontal ? sampleLumaRgbaJs(rgba, w, a, c) : sampleLumaRgbaJs(rgba, w, c, a);
        const dist = (c + 0.5 - edgeCrossDst) * cosTheta;
        const binIdx = Math.floor((dist + halfRange) * oversample);
        if (binIdx >= 0 && binIdx < numBins) {
          binSum[binIdx] += v;
          binCnt[binIdx] += 1;
        }
      }
    }

    const pts = [];
    for (let i = 0; i < numBins; i += 1) {
      if (binCnt[i] > 0) {
        const d = (i + 0.5) / oversample - halfRange;
        const v = binSum[i] / binCnt[i];
        pts.push({ d, v });
        if (v - ed.hi > m.overshoot) m.overshoot = v - ed.hi;
        if (ed.lo - v > m.undershoot) m.undershoot = ed.lo - v;
        if (Math.abs(d) >= 2.0) {
          if (v - ed.hi > m.outerOvershoot) m.outerOvershoot = v - ed.hi;
          if (ed.lo - v > m.outerUndershoot) m.outerUndershoot = ed.lo - v;
        }
      }
    }
    let x10 = NaN;
    let x90 = NaN;
    for (let i = 0; i + 1 < pts.length; i += 1) {
      if (Number.isNaN(x10) && pts[i].v <= lvl10 && pts[i + 1].v >= lvl10 && pts[i + 1].v > pts[i].v) {
        x10 = pts[i].d + ((lvl10 - pts[i].v) / (pts[i + 1].v - pts[i].v)) * (pts[i + 1].d - pts[i].d);
      }
      if (Number.isNaN(x90) && pts[i].v <= lvl90 && pts[i + 1].v >= lvl90 && pts[i + 1].v > pts[i].v) {
        x90 = pts[i].d + ((lvl90 - pts[i].v) / (pts[i + 1].v - pts[i].v)) * (pts[i + 1].d - pts[i].d);
      }
    }
    if (!Number.isNaN(x10) && !Number.isNaN(x90)) m.w1090 = Math.abs(x90 - x10);
    return m;
  }

  const edgeDst = ed.edgePos * scaleCross;
  const cMin = clampIntJs(Math.floor(edgeDst) - 16, 0, maxCross);
  const cMax = clampIntJs(Math.ceil(edgeDst) + 16, cMin + 4, maxCross);
  const profile = new Float64Array(cMax - cMin + 1);
  for (let i = 0; i < profile.length; i += 1) {
    const pos = cMin + i;
    let sum = 0;
    for (let a = a0; a < a1; a += 1) {
      sum += ed.horizontal ? sampleLumaRgbaJs(rgba, w, a, pos) : sampleLumaRgbaJs(rgba, w, pos, a);
    }
    profile[i] = sum / (a1 - a0);
    if (profile[i] - ed.hi > m.overshoot) m.overshoot = profile[i] - ed.hi;
    if (ed.lo - profile[i] > m.undershoot) m.undershoot = ed.lo - profile[i];
  }
  let x10 = NaN;
  let x90 = NaN;
  for (let i = 0; i + 1 < profile.length; i += 1) {
    if (Number.isNaN(x10) && profile[i] <= lvl10 && profile[i + 1] >= lvl10 && profile[i + 1] > profile[i]) {
      x10 = i + (lvl10 - profile[i]) / (profile[i + 1] - profile[i]);
    }
    if (Number.isNaN(x90) && profile[i] <= lvl90 && profile[i + 1] >= lvl90 && profile[i + 1] > profile[i]) {
      x90 = i + (lvl90 - profile[i]) / (profile[i + 1] - profile[i]);
    }
  }
  if (!Number.isNaN(x10) && !Number.isNaN(x90)) m.w1090 = Math.abs(x90 - x10);
  return m;
}

// Mirrors WebGLFilterRenderer.ts tiled loop (renderTile) using computeWebGLTilePlan
// so Node tests verify exact GPU tile-boundary math (uSrcOriginX/Y, uTargetOriginX/Y,
// TILE_OVERLAP=16, descreen, resample, sharpen) without requiring a headless GPU.
function runWebGLTiledSpatialJs(
  srcRgba,
  sourceWidth,
  sourceHeight,
  targetWidth,
  targetHeight,
  mangaFilter,
  maxTextureSize,
  helpers,
) {
  const {
    computeWebGLTilePlan,
    resolveScaleAdaptiveSpatial,
    descreenRgbaBySigma,
    usmSharpenRgba,
    evalAxisWeight,
    computeAxisRadius,
  } = helpers;
  const TILE_OVERLAP = 16;
  const plan = computeWebGLTilePlan(
    sourceWidth,
    sourceHeight,
    targetWidth,
    targetHeight,
    mangaFilter,
    maxTextureSize,
  );
  assert.equal(plan.fitsTileLimit, true, `tile plan must fit maxTextureSize=${maxTextureSize}`);

  const spatial = resolveScaleAdaptiveSpatial(
    sourceWidth,
    sourceHeight,
    targetWidth,
    targetHeight,
    mangaFilter.antiMoire,
  );
  const descreenEnabled = mangaFilter.antiMoire.enabled && spatial.hasDescreen && spatial.effSigma >= 0.30;
  const sharpenEnabled = mangaFilter.antiMoire.enabled && mangaFilter.antiMoire.sharpenEnabled && spatial.effUSM > 0;
  const mode = mangaFilter.antiMoire.interpolation || 'lanczos3';

  const output = new Uint8Array(targetWidth * targetHeight * 4);
  let tileCount = 0;

  for (let coreY = 0; coreY < targetHeight; coreY += plan.maxCoreHeight) {
    const coreY1 = Math.min(targetHeight, coreY + plan.maxCoreHeight);
    for (let coreX = 0; coreX < targetWidth; coreX += plan.maxCoreWidth) {
      const coreX1 = Math.min(targetWidth, coreX + plan.maxCoreWidth);
      tileCount += 1;

      const expandedX0 = Math.max(0, coreX - plan.padTargetX);
      const expandedY0 = Math.max(0, coreY - plan.padTargetY);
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
      const regionW = sourceX1 - sourceX0;
      const regionH = sourceY1 - sourceY0;

      // Crop source tile matching uploadSource().
      let cur = new Uint8Array(regionW * regionH * 4);
      for (let ry = 0; ry < regionH; ry += 1) {
        const sOff = ((sourceY0 + ry) * sourceWidth + sourceX0) * 4;
        cur.set(srcRgba.subarray(sOff, sOff + regionW * 4), ry * regionW * 4);
      }

      if (descreenEnabled) {
        cur = descreenRgbaBySigma(cur, regionW, regionH, spatial.effSigma);
      }

      if (plan.needsResample) {
        const ratioX = Math.max(1.0, plan.scaleX);
        const radX = computeAxisRadius(plan.scaleX, mode);
        const horiz = new Float64Array(expandedWidth * regionH * 4);
        for (let ry = 0; ry < regionH; ry += 1) {
          for (let ox = 0; ox < expandedWidth; ox += 1) {
            const gx = expandedX0 + ox + 0.5;
            const srcX = gx * plan.scaleX - sourceX0;
            const baseIdx = Math.floor(srcX);
            const base = baseIdx + 0.5;
            let accR = 0;
            let accG = 0;
            let accB = 0;
            let accA = 0;
            let wSum = 0;
            for (let k = -radX; k <= radX; k += 1) {
              const wt = evalAxisWeight(base + k, srcX, plan.scaleX, ratioX, mode);
              if (Math.abs(wt) < 1e-7) continue;
              const sx = clampIntJs(baseIdx + k, 0, regionW - 1);
              const sOff = (ry * regionW + sx) * 4;
              const a = cur[sOff + 3] / 255;
              accR += (cur[sOff] / 255) * a * wt;
              accG += (cur[sOff + 1] / 255) * a * wt;
              accB += (cur[sOff + 2] / 255) * a * wt;
              accA += a * wt;
              wSum += wt;
            }
            const dOff = (ry * expandedWidth + ox) * 4;
            if (Math.abs(wSum) > 1e-6) {
              const outA = accA / wSum;
              if (outA > 1e-5) {
                horiz[dOff] = accR / wSum / outA;
                horiz[dOff + 1] = accG / wSum / outA;
                horiz[dOff + 2] = accB / wSum / outA;
                horiz[dOff + 3] = outA;
              }
            }
          }
        }
        const ratioY = Math.max(1.0, plan.scaleY);
        const radY = computeAxisRadius(plan.scaleY, mode);
        const resampled = new Uint8Array(expandedWidth * expandedHeight * 4);
        for (let oy = 0; oy < expandedHeight; oy += 1) {
          const gy = expandedY0 + oy + 0.5;
          const srcY = gy * plan.scaleY - sourceY0;
          const baseIdx = Math.floor(srcY);
          const base = baseIdx + 0.5;
          for (let ox = 0; ox < expandedWidth; ox += 1) {
            let accR = 0;
            let accG = 0;
            let accB = 0;
            let accA = 0;
            let wSum = 0;
            for (let k = -radY; k <= radY; k += 1) {
              const wt = evalAxisWeight(base + k, srcY, plan.scaleY, ratioY, mode);
              if (Math.abs(wt) < 1e-7) continue;
              const sy = clampIntJs(baseIdx + k, 0, regionH - 1);
              const sOff = (sy * expandedWidth + ox) * 4;
              const a = horiz[sOff + 3];
              accR += horiz[sOff] * a * wt;
              accG += horiz[sOff + 1] * a * wt;
              accB += horiz[sOff + 2] * a * wt;
              accA += a * wt;
              wSum += wt;
            }
            const dOff = (oy * expandedWidth + ox) * 4;
            if (Math.abs(wSum) > 1e-6) {
              const outA = accA / wSum;
              if (outA > 1e-5) {
                resampled[dOff] = roundClampU8Js((accR / wSum / outA) * 255);
                resampled[dOff + 1] = roundClampU8Js((accG / wSum / outA) * 255);
                resampled[dOff + 2] = roundClampU8Js((accB / wSum / outA) * 255);
                resampled[dOff + 3] = roundClampU8Js(outA * 255);
              }
            }
          }
        }
        cur = resampled;
      }

      if (sharpenEnabled) {
        cur = usmSharpenRgba(
          cur,
          expandedWidth,
          expandedHeight,
          spatial.effUSM,
          mangaFilter.antiMoire.sharpenRadius,
          mangaFilter.antiMoire.sharpenThreshold,
        );
      }

      const coreW = coreX1 - coreX;
      for (let y = coreY; y < coreY1; y += 1) {
        const srcRow = (y - expandedY0) * expandedWidth + (coreX - expandedX0);
        const dstRow = y * targetWidth + coreX;
        output.set(cur.subarray(srcRow * 4, (srcRow + coreW) * 4), dstRow * 4);
      }
    }
  }
  return { output, tileCount, plan };
}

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
