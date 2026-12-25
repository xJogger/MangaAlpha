/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/**
 * Pure TypeScript description of the NeeView-inspired manga filter stack.
 *
 * This module is intentionally free of DOM/React imports so it can be unit
 * tested directly by Node (type stripping) and shared by the settings UI.
 */

// INVARIANT(§6.7)

export type ResizeInterpolationMode = 'lanczos3' | 'spline36' | 'mitchell' | 'bicubic' | 'bilinear' | 'area';

export interface ReaderAntiMoireFilter {
    enabled: boolean;
    interpolation: ResizeInterpolationMode;
    /** Low-pass descreen strength, 0..100. */
    descreen: number;
    /** Scale descreen & USM adaptively by downscale ratio (0 when r >= 0.85). */
    scaleAdaptive?: boolean;
    /** Keep source pixels 1:1 when the display size reaches the source size. */
    dotKeep: boolean;
    sharpenEnabled: boolean;
    /** USM amount, 0..200 (percent). */
    sharpenAmount: number;
    /** USM gaussian radius, 0.3..3.0 px. */
    sharpenRadius: number;
    /** USM edge-protection threshold, 0..20 (8-bit luma delta). */
    sharpenThreshold: number;
}

export interface ReaderLevelFilter {
    enabled: boolean;
    /** Input black point, 0..95 (%). */
    black: number;
    /** Input white point, 5..100 (%), always >= black + 5. */
    white: number;
    /** Midtone bias, 5..95 (%). */
    center: number;
    /** Output black point, 0..95 (%). */
    minimum: number;
    /** Output white point, 5..100 (%), always >= minimum + 1. */
    maximum: number;
}

export interface ReaderMonochromeFilter {
    enabled: boolean;
    /** Blend amount, 0..100. */
    intensity: number;
    /** BT.709 luminance tint, #RRGGBB. */
    tintColor: string;
}

export interface ReaderColorToneFilter {
    enabled: boolean;
    darkColor: string;
    lightColor: string;
    /** 0..100. */
    toneAmount: number;
    /** 0..100. */
    desaturation: number;
}

export interface ReaderHsvFilter {
    enabled: boolean;
    /** -180..180 degrees. */
    hue: number;
    /** -100..100. */
    saturation: number;
    /** -100..100. */
    value: number;
}

export interface ReaderColorSelectFilter {
    enabled: boolean;
    /** 0..360 degrees. */
    hue: number;
    /** 0..100 (percent of the hue wheel). */
    range: number;
    /**
     * 1..20 falloff curve, representing `0.01..0.20` after the mandatory
     * `/ 100` conversion shared by the GPU and CPU implementations.
     */
    curve: number;
}

export interface ReaderMangaFilter {
    antiMoire: ReaderAntiMoireFilter;
    level: ReaderLevelFilter;
    monochrome: ReaderMonochromeFilter;
    colorTone: ReaderColorToneFilter;
    hsv: ReaderHsvFilter;
    colorSelect: ReaderColorSelectFilter;
}

/**
 * Structural subset of the upstream `ReaderCustomFilter`. `rgba` stays a DOM
 * overlay and intentionally never participates in the baked filter signature.
 */
export type ReaderCustomFilterLike = {
    mangaFilter?: ReaderMangaFilter;
    brightness?: { value: number; enabled: boolean };
    contrast?: { value: number; enabled: boolean };
    saturate?: { value: number; enabled: boolean };
    hue?: { value: number; enabled: boolean };
    sepia?: boolean;
    grayscale?: boolean;
    invert?: boolean;
};

export interface MangaFilterPreset {
    id: MangaFilterPresetId;
    label: string;
    description?: string;
    filter: ReaderMangaFilter;
}

export type MangaFilterPresetId =
    | 'reset'
    | 'pureAntiMoire'
    | 'antiMoire'
    | 'strongDescreen'
    | 'bwClean'
    | 'warmPaper'
    | 'nightSoft';

const INTERPOLATIONS: ResizeInterpolationMode[] = ['lanczos3', 'spline36', 'mitchell', 'bicubic', 'bilinear', 'area'];

export const MANGA_FILTER_LIMITS = {
    antiMoire: {
        descreen: { min: 0, max: 100, step: 1 },
        sharpenAmount: { min: 0, max: 200, step: 1 },
        sharpenRadius: { min: 0.3, max: 3, step: 0.1 },
        sharpenThreshold: { min: 0, max: 20, step: 1 },
    },
    level: {
        black: { min: 0, max: 95, step: 1 },
        white: { min: 5, max: 100, step: 1 },
        center: { min: 5, max: 95, step: 1 },
        minimum: { min: 0, max: 95, step: 1 },
        maximum: { min: 5, max: 100, step: 1 },
    },
    monochrome: {
        intensity: { min: 0, max: 100, step: 1 },
    },
    colorTone: {
        toneAmount: { min: 0, max: 100, step: 1 },
        desaturation: { min: 0, max: 100, step: 1 },
    },
    hsv: {
        hue: { min: -180, max: 180, step: 1 },
        saturation: { min: -100, max: 100, step: 1 },
        value: { min: -100, max: 100, step: 1 },
    },
    colorSelect: {
        hue: { min: 0, max: 360, step: 1 },
        range: { min: 0, max: 100, step: 1 },
        curve: { min: 1, max: 20, step: 1 },
    },
} as const;

/**
 * Hard pixel budgets for every baked page, including the color-only path used
 * when anti-moire is disabled. A 1200x60000 strip must never allocate a
 * 1200x60000 RGBA buffer even if no resampling pass runs.
 */
export const MAX_TARGET_DIMENSION = 8192;
export const MAX_TARGET_PIXELS = 32_000_000;
export const MAX_TARGET_DPR = 3;
export const FILTER_BAKE_DEBOUNCE_MS = 75;
export const PINCH_ZOOM_SCALE_THRESHOLD = 1.15;

export interface ReaderFilterViewport {
    width: number;
    height: number;
    devicePixelRatio: number;
    pinchZoomed: boolean;
}

export function isPinchZoomedScale(scale: number | null | undefined): boolean {
    return typeof scale === 'number' && Number.isFinite(scale) && scale >= PINCH_ZOOM_SCALE_THRESHOLD;
}

export function isReaderFilterViewportEqual(
    a: ReaderFilterViewport | undefined,
    b: ReaderFilterViewport,
): boolean {
    return (
        a !== undefined &&
        a.width === b.width &&
        a.height === b.height &&
        a.devicePixelRatio === b.devicePixelRatio &&
        a.pinchZoomed === b.pinchZoomed
    );
}

/**
 * Only debounce when tweaking filter sliders on the same page; page turns and
 * new page prefetches enqueue immediately (`0ms`).
 */
export function resolveFilterBakeDebounceMs(
    prev: { src: string; signature: string } | null | undefined,
    src: string,
    signature: string,
): number {
    return prev && prev.src === src && prev.signature !== signature ? FILTER_BAKE_DEBOUNCE_MS : 0;
}

/** Numeric mirrors of the upstream reader enums (kept DOM/React free). */
export const FILTER_PAGE_SCALE_MODE = {
    WIDTH: 0,
    HEIGHT: 1,
    SCREEN: 2,
    ORIGINAL: 3,
} as const;

export const FILTER_READING_MODE = {
    SINGLE_PAGE: 0,
    DOUBLE_PAGE: 1,
    CONTINUOUS_VERTICAL: 2,
    CONTINUOUS_HORIZONTAL: 3,
    WEBTOON: 4,
} as const;

export interface TargetFilterSizeOptions {
    /** When anti-moire is off the page keeps its original pixel size (still capped). */
    antiMoireEnabled?: boolean;
    /** Never upscale the baked pixels beyond the source resolution. */
    dotKeep?: boolean;
    maxDimension?: number;
    /**
     * Horizontal/vertical CSS pixels removed from the viewport before layout
     * (vertical scrollbar `ySize`, horizontal scrollbar `xSize`, safe-area
     * insets, etc.). Kept numeric so the whole layout stays unit-testable.
     */
    horizontalOffset?: number;
    verticalOffset?: number;
}

export interface TargetFilterSizeResult {
    width: number;
    height: number;
    cssWidth: number;
    cssHeight: number;
    devicePixelRatio: number;
}

function normalizePageScaleMode(value: number | string | undefined): number {
    if (typeof value === 'number' && Number.isFinite(value)) return value;
    switch (value) {
        case 'HEIGHT':
            return FILTER_PAGE_SCALE_MODE.HEIGHT;
        case 'SCREEN':
            return FILTER_PAGE_SCALE_MODE.SCREEN;
        case 'ORIGINAL':
            return FILTER_PAGE_SCALE_MODE.ORIGINAL;
        case 'WIDTH':
        default:
            return FILTER_PAGE_SCALE_MODE.WIDTH;
    }
}

function normalizeReadingMode(value: number | string | undefined): number {
    if (typeof value === 'number' && Number.isFinite(value)) return value;
    switch (value) {
        case 'DOUBLE_PAGE':
            return FILTER_READING_MODE.DOUBLE_PAGE;
        case 'CONTINUOUS_VERTICAL':
            return FILTER_READING_MODE.CONTINUOUS_VERTICAL;
        case 'CONTINUOUS_HORIZONTAL':
            return FILTER_READING_MODE.CONTINUOUS_HORIZONTAL;
        case 'WEBTOON':
            return FILTER_READING_MODE.WEBTOON;
        case 'SINGLE_PAGE':
        default:
            return FILTER_READING_MODE.SINGLE_PAGE;
    }
}

function clampSize(value: number, min: number, max: number): number {
    return Math.min(max, Math.max(min, value));
}

function capPixelBudget(width: number, height: number, maxDimension: number): [number, number] {
    let nextWidth = Math.max(1, width);
    let nextHeight = Math.max(1, height);
    if (nextWidth > maxDimension || nextHeight > maxDimension) {
        const scale = Math.min(maxDimension / nextWidth, maxDimension / nextHeight);
        nextWidth *= scale;
        nextHeight *= scale;
    }
    if (nextWidth * nextHeight > MAX_TARGET_PIXELS) {
        const scale = Math.sqrt(MAX_TARGET_PIXELS / (nextWidth * nextHeight));
        nextWidth *= scale;
        nextHeight *= scale;
    }
    return [nextWidth, nextHeight];
}

/**
 * Computes the pixel size of the baked page.
 *
 * The CSS layout mirrors upstream `getReaderImageStyling` /
 * `shouldApplyReaderWidth` (including `WIDTH`/`SCREEN`-only reader width and
 * half-width double-page slots), then multiplies by a capped device pixel
 * ratio. Every path — including `antiMoireEnabled === false` — is clamped by
 * `MAX_TARGET_DIMENSION` and `MAX_TARGET_PIXELS`, and `!shouldStretchPage`
 * (or `dotKeep`) can never produce more pixels than the source.
 */
export function computeTargetFilterSize(
    origWidth: number,
    origHeight: number,
    pageScaleMode: number | string | undefined,
    readingMode: number | string | undefined,
    doublePage: boolean,
    readerWidth: { value: number; enabled: boolean } | number | undefined,
    shouldStretchPage: boolean,
    readerNavBarWidth: number,
    safeAreaInset: number,
    viewport: { width: number; height: number },
    devicePixelRatio: number,
    options: TargetFilterSizeOptions = {},
): TargetFilterSizeResult {
    const sourceWidth = Math.max(1, Math.round(origWidth || 1));
    const sourceHeight = Math.max(1, Math.round(origHeight || 1));
    const dpr = clampSize(Number.isFinite(devicePixelRatio) ? devicePixelRatio : 1, 1, MAX_TARGET_DPR);
    const maxDimension = clampSize(
        Math.round(options.maxDimension ?? MAX_TARGET_DIMENSION),
        512,
        MAX_TARGET_DIMENSION,
    );
    const clampToSource = !shouldStretchPage || options.dotKeep === true;

    let cssWidth = sourceWidth;
    let cssHeight = sourceHeight;
    let targetWidth = sourceWidth;
    let targetHeight = sourceHeight;

    if (options.antiMoireEnabled !== false) {
        const safeArea = Math.max(0, safeAreaInset || 0);
        const navBar = Math.max(0, readerNavBarWidth || 0);
        const viewportWidth = Math.max(1, viewport?.width || sourceWidth);
        const viewportHeight = Math.max(1, viewport?.height || sourceHeight);
        const horizontalOffset = Math.max(0, options.horizontalOffset || 0);
        const verticalOffset = Math.max(0, options.verticalOffset || 0);
        const availableWidth = Math.max(1, viewportWidth - navBar - safeArea * 2 - horizontalOffset);
        const availableHeight = Math.max(1, viewportHeight - safeArea * 2 - verticalOffset);

        const scaleMode = normalizePageScaleMode(pageScaleMode);
        const mode = normalizeReadingMode(readingMode);
        const isVertical =
            mode === FILTER_READING_MODE.CONTINUOUS_VERTICAL || mode === FILTER_READING_MODE.WEBTOON;
        const aspectRatio = sourceWidth / sourceHeight;

        const numericReaderWidth =
            typeof readerWidth === 'number'
                ? Number.isFinite(readerWidth)
                    ? readerWidth
                    : 100
                : readerWidth?.enabled
                  ? Number(readerWidth.value)
                  : undefined;
        const appliesReaderWidth =
            Number.isFinite(numericReaderWidth) &&
            (scaleMode === FILTER_PAGE_SCALE_MODE.WIDTH || scaleMode === FILTER_PAGE_SCALE_MODE.SCREEN);
        const widthFraction =
            clampSize(appliesReaderWidth ? (numericReaderWidth as number) / 100 : 1, 0.1, 1) *
            (doublePage && !isVertical ? 0.5 : 1);

        const fullWidth = availableWidth * widthFraction;
        const fullHeight = availableHeight;

        if (scaleMode === FILTER_PAGE_SCALE_MODE.ORIGINAL) {
            // Original returns `{}` in CSS (naturalWidth CSS px), so baking above
            // sourceWidth on high-DPR screens would physically enlarge the page.
            cssWidth = sourceWidth;
            cssHeight = sourceHeight;
            [targetWidth, targetHeight] = capPixelBudget(sourceWidth, sourceHeight, maxDimension);
        } else {
            if (scaleMode === FILTER_PAGE_SCALE_MODE.HEIGHT) {
                cssHeight = shouldStretchPage ? fullHeight : Math.min(sourceHeight, fullHeight);
                cssWidth = cssHeight * aspectRatio;
            } else if (scaleMode === FILTER_PAGE_SCALE_MODE.SCREEN) {
                const fitScale = Math.min(fullWidth / sourceWidth, fullHeight / sourceHeight);
                const scale = shouldStretchPage ? fitScale : Math.min(1, fitScale);
                cssWidth = sourceWidth * scale;
                cssHeight = sourceHeight * scale;
            } else {
                // WIDTH: max-width is the reader width slot; `shouldStretchPage`
                // only adds a matching min-width (never overrides the max).
                cssWidth = shouldStretchPage ? fullWidth : Math.min(sourceWidth, fullWidth);
                cssHeight = cssWidth / aspectRatio;
            }

            [targetWidth, targetHeight] = capPixelBudget(cssWidth * dpr, cssHeight * dpr, maxDimension);
        }
    } else {
        // Color-only bakes still start from the source size and must respect
        // the same dimension/pixel caps to avoid OOM on long-strip pages.
        [targetWidth, targetHeight] = capPixelBudget(sourceWidth, sourceHeight, maxDimension);
    }

    let width: number;
    let height: number;
    if (options.antiMoireEnabled === false) {
        width = Math.max(1, Math.min(maxDimension, Math.round(targetWidth)));
        height = Math.max(1, Math.min(maxDimension, Math.round(targetHeight)));
    } else {
        // Align width to exact integer physical pixels (important on 3x mobile
        // displays) and derive height from the source aspect ratio so neither
        // axis drifts from the native pixel grid.
        width = Math.max(1, Math.min(maxDimension, Math.round(targetWidth)));
        height = Math.max(
            1,
            Math.min(maxDimension, Math.round((width * sourceHeight) / sourceWidth)),
        );
    }
    if (width * height > MAX_TARGET_PIXELS) {
        const scale = Math.sqrt(MAX_TARGET_PIXELS / (width * height));
        width = Math.max(1, Math.floor(width * scale));
        height = Math.max(1, Math.floor(height * scale));
    }
    if (clampToSource) {
        // Never upscale beyond source resolution when stretching is disabled or
        // dot-keep is active.
        width = Math.max(1, Math.min(width, sourceWidth));
        height = Math.max(1, Math.min(height, sourceHeight));
    }

    return {
        width,
        height,
        cssWidth,
        cssHeight,
        devicePixelRatio: dpr,
    };
}

const HEX_COLOR = /^#[0-9a-fA-F]{6}$/;

function clampNumber(value: unknown, min: number, max: number, fallback: number, decimals = 0): number {
    const numeric = typeof value === 'number' ? value : Number(value);
    if (!Number.isFinite(numeric)) return fallback;
    const clamped = Math.min(max, Math.max(min, numeric));
    if (decimals <= 0) return Math.round(clamped);
    const factor = 10 ** decimals;
    return Math.round(clamped * factor) / factor;
}

function clampBool(value: unknown, fallback: boolean): boolean {
    return typeof value === 'boolean' ? value : fallback;
}

function normalizeHexColor(value: unknown, fallback: string): string {
    return typeof value === 'string' && HEX_COLOR.test(value) ? value.toLowerCase() : fallback;
}

function normalizeInterpolation(value: unknown, fallback: ResizeInterpolationMode): ResizeInterpolationMode {
    return typeof value === 'string' && (INTERPOLATIONS as string[]).includes(value)
        ? (value as ResizeInterpolationMode)
        : fallback;
}

export const DEFAULT_MANGA_FILTER: ReaderMangaFilter = Object.freeze({
    antiMoire: Object.freeze({
        enabled: false,
        interpolation: 'lanczos3' as ResizeInterpolationMode,
        descreen: 25,
        scaleAdaptive: true,
        dotKeep: false,
        sharpenEnabled: true,
        sharpenAmount: 45,
        sharpenRadius: 1.2,
        sharpenThreshold: 4,
    }),
    level: Object.freeze({
        enabled: false,
        black: 0,
        white: 100,
        center: 50,
        minimum: 0,
        maximum: 100,
    }),
    monochrome: Object.freeze({
        enabled: false,
        intensity: 100,
        tintColor: '#ffffff',
    }),
    colorTone: Object.freeze({
        enabled: false,
        darkColor: '#1c1917',
        lightColor: '#f3ead8',
        toneAmount: 60,
        desaturation: 80,
    }),
    hsv: Object.freeze({
        enabled: false,
        hue: 0,
        saturation: 0,
        value: 0,
    }),
    colorSelect: Object.freeze({
        enabled: false,
        hue: 15,
        range: 10,
        curve: 10,
    }),
}) as ReaderMangaFilter;

function asRecord(raw: unknown): Record<string, unknown> {
    return raw && typeof raw === 'object' && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
}

/**
 * Coerces arbitrary persisted data (including legacy global records that had
 * no `mangaFilter`) into a complete, range-limited filter tree.
 */
export function sanitizeMangaFilter(raw: unknown): ReaderMangaFilter {
    const root = asRecord(raw);
    const anti = asRecord(root.antiMoire);
    const level = asRecord(root.level);
    const mono = asRecord(root.monochrome);
    const tone = asRecord(root.colorTone);
    const hsv = asRecord(root.hsv);
    const select = asRecord(root.colorSelect);

    const limits = MANGA_FILTER_LIMITS;

    let black = clampNumber(level.black, limits.level.black.min, limits.level.black.max, 0);
    let white = clampNumber(level.white, limits.level.white.min, limits.level.white.max, 100);
    if (white < black + 5) white = Math.min(limits.level.white.max, black + 5);
    if (black > white - 5) black = Math.max(limits.level.black.min, white - 5);

    let minimum = clampNumber(level.minimum, limits.level.minimum.min, limits.level.minimum.max, 0);
    let maximum = clampNumber(level.maximum, limits.level.maximum.min, limits.level.maximum.max, 100);
    if (maximum < minimum + 1) maximum = Math.min(limits.level.maximum.max, minimum + 1);
    if (minimum > maximum - 1) minimum = Math.max(limits.level.minimum.min, maximum - 1);

    return {
        antiMoire: {
            enabled: clampBool(anti.enabled, false),
            interpolation: normalizeInterpolation(anti.interpolation, 'lanczos3'),
            descreen: clampNumber(
                anti.descreen,
                limits.antiMoire.descreen.min,
                limits.antiMoire.descreen.max,
                DEFAULT_MANGA_FILTER.antiMoire.descreen,
            ),
            scaleAdaptive: clampBool(anti.scaleAdaptive, true),
            dotKeep: clampBool(anti.dotKeep, false),
            sharpenEnabled: clampBool(anti.sharpenEnabled, true),
            sharpenAmount: clampNumber(
                anti.sharpenAmount,
                limits.antiMoire.sharpenAmount.min,
                limits.antiMoire.sharpenAmount.max,
                DEFAULT_MANGA_FILTER.antiMoire.sharpenAmount,
            ),
            sharpenRadius: clampNumber(
                anti.sharpenRadius,
                limits.antiMoire.sharpenRadius.min,
                limits.antiMoire.sharpenRadius.max,
                DEFAULT_MANGA_FILTER.antiMoire.sharpenRadius,
                2,
            ),
            sharpenThreshold: clampNumber(
                anti.sharpenThreshold,
                limits.antiMoire.sharpenThreshold.min,
                limits.antiMoire.sharpenThreshold.max,
                DEFAULT_MANGA_FILTER.antiMoire.sharpenThreshold,
            ),
        },
        level: {
            enabled: clampBool(level.enabled, false),
            black,
            white,
            center: clampNumber(
                level.center,
                limits.level.center.min,
                limits.level.center.max,
                DEFAULT_MANGA_FILTER.level.center,
            ),
            minimum,
            maximum,
        },
        monochrome: {
            enabled: clampBool(mono.enabled, false),
            intensity: clampNumber(
                mono.intensity,
                limits.monochrome.intensity.min,
                limits.monochrome.intensity.max,
                DEFAULT_MANGA_FILTER.monochrome.intensity,
            ),
            tintColor: normalizeHexColor(mono.tintColor, DEFAULT_MANGA_FILTER.monochrome.tintColor),
        },
        colorTone: {
            enabled: clampBool(tone.enabled, false),
            darkColor: normalizeHexColor(tone.darkColor, DEFAULT_MANGA_FILTER.colorTone.darkColor),
            lightColor: normalizeHexColor(tone.lightColor, DEFAULT_MANGA_FILTER.colorTone.lightColor),
            toneAmount: clampNumber(
                tone.toneAmount,
                limits.colorTone.toneAmount.min,
                limits.colorTone.toneAmount.max,
                DEFAULT_MANGA_FILTER.colorTone.toneAmount,
            ),
            desaturation: clampNumber(
                tone.desaturation,
                limits.colorTone.desaturation.min,
                limits.colorTone.desaturation.max,
                DEFAULT_MANGA_FILTER.colorTone.desaturation,
            ),
        },
        hsv: {
            enabled: clampBool(hsv.enabled, false),
            hue: clampNumber(hsv.hue, limits.hsv.hue.min, limits.hsv.hue.max, 0),
            saturation: clampNumber(hsv.saturation, limits.hsv.saturation.min, limits.hsv.saturation.max, 0),
            value: clampNumber(hsv.value, limits.hsv.value.min, limits.hsv.value.max, 0),
        },
        colorSelect: {
            enabled: clampBool(select.enabled, false),
            hue: clampNumber(
                select.hue,
                limits.colorSelect.hue.min,
                limits.colorSelect.hue.max,
                DEFAULT_MANGA_FILTER.colorSelect.hue,
            ),
            range: clampNumber(
                select.range,
                limits.colorSelect.range.min,
                limits.colorSelect.range.max,
                DEFAULT_MANGA_FILTER.colorSelect.range,
            ),
            curve: clampNumber(
                select.curve,
                limits.colorSelect.curve.min,
                limits.colorSelect.curve.max,
                DEFAULT_MANGA_FILTER.colorSelect.curve,
            ),
        },
    };
}

export interface ScaleAdaptiveSpatialResult {
    scaleRatio: number;
    alpha: number;
    effSigma: number;
    hasDescreen: boolean;
    effUSM: number;
    effectiveSigma: number;
    effectiveSharpenAmount: number;
}

/**
 * Three-platform unified scale-adaptive anti-moire spatial parameter resolver
 * (exact mathematical parity with Go `einkimg.ResolveScaleAdaptiveSpatial` and
 * Android C++ `manga_filter::resolveScaleAdaptiveSpatial`).
 *
 * When `scaleAdaptive` is enabled:
 * - Near-1:1 / upscale (`r >= 0.85`): `alpha = 0`, bypassing descreen & USM completely.
 * - Transition (`0.55 < r < 0.85`): `alpha = (0.85 - r) / 0.30`.
 * - Strong downscale (`r <= 0.55`): `alpha = 1.0`, capping screen-projected sigma at
 *   `0.42 * (sigmaBase / 0.90)` px and skipping Pass 1 whenever `effSigma < 0.30`.
 * When `scaleAdaptive === false`, preserves the exact legacy fixed-strength formula.
 */
export function resolveScaleAdaptiveSpatial(
    srcW: number,
    srcH: number,
    dstW: number,
    dstH: number,
    descreen: number,
    usmAmount: number,
    scaleAdaptive?: boolean,
): ScaleAdaptiveSpatialResult;
export function resolveScaleAdaptiveSpatial(
    srcW: number,
    srcH: number,
    dstW: number,
    dstH: number,
    antiMoire: Pick<
        ReaderAntiMoireFilter,
        'descreen' | 'sharpenEnabled' | 'sharpenAmount' | 'scaleAdaptive'
    > & { enabled?: boolean },
): ScaleAdaptiveSpatialResult;
export function resolveScaleAdaptiveSpatial(
    srcW: number,
    srcH: number,
    dstW: number,
    dstH: number,
    descreenOrFilter:
        | number
        | (Pick<
              ReaderAntiMoireFilter,
              'descreen' | 'sharpenEnabled' | 'sharpenAmount' | 'scaleAdaptive'
          > & { enabled?: boolean }),
    usmAmountArg?: number,
    scaleAdaptiveArg?: boolean,
): ScaleAdaptiveSpatialResult {
    let rawDescreen = 0;
    let rawUsm = 0;
    let adaptive = true;
    if (typeof descreenOrFilter === 'object' && descreenOrFilter !== null) {
        if (descreenOrFilter.enabled === false) {
            rawDescreen = 0;
            rawUsm = 0;
        } else {
            rawDescreen = Number.isFinite(descreenOrFilter.descreen) ? descreenOrFilter.descreen : 0;
            rawUsm =
                descreenOrFilter.sharpenEnabled === false
                    ? 0
                    : Number.isFinite(descreenOrFilter.sharpenAmount)
                      ? descreenOrFilter.sharpenAmount
                      : 0;
        }
        adaptive = descreenOrFilter.scaleAdaptive !== false;
    } else {
        rawDescreen = Number.isFinite(descreenOrFilter) ? descreenOrFilter : 0;
        rawUsm = Number.isFinite(usmAmountArg) ? (usmAmountArg as number) : 0;
        adaptive = scaleAdaptiveArg !== false;
    }

    const d = Math.min(100, Math.max(0, rawDescreen));
    const usm = Math.min(200, Math.max(0, rawUsm));
    const validDims =
        Number.isFinite(srcW) &&
        Number.isFinite(srcH) &&
        Number.isFinite(dstW) &&
        Number.isFinite(dstH) &&
        srcW > 0 &&
        srcH > 0 &&
        dstW > 0 &&
        dstH > 0;
    const r = validDims ? Math.min(dstW / srcW, dstH / srcH) : 1;

    if (!adaptive) {
        const hasDescreen = d > 0;
        const effSigma = hasDescreen ? Math.max(0.3, 0.3 + (d / 100) * 2.4) : 0;
        const effUSM = usm > 0 ? Math.round(usm) : 0;
        return {
            scaleRatio: r,
            alpha: 1,
            effSigma,
            hasDescreen,
            effUSM,
            effectiveSigma: effSigma,
            effectiveSharpenAmount: effUSM,
        };
    }

    let alpha: number;
    if (r >= 0.85) {
        alpha = 0;
    } else if (r <= 0.55) {
        alpha = 1;
    } else {
        alpha = (0.85 - r) / 0.30;
    }

    const effUSM = usm > 0 && alpha > 0 ? Math.round(usm * alpha) : 0;
    let effSigma = 0;
    let hasDescreen = false;
    if (d > 0 && alpha > 0) {
        const sigmaBase = 0.3 + (d / 100) * 2.4;
        const sigmaDstCap = 0.42 * (sigmaBase / 0.90);
        const sigmaDstTarget = sigmaDstCap * alpha;
        const cand = Math.min(sigmaBase, sigmaDstTarget / Math.max(r, 1e-4));
        if (cand >= 0.30) {
            effSigma = cand;
            hasDescreen = true;
        }
    }

    return {
        scaleRatio: r,
        alpha,
        effSigma,
        hasDescreen,
        effUSM,
        effectiveSigma: effSigma,
        effectiveSharpenAmount: effUSM,
    };
}

/** True only when at least one color-changing manga filter stage is active. */
export function hasActiveColorFilterStage(filter?: ReaderMangaFilter | null): boolean {
    if (!filter) return false;
    return Boolean(
        filter.level?.enabled ||
            filter.monochrome?.enabled ||
            filter.colorTone?.enabled ||
            filter.hsv?.enabled ||
            filter.colorSelect?.enabled,
    );
}

/**
 * While pinch-zoomed into a pure anti-moire page whose source is wider than the
 * viewport-sized bake, temporarily bypass `overrideSrc` so the browser renders
 * the full-resolution in-memory original with zero extra network traffic.
 */
export function shouldBypassBakedFilterForPinchZoom(
    pinchZoomed: boolean,
    mangaFilter: ReaderMangaFilter | null | undefined,
    sourceWidth: number | undefined,
    targetWidth: number | undefined,
): boolean {
    if (!pinchZoomed || !mangaFilter?.antiMoire?.enabled) return false;
    if (hasActiveColorFilterStage(mangaFilter)) return false;
    if (!sourceWidth || !targetWidth) return false;
    return sourceWidth > targetWidth;
}

/** True only when at least one GPU/Canvas2D stage must run. */
export function hasActiveAdvancedFilter(filter?: ReaderMangaFilter | null): boolean {
    if (!filter) return false;
    return Boolean(filter.antiMoire?.enabled || hasActiveColorFilterStage(filter));
}

/**
 * NeeView `LevelEffect.fx` bias curve. `p2` is the midtone position in 0..1;
 * it is clamped away from the poles to avoid division by zero.
 */
export function computeLevelBias(p2: number, t: number): number {
    const p = Math.min(0.95, Math.max(0.05, Number.isFinite(p2) ? p2 : 0.5));
    const x = Math.min(1, Math.max(0, Number.isFinite(t) ? t : 0));
    return x <= p ? (x * (1 - p)) / p : ((x - p) * p) / (1 - p) + (1 - p);
}

/** Single-channel evaluation of the exact `LevelEffect.fx` formula. */
export function evaluateLevelChannel(t: number, level: ReaderLevelFilter): number {
    const black = level.black / 100;
    const white = level.white / 100;
    const span = Math.max(0.0001, white - black);
    const clamped = Math.min(1, Math.max(0, Number.isFinite(t) ? t : 0));
    const stretched = Math.min(1, Math.max(0, (clamped - black) / span));
    const biased = computeLevelBias(level.center / 100, stretched);
    const minimum = level.minimum / 100;
    const maximum = level.maximum / 100;
    return Math.min(1, Math.max(0, minimum + (maximum - minimum) * biased));
}

export function computeLevelCurveLUT(level: ReaderLevelFilter, steps = 65): number[] {
    const count = Math.max(2, Math.floor(steps));
    const lut: number[] = [];
    for (let i = 0; i < count; i += 1) {
        lut.push(evaluateLevelChannel(i / (count - 1), level));
    }
    return lut;
}

function basicEnabled(entry: unknown): boolean {
    const rec = asRecord(entry);
    return rec.enabled === true;
}

function basicValue(entry: unknown): number {
    const rec = asRecord(entry);
    const value = Number(rec.value);
    return Number.isFinite(value) ? value : 0;
}

/**
 * Stable cache-key fragment. `rgba` is deliberately excluded because it is a
 * DOM overlay, not part of the baked pixels. Disabled stages never contribute.
 */
export function getMangaFilterSignature(customFilter: ReaderMangaFilter | ReaderCustomFilterLike): string {
    const holder = asRecord(customFilter);
    const filter = (
        holder.mangaFilter && typeof holder.mangaFilter === 'object' ? holder.mangaFilter : customFilter
    ) as ReaderMangaFilter;
    const parts: string[] = [];

    const basic = holder as ReaderCustomFilterLike;
    if (basic.brightness && basicEnabled(basic.brightness)) parts.push(`b:${basicValue(basic.brightness)}`);
    if (basic.contrast && basicEnabled(basic.contrast)) parts.push(`c:${basicValue(basic.contrast)}`);
    if (basic.saturate && basicEnabled(basic.saturate)) parts.push(`s:${basicValue(basic.saturate)}`);
    if (basic.hue && basicEnabled(basic.hue)) parts.push(`h:${basicValue(basic.hue)}`);
    if (basic.sepia) parts.push('sepia:1');
    if (basic.grayscale) parts.push('gray:1');
    if (basic.invert) parts.push('invert:1');

    if (filter?.antiMoire?.enabled) {
        const a = filter.antiMoire;
        const fixedSuffix =
            a.scaleAdaptive === false && (a.descreen > 0 || (a.sharpenEnabled && a.sharpenAmount > 0))
                ? ':fixed'
                : '';
        parts.push(
            `am:${a.interpolation}:${a.descreen}:${a.dotKeep ? 1 : 0}:${a.sharpenEnabled ? 1 : 0}:${a.sharpenAmount}:${a.sharpenRadius}:${a.sharpenThreshold}${fixedSuffix}`,
        );
    }
    if (filter?.level?.enabled) {
        const l = filter.level;
        parts.push(`lv:${l.black}:${l.white}:${l.center}:${l.minimum}:${l.maximum}`);
    }
    if (filter?.monochrome?.enabled) {
        const m = filter.monochrome;
        parts.push(`mono:${m.intensity}:${m.tintColor}`);
    }
    if (filter?.colorTone?.enabled) {
        const c = filter.colorTone;
        parts.push(`tone:${c.darkColor}:${c.lightColor}:${c.toneAmount}:${c.desaturation}`);
    }
    if (filter?.hsv?.enabled) {
        const h = filter.hsv;
        parts.push(`hsv:${h.hue}:${h.saturation}:${h.value}`);
    }
    if (filter?.colorSelect?.enabled) {
        const s = filter.colorSelect;
        parts.push(`sel:${s.hue}:${s.range}:${s.curve}`);
    }

    return parts.length ? parts.join('|') : 'none';
}

type DeepPartial<T> = { [K in keyof T]?: T[K] extends object ? DeepPartial<T[K]> : T[K] };

function mergeMangaFilter(partial: DeepPartial<ReaderMangaFilter>): ReaderMangaFilter {
    return sanitizeMangaFilter({
        antiMoire: { ...DEFAULT_MANGA_FILTER.antiMoire, ...partial.antiMoire },
        level: { ...DEFAULT_MANGA_FILTER.level, ...partial.level },
        monochrome: { ...DEFAULT_MANGA_FILTER.monochrome, ...partial.monochrome },
        colorTone: { ...DEFAULT_MANGA_FILTER.colorTone, ...partial.colorTone },
        hsv: { ...DEFAULT_MANGA_FILTER.hsv, ...partial.hsv },
        colorSelect: { ...DEFAULT_MANGA_FILTER.colorSelect, ...partial.colorSelect },
    });
}

function preset(
    id: MangaFilterPresetId,
    label: string,
    partial: DeepPartial<ReaderMangaFilter>,
    description?: string,
): MangaFilterPreset {
    return description
        ? { id, label, description, filter: mergeMangaFilter(partial) }
        : { id, label, filter: mergeMangaFilter(partial) };
}

const ANTI_MOIRE_CLEAR: DeepPartial<ReaderAntiMoireFilter> = {
    enabled: true,
    interpolation: 'lanczos3',
    descreen: 25,
    sharpenEnabled: true,
    sharpenAmount: 45,
    sharpenRadius: 1.2,
    sharpenThreshold: 4,
};

const LIGHT_ANTI_MOIRE: DeepPartial<ReaderAntiMoireFilter> = {
    enabled: true,
    interpolation: 'lanczos3',
    descreen: 18,
    sharpenEnabled: true,
    sharpenAmount: 28,
    sharpenRadius: 1.1,
    sharpenThreshold: 5,
};

export const MANGA_FILTER_PRESETS: Record<MangaFilterPresetId, MangaFilterPreset> = {
    reset: preset('reset', '原图关闭', {}),
    pureAntiMoire: preset(
        'pureAntiMoire',
        '纯净抗撞网',
        {
            antiMoire: {
                enabled: true,
                interpolation: 'mitchell',
                descreen: 0,
                sharpenEnabled: false,
            },
        },
        '面向高清数字原稿：仅做 Mitchell 抗撞网缩放，不模糊、不锐化、不改色',
    ),
    antiMoire: preset('antiMoire', '抗撞网清晰', {
        antiMoire: ANTI_MOIRE_CLEAR,
    }),
    strongDescreen: preset('strongDescreen', '强力去网', {
        antiMoire: {
            enabled: true,
            interpolation: 'mitchell',
            descreen: 55,
            scaleAdaptive: false,
            sharpenEnabled: true,
            sharpenAmount: 35,
            sharpenRadius: 1.4,
            sharpenThreshold: 6,
        },
        level: { enabled: true, black: 4, white: 96, center: 50, minimum: 0, maximum: 100 },
    }),
    bwClean: preset('bwClean', '黑白漫提纯', {
        antiMoire: ANTI_MOIRE_CLEAR,
        level: { enabled: true, black: 10, white: 90, center: 50, minimum: 0, maximum: 100 },
        monochrome: { enabled: true, intensity: 100, tintColor: '#ffffff' },
    }),
    warmPaper: preset('warmPaper', '护眼暖纸', {
        antiMoire: LIGHT_ANTI_MOIRE,
        colorTone: {
            enabled: true,
            darkColor: '#1f1b16',
            lightColor: '#f2ead9',
            toneAmount: 55,
            desaturation: 85,
        },
    }),
    nightSoft: preset('nightSoft', '暗夜柔光', {
        antiMoire: LIGHT_ANTI_MOIRE,
        level: { enabled: true, black: 0, white: 100, center: 48, minimum: 4, maximum: 84 },
    }),
};

export const MANGA_FILTER_PRESET_LIST: MangaFilterPreset[] = Object.values(MANGA_FILTER_PRESETS);

/** Returns the id of the preset whose pixels exactly match the current filter. */
export function matchMangaFilterPreset(filter: ReaderMangaFilter): MangaFilterPresetId | null {
    const signature = getMangaFilterSignature(filter);
    for (const item of MANGA_FILTER_PRESET_LIST) {
        if (getMangaFilterSignature(item.filter) === signature) return item.id;
    }
    return null;
}
