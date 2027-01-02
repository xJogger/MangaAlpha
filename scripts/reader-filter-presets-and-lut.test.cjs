'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const {
  LEVEL_LIMITS,
  PAGE_SCALE,
  READING_MODE,
  MAX_DIMENSION,
  MAX_PIXELS,
  loadFilterTypes,
  loadRenderer,
  computeSize,
  assertBudget,
  clamp01,
  rgbToHsvRef,
  hsvToRgbRef,
  hsvEffectRef,
  assertClose,
} = require('./helpers/reader-filter-test-helpers.cjs');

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
