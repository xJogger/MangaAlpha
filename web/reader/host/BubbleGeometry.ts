/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type {
    BubbleCandidate,
    BubbleMagnifierZoom,
    BubbleReadingDirection,
    BubbleRect,
} from './BubbleDetectorTypes.ts';

/**
 * Coordinate mapping shared by hit-testing, source highlighting and cropping.
 *
 * Reader pages use `object-fit: contain` with `object-position: left|right`.
 * Mapping through the computed content box (instead of the element rect)
 * keeps clicks and highlights aligned even when the page is letterboxed.
 */

export interface ImageContentRect {
    /** Client-space origin of the drawn image content. */
    x: number;
    y: number;
    /** Client-space size of the drawn image content. */
    w: number;
    h: number;
    /** Natural pixels per client pixel. */
    scale: number;
}

export interface ObjectPosition {
    /** 0 = left, 0.5 = center, 1 = right. */
    px: number;
    /** 0 = top, 0.5 = center, 1 = bottom. */
    py: number;
}

export interface PositionComponent {
    /** Pixel offset from the container start edge (used for `px` values). */
    pxOffset: number;
    /** Fractional ratio of the remaining letterbox space (0..1 for keywords/%). */
    ratio: number;
}

const POSITION_KEYWORDS: Record<string, number> = {
    left: 0,
    top: 0,
    center: 0.5,
    right: 1,
    bottom: 1,
};

const CENTER_COMPONENT: PositionComponent = { pxOffset: 0, ratio: 0.5 };

export function parsePositionComponent(value: string): PositionComponent | null {
    const normalized = value.trim().toLowerCase();
    if (normalized in POSITION_KEYWORDS) {
        return { pxOffset: 0, ratio: POSITION_KEYWORDS[normalized] };
    }
    if (normalized.endsWith('%')) {
        const percentage = Number.parseFloat(normalized);
        return Number.isFinite(percentage) ? { pxOffset: 0, ratio: percentage / 100 } : null;
    }
    if (normalized.endsWith('px')) {
        const pixels = Number.parseFloat(normalized);
        return Number.isFinite(pixels) ? { pxOffset: pixels, ratio: 0 } : null;
    }
    const number = Number.parseFloat(normalized);
    return Number.isFinite(number) ? { pxOffset: 0, ratio: number } : null;
}

export function parseObjectPositionComponents(
    value: string | null | undefined,
): { x: PositionComponent; y: PositionComponent } {
    if (!value) return { x: { ...CENTER_COMPONENT }, y: { ...CENTER_COMPONENT } };
    const parts = value.trim().split(/\s+/).filter(Boolean);
    if (parts.length === 0) return { x: { ...CENTER_COMPONENT }, y: { ...CENTER_COMPONENT } };
    if (parts.length === 1) {
        const single = parsePositionComponent(parts[0]);
        const normalized = parts[0].toLowerCase();
        if (normalized === 'top' || normalized === 'bottom') {
            return { x: { ...CENTER_COMPONENT }, y: single ?? { ...CENTER_COMPONENT } };
        }
        return { x: single ?? { ...CENTER_COMPONENT }, y: { ...CENTER_COMPONENT } };
    }
    return {
        x: parsePositionComponent(parts[0]) ?? { ...CENTER_COMPONENT },
        y: parsePositionComponent(parts[1]) ?? { ...CENTER_COMPONENT },
    };
}

/**
 * Accepts the forms browsers return for `getComputedStyle(...).objectPosition`:
 * `"50% 50%"`, `"left center"`, `"left"`, `"0px 100%"`, etc.
 */
export function parseObjectPosition(value: string | null | undefined): ObjectPosition {
    const { x, y } = parseObjectPositionComponents(value);
    return {
        px: x.ratio,
        py: y.ratio,
    };
}

export function computeImageContentRect(
    img: Pick<HTMLImageElement, 'getBoundingClientRect' | 'naturalWidth' | 'naturalHeight'>,
    getStyle?: (element: Element) => Pick<CSSStyleDeclaration, 'objectPosition'>,
): ImageContentRect | null {
    const rect = img.getBoundingClientRect();
    const naturalWidth = img.naturalWidth;
    const naturalHeight = img.naturalHeight;
    if (!(rect.width > 0) || !(rect.height > 0) || !(naturalWidth > 0) || !(naturalHeight > 0)) {
        return null;
    }
    const scale = Math.min(rect.width / naturalWidth, rect.height / naturalHeight);
    if (!(scale > 0) || !Number.isFinite(scale)) return null;
    const w = naturalWidth * scale;
    const h = naturalHeight * scale;
    let objectPosition = '50% 50%';
    try {
        const style = getStyle
            ? getStyle(img as unknown as Element)
            : typeof window !== 'undefined'
              ? window.getComputedStyle(img as unknown as Element)
              : undefined;
        objectPosition = style?.objectPosition || objectPosition;
    } catch {
        // Detached or cross-document element: fall back to centered content.
    }
    const { x: posX, y: posY } = parseObjectPositionComponents(objectPosition);
    return {
        x: rect.left + posX.pxOffset + (rect.width - w) * posX.ratio,
        y: rect.top + posY.pxOffset + (rect.height - h) * posY.ratio,
        w,
        h,
        scale,
    };
}

export function clientToNatural(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    contentRect?: ImageContentRect | null,
): { x: number; y: number } | null {
    const content = contentRect ?? computeImageContentRect(img);
    if (!content) return null;
    const x = (clientX - content.x) / content.scale;
    const y = (clientY - content.y) / content.scale;
    if (x < 0 || y < 0 || x > img.naturalWidth || y > img.naturalHeight) return null;
    return { x, y };
}

export function naturalRectToClient(
    img: HTMLImageElement,
    rect: BubbleRect,
    contentRect?: ImageContentRect | null,
): { x: number; y: number; w: number; h: number } | null {
    const content = contentRect ?? computeImageContentRect(img);
    if (!content) return null;
    return {
        x: content.x + rect.x * content.scale,
        y: content.y + rect.y * content.scale,
        w: rect.w * content.scale,
        h: rect.h * content.scale,
    };
}

export function isClientPointInsideRect(x: number, y: number, rect: { x: number; y: number; w: number; h: number }): boolean {
    return x >= rect.x && x <= rect.x + rect.w && y >= rect.y && y <= rect.y + rect.h;
}

function clamp(value: number, min: number, max: number): number {
    if (max < min) return min;
    return value < min ? min : value > max ? max : value;
}

export function clampBubbleRect(rect: BubbleRect, width: number, height: number): BubbleRect | null {
    if (!(width > 0) || !(height > 0)) return null;
    const x = clamp(rect.x, 0, width);
    const y = clamp(rect.y, 0, height);
    const right = clamp(rect.x + rect.w, 0, width);
    const bottom = clamp(rect.y + rect.h, 0, height);
    const w = right - x;
    const h = bottom - y;
    if (!(w > 0) || !(h > 0)) return null;
    return { x, y, w, h };
}

export interface CropRect extends BubbleRect {
    padding: number;
}

export function computeCropRect(
    rect: BubbleRect,
    naturalWidth: number,
    naturalHeight: number,
    paddingRatio = 0.14,
): CropRect | null {
    if (!(naturalWidth > 0) || !(naturalHeight > 0)) return null;
    const base = clampBubbleRect(rect, naturalWidth, naturalHeight);
    if (!base) return null;
    const padding = clamp(
        Math.round(Math.max(base.w, base.h) * paddingRatio),
        8,
        Math.max(8, Math.min(36, Math.round(Math.min(naturalWidth, naturalHeight) * 0.08))),
    );
    const x = clamp(base.x - padding, 0, naturalWidth);
    const y = clamp(base.y - padding, 0, naturalHeight);
    const right = clamp(base.x + base.w + padding, 0, naturalWidth);
    const bottom = clamp(base.y + base.h + padding, 0, naturalHeight);
    if (!(right > x) || !(bottom > y)) return null;
    return { x, y, w: right - x, h: bottom - y, padding };
}

export interface TapCenteredLocalRoi {
    roiX: number;
    roiY: number;
    roiSpan: number;
    hdX: number;
    hdY: number;
    hdW: number;
    hdH: number;
    tapModelX: number;
    tapModelY: number;
    modelSize: number;
    pageWidth: number;
    pageHeight: number;
    bubbleCenterX: number;
    bubbleCenterY: number;
}

/**
 * Unified 384px (or active model grid) tap-centered local neural fallback ROI,
 * 1:1 aligned with Android `BubbleGeometry.computeTapCenteredFallbackRoi`:
 * `span = clamp(round(0.45 * min(pageW, pageH)), min(192, maxSide), min(768, maxSide))`,
 * centered directly on `(tapX, tapY)` so the tap lands at the exact center of the neural grid.
 */
export function computeTapCenteredLocalRoi(
    tapPoint: { x: number; y: number } | null | undefined,
    naturalWidth: number,
    naturalHeight: number,
    modelSize = 256,
): TapCenteredLocalRoi | null {
    if (
        !tapPoint ||
        !(naturalWidth > 0) ||
        !(naturalHeight > 0) ||
        !Number.isFinite(tapPoint.x) ||
        !Number.isFinite(tapPoint.y)
    ) {
        return null;
    }
    const safeW = Math.max(1, naturalWidth);
    const safeH = Math.max(1, naturalHeight);
    const gridSize = modelSize === 384 ? 384 : modelSize === 320 ? 320 : 256;
    const pageMinSide = Math.min(safeW, safeH);
    const pageMaxSide = Math.max(64, Math.max(safeW, safeH));
    const minSpan = Math.min(192, pageMaxSide);
    const maxSpan = Math.min(768, pageMaxSide);
    const roiSpan = clamp(Math.round(0.45 * pageMinSide), minSpan, maxSpan);
    const cx = clamp(tapPoint.x, 0, safeW);
    const cy = clamp(tapPoint.y, 0, safeH);
    const roiX = Math.round(cx - roiSpan * 0.5);
    const roiY = Math.round(cy - roiSpan * 0.5);
    const hdX = Math.max(0, Math.min(safeW - 1, roiX));
    const hdY = Math.max(0, Math.min(safeH - 1, roiY));
    const hdRight = Math.max(hdX + 1, Math.min(safeW, roiX + roiSpan));
    const hdBottom = Math.max(hdY + 1, Math.min(safeH, roiY + roiSpan));
    const tapModelX = clamp(((cx - roiX) / roiSpan) * gridSize, 0, gridSize - 1);
    const tapModelY = clamp(((cy - roiY) / roiSpan) * gridSize, 0, gridSize - 1);
    return {
        roiX,
        roiY,
        roiSpan,
        hdX,
        hdY,
        hdW: hdRight - hdX,
        hdH: hdBottom - hdY,
        tapModelX,
        tapModelY,
        modelSize: gridSize,
        pageWidth: safeW,
        pageHeight: safeH,
        bubbleCenterX: cx,
        bubbleCenterY: cy,
    };
}

export interface PopupInsets {
    top: number;
    right: number;
    bottom: number;
    left: number;
}

export interface PopupScaleInput {
    cropWidth: number;
    cropHeight: number;
    /** Client pixels per natural pixel of the currently rendered page. */
    contentScale: number;
    viewportWidth: number;
    viewportHeight: number;
    insets?: Partial<PopupInsets>;
    /** Outer margin on each viewport side matching `choosePopupPlacement`. Defaults to 0. */
    margin?: number;
    /** Optional nav bar width reserved on the left on desktop. Defaults to 0. */
    reservedLeft?: number;
    zoom: BubbleMagnifierZoom;
    /** CSS padding inside the card around the canvas. */
    padding?: number;
    /** Minimum card width so the footer controls never collapse. */
    minCardWidth?: number;
    /** Reserved footer height below the canvas (0 when there is no footer). */
    footerHeight?: number;
    devicePixelRatio?: number;
    maxCanvasLongSide?: number;
    maxCanvasPixels?: number;
}

export interface PopupScaleResult {
    /** CSS size of the scaled crop inside the card. */
    contentWidth: number;
    contentHeight: number;
    /** CSS size of the card, including padding. */
    cardWidth: number;
    cardHeight: number;
    canvasWidth: number;
    canvasHeight: number;
    /** Effective magnification relative to the page's rendered pixels. */
    scale: number;
    devicePixelRatio: number;
}

function normalizeInsets(insets: Partial<PopupInsets> | undefined): PopupInsets {
    return {
        top: Math.max(0, insets?.top ?? 0),
        right: Math.max(0, insets?.right ?? 0),
        bottom: Math.max(0, insets?.bottom ?? 0),
        left: Math.max(0, insets?.left ?? 0),
    };
}

export function computePopupScale(input: PopupScaleInput): PopupScaleResult {
    const padding = Math.max(0, input.padding ?? 12);
    const minCardWidth = Math.max(0, input.minCardWidth ?? 0);
    const footerHeight = Math.max(0, input.footerHeight ?? 0);
    const insets = normalizeInsets(input.insets);
    const margin = Math.max(0, input.margin ?? 0);
    const reservedLeft = Math.max(0, input.reservedLeft ?? 0);
    const availW = Math.max(1, input.viewportWidth - insets.left - insets.right - reservedLeft - margin * 2);
    const availH = Math.max(1, input.viewportHeight - insets.top - insets.bottom - margin * 2);
    const innerAvailW = Math.max(1, availW - 2 * padding);
    const innerAvailH = Math.max(1, availH - 2 * padding - footerHeight);
    const contentW = Math.max(1, input.cropWidth * Math.max(0.01, input.contentScale));
    const contentH = Math.max(1, input.cropHeight * Math.max(0.01, input.contentScale));
    const fitScale = Math.min(innerAvailW / contentW, innerAvailH / contentH);
    const requested =
        input.zoom === 'auto'
            ? // Round to 2 decimals so the auto zoom is stable and testable
              // (0.65 * 3 is 1.9500000000000002 in IEEE-754).
              Math.round(
                  clamp(
                      0.65 * Math.min(input.viewportWidth / contentW, input.viewportHeight / contentH),
                      1.5,
                      3,
                  ) * 100,
              ) / 100
            : Number.parseFloat(input.zoom);
    const safeRequested = Number.isFinite(requested) && requested > 0 ? requested : 1.5;
    let scale = Math.min(safeRequested, fitScale);
    if (fitScale < 1) scale = fitScale;
    if (!(scale > 0) || !Number.isFinite(scale)) scale = Math.min(1, fitScale);

    const cssW = Math.max(1, contentW * scale);
    const cssH = Math.max(1, contentH * scale);
    const devicePixelRatio = clamp(input.devicePixelRatio ?? 1, 1, 2.5);
    const maxLongSide = input.maxCanvasLongSide ?? 4096;
    const maxPixels = input.maxCanvasPixels ?? 8_000_000;
    let canvasWidth = Math.max(1, Math.round(cssW * devicePixelRatio));
    let canvasHeight = Math.max(1, Math.round(cssH * devicePixelRatio));
    const longSide = Math.max(canvasWidth, canvasHeight);
    const longSideLimit = longSide > maxLongSide ? maxLongSide / longSide : 1;
    const pixelLimit =
        canvasWidth * canvasHeight > maxPixels
            ? Math.sqrt(maxPixels / Math.max(1, canvasWidth * canvasHeight))
            : 1;
    const canvasScale = Math.min(1, longSideLimit, pixelLimit);
    if (canvasScale < 1) {
        canvasWidth = Math.max(1, Math.floor(canvasWidth * canvasScale));
        canvasHeight = Math.max(1, Math.floor(canvasHeight * canvasScale));
    }
    return {
        contentWidth: cssW,
        contentHeight: cssH,
        cardWidth: Math.max(cssW + 2 * padding, Math.min(availW, minCardWidth)),
        cardHeight: cssH + 2 * padding + footerHeight,
        canvasWidth,
        canvasHeight,
        scale,
        devicePixelRatio,
    };
}

export type BubblePlacement = 'above' | 'below' | 'left' | 'right';

export interface PopupPlacementInput {
    source: { x: number; y: number; w: number; h: number };
    cardWidth: number;
    cardHeight: number;
    viewportWidth: number;
    viewportHeight: number;
    insets?: Partial<PopupInsets>;
    gap?: number;
    margin?: number;
    /** Optional nav bar width that must stay clear on desktop. */
    reservedLeft?: number;
}

export interface PopupPlacementResult {
    x: number;
    y: number;
    placement: BubblePlacement;
    /** 0..1 estimate of how well the card fits in the chosen direction. */
    fit: number;
}

export function choosePopupPlacement(input: PopupPlacementInput): PopupPlacementResult {
    const insets = normalizeInsets(input.insets);
    const gap = Math.max(0, input.gap ?? 14);
    const margin = Math.max(0, input.margin ?? 8);
    const reservedLeft = Math.max(0, input.reservedLeft ?? 0);
    const leftBound = insets.left + margin + reservedLeft;
    const rightBound = input.viewportWidth - insets.right - margin;
    const topBound = insets.top + margin;
    const bottomBound = input.viewportHeight - insets.bottom - margin;
    const { source, cardWidth, cardHeight } = input;
    const centerX = source.x + source.w / 2;
    const centerY = source.y + source.h / 2;
    const directions: Array<{
        placement: BubblePlacement;
        space: number;
        dimension: number;
        rect: { x: number; y: number };
    }> = [
        {
            placement: 'above',
            space: source.y - gap - topBound,
            dimension: cardHeight,
            rect: { x: centerX - cardWidth / 2, y: source.y - gap - cardHeight },
        },
        {
            placement: 'below',
            space: bottomBound - (source.y + source.h + gap),
            dimension: cardHeight,
            rect: { x: centerX - cardWidth / 2, y: source.y + source.h + gap },
        },
        {
            placement: 'left',
            space: source.x - gap - leftBound,
            dimension: cardWidth,
            rect: { x: source.x - gap - cardWidth, y: centerY - cardHeight / 2 },
        },
        {
            placement: 'right',
            space: rightBound - (source.x + source.w + gap),
            dimension: cardWidth,
            rect: { x: source.x + source.w + gap, y: centerY - cardHeight / 2 },
        },
    ];
    let best = directions[0];
    let bestFit = -1;
    for (const direction of directions) {
        const fit = Math.max(0, Math.min(1, direction.space / Math.max(1, direction.dimension)));
        if (fit > bestFit) {
            best = direction;
            bestFit = fit;
        }
    }
    const x = clamp(best.rect.x, leftBound, Math.max(leftBound, rightBound - cardWidth));
    const y = clamp(best.rect.y, topBound, Math.max(topBound, bottomBound - cardHeight));
    return {
        x,
        y,
        placement: best.placement,
        fit: bestFit < 0 ? 0 : bestFit,
    };
}

export function findBubbleAt(
    bubbles: BubbleCandidate[],
    x: number,
    y: number,
    toleranceNatural: number,
): BubbleCandidate | null {
    if (!bubbles.length || !Number.isFinite(x) || !Number.isFinite(y)) return null;
    const tol = Number.isFinite(toleranceNatural) ? Math.max(0, toleranceNatural) : 0;

    // 1:1 parity with Android `BubbleGeometry.findBubbleAt`: when multiple candidates
    // contain `(x, y)` (e.g. a panel-sized box overlapping a tighter speech bubble),
    // prefer the smallest-area enclosing bubble (ties broken by higher score).
    let bestInside: BubbleCandidate | null = null;
    let bestInsideArea = Infinity;
    let bestOutside: BubbleCandidate | null = null;
    let bestOutsideDist = Infinity;
    let bestOutsideArea = Infinity;

    for (const bubble of bubbles) {
        const { rect } = bubble;
        const area = Math.max(0, rect.w) * Math.max(0, rect.h);
        if (x >= rect.x && x <= rect.x + rect.w && y >= rect.y && y <= rect.y + rect.h) {
            if (
                bestInside === null ||
                area < bestInsideArea - 1e-3 ||
                (Math.abs(area - bestInsideArea) <= 1e-3 && bubble.score > bestInside.score)
            ) {
                bestInside = bubble;
                bestInsideArea = area;
            }
            continue;
        }
        if (bestInside !== null) continue;
        const dx = Math.max(rect.x - x, 0, x - (rect.x + rect.w));
        const dy = Math.max(rect.y - y, 0, y - (rect.y + rect.h));
        const distance = Math.hypot(dx, dy);
        if (
            distance <= tol &&
            (bestOutside === null ||
                distance < bestOutsideDist - 1e-3 ||
                (Math.abs(distance - bestOutsideDist) <= 1e-3 && area < bestOutsideArea))
        ) {
            bestOutside = bubble;
            bestOutsideDist = distance;
            bestOutsideArea = area;
        }
    }
    return bestInside ?? bestOutside;
}

export function moveBubbleSelection(
    currentIndex: number,
    delta: number,
    total: number,
): number {
    if (total <= 0) return -1;
    if (currentIndex < 0) return delta >= 0 ? 0 : total - 1;
    return (currentIndex + delta + total * 4) % total;
}

export interface StickerPlacementInput {
    /** Source tight bubble bounding rect (`R_tight`) in visual-viewport CSS coordinates. */
    source: { x: number; y: number; w: number; h: number };
    /** Total CSS width of the sticker popup (canvas + horizontal bounds). */
    stickerWidth: number;
    /** Total CSS height of the sticker popup (canvas + optional pill footer). */
    stickerHeight: number;
    /** CSS width of the sticker image area (used to compute spring start scale). */
    contentWidth?: number;
    viewportWidth: number;
    viewportHeight: number;
    insets?: Partial<PopupInsets>;
    margin?: number;
    reservedLeft?: number;
}

export interface StickerPlacementResult {
    x: number;
    y: number;
    /** Translation offset from final sticker center back to `R_tight` center for 180ms grow animation. */
    originDx: number;
    originDy: number;
    /** Starting scale ratio (0.35..0.95) for elastic pop-out from `R_tight`. */
    initialScale: number;
}

/**
 * Computes in-place centered placement for `NATURAL_STICKER` mode:
 * centers directly over `R_tight` with minimal safe-area clamping so the
 * bubble pops out from its panel position without jumping across the page.
 */
export function chooseStickerPlacement(input: StickerPlacementInput): StickerPlacementResult {
    const insets = normalizeInsets(input.insets);
    const margin = Math.max(0, input.margin ?? 8);
    const reservedLeft = Math.max(0, input.reservedLeft ?? 0);
    const leftBound = insets.left + margin + reservedLeft;
    const rightBound = input.viewportWidth - insets.right - margin;
    const topBound = insets.top + margin;
    const bottomBound = input.viewportHeight - insets.bottom - margin;

    const { source, stickerWidth, stickerHeight } = input;
    const sourceCx = source.x + source.w * 0.5;
    const sourceCy = source.y + source.h * 0.5;
    const idealX = sourceCx - stickerWidth * 0.5;
    const idealY = sourceCy - stickerHeight * 0.5;
    const x = clamp(idealX, leftBound, Math.max(leftBound, rightBound - stickerWidth));
    const y = clamp(idealY, topBound, Math.max(topBound, bottomBound - stickerHeight));

    const targetCx = x + stickerWidth * 0.5;
    const targetCy = y + stickerHeight * 0.5;
    const refWidth = Math.max(1, input.contentWidth ?? stickerWidth);
    const initialScale = clamp(source.w / refWidth, 0.35, 0.95);

    return {
        x,
        y,
        originDx: sourceCx - targetCx,
        originDy: sourceCy - targetCy,
        initialScale,
    };
}

const STICKER_ZOOM_CYCLE: readonly BubbleMagnifierZoom[] = ['auto', '2', '2.5', '3', '1.5'];

export function cycleStickerZoom(current: BubbleMagnifierZoom): BubbleMagnifierZoom {
    const idx = STICKER_ZOOM_CYCLE.indexOf(current);
    if (idx < 0) return '2';
    return STICKER_ZOOM_CYCLE[(idx + 1) % STICKER_ZOOM_CYCLE.length];
}

function bubbleRectIou(a: BubbleRect, b: BubbleRect): number {
    const left = Math.max(a.x, b.x);
    const top = Math.max(a.y, b.y);
    const right = Math.min(a.x + a.w, b.x + b.w);
    const bottom = Math.min(a.y + a.h, b.y + b.h);
    if (right <= left || bottom <= top) return 0;
    const inter = (right - left) * (bottom - top);
    const union = a.w * a.h + b.w * b.h - inter;
    return union > 0 ? inter / union : 0;
}

function medianValues(values: number[]): number {
    if (values.length === 0) return 0;
    const sorted = [...values].sort((a, b) => a - b);
    const mid = Math.floor(sorted.length / 2);
    return sorted.length % 2 === 1 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

/**
 * Pure bounding-box deduplication across multi-band webtoon scans (score-descending
 * IoU > 0.5 or IoU > 0.3 with close centers, 1:1 with `dedupeBubblesC`).
 */
export function dedupeBubbles(bubbles: BubbleCandidate[]): BubbleCandidate[] {
    const sorted = [...bubbles].sort((a, b) => b.score - a.score);
    const kept: BubbleCandidate[] = [];
    for (const candidate of sorted) {
        const duplicate = kept.some((existing) => {
            const overlap = bubbleRectIou(existing.rect, candidate.rect);
            if (overlap > 0.5) return true;
            const existingCx = existing.rect.x + existing.rect.w / 2;
            const candidateCx = candidate.rect.x + candidate.rect.w / 2;
            const existingCy = existing.rect.y + existing.rect.h / 2;
            const candidateCy = candidate.rect.y + candidate.rect.h / 2;
            const distance = Math.hypot(existingCx - candidateCx, existingCy - candidateCy);
            return overlap > 0.3 && distance < Math.min(existing.rect.w, existing.rect.h) * 0.5;
        });
        if (!duplicate) kept.push(candidate);
    }
    return kept;
}

/**
 * Pure bounding-box reading-order sort (`rtl` / `ltr` row-banded order,
 * 1:1 with `sortBubblesC`).
 */
export function sortBubbles(
    bubbles: BubbleCandidate[],
    readingDirection: BubbleReadingDirection = 'rtl',
): BubbleCandidate[] {
    if (bubbles.length < 2) return [...bubbles];
    const tolerance = Math.max(12, 0.6 * medianValues(bubbles.map((bubble) => bubble.rect.h)));
    const sorted = [...bubbles].sort((a, b) => a.rect.y + a.rect.h / 2 - (b.rect.y + b.rect.h / 2));
    const bands: BubbleCandidate[][] = [];
    let currentBand: BubbleCandidate[] = [];
    let currentCenter = 0;
    for (const bubble of sorted) {
        const center = bubble.rect.y + bubble.rect.h / 2;
        if (currentBand.length === 0 || Math.abs(center - currentCenter) <= tolerance) {
            currentBand.push(bubble);
            currentCenter =
                currentBand.reduce((sum, item) => sum + item.rect.y + item.rect.h / 2, 0) / currentBand.length;
        } else {
            bands.push(currentBand);
            currentBand = [bubble];
            currentCenter = center;
        }
    }
    if (currentBand.length > 0) bands.push(currentBand);
    const ordered: BubbleCandidate[] = [];
    for (const band of bands) {
        band.sort((a, b) => {
            const ax = a.rect.x + a.rect.w / 2;
            const bx = b.rect.x + b.rect.w / 2;
            const delta = bx - ax;
            if (Math.abs(delta) > 1) return readingDirection === 'rtl' ? delta : -delta;
            return a.rect.y - b.rect.y;
        });
        ordered.push(...band);
    }
    return ordered;
}
