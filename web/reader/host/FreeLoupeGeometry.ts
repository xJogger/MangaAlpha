/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/**
 * Pure geometry, placement, zoom, and interaction predicates for the zero-AI /
 * zero-WASM free local loupe (`ReaderFreeLoupe`).
 *
 * Intentionally free of React, MUI, Worker, and WASM imports so Node's
 * type-stripping runner can exercise every invariant directly.
 */

import {
    clampFreeLoupeZoom,
    FREE_LOUPE_ZOOM_STEP,
    type FreeLoupeSizePreset,
    type MagnifierMode,
} from './BubbleDetectorTypes.ts';
import type { PopupInsets } from './BubbleGeometry.ts';

export const FREE_LOUPE_LONG_PRESS_MS = 350;
export const FREE_LOUPE_LONG_PRESS_MOVE_TOLERANCE_PX = 12;
export const FREE_LOUPE_TOUCH_FINGER_CLEARANCE_PX = 76;
export const FREE_LOUPE_TOUCH_SIDE_CLEARANCE_PX = 56;
export const FREE_LOUPE_VIEWPORT_MARGIN_PX = 10;
export const FREE_LOUPE_MAX_DPR = 2.5;
export const FREE_LOUPE_MAX_CANVAS_SIDE = 2048;

export const FREE_LOUPE_SIZE_DIMS: Readonly<
    Record<FreeLoupeSizePreset, Readonly<{ width: number; height: number }>>
> = Object.freeze({
    compact: Object.freeze({ width: 260, height: 180 }),
    medium: Object.freeze({ width: 320, height: 220 }),
    large: Object.freeze({ width: 400, height: 275 }),
});

function clamp(value: number, min: number, max: number): number {
    if (max < min) return min;
    return value < min ? min : value > max ? max : value;
}

function normalizeInsets(insets: Partial<PopupInsets> | undefined): PopupInsets {
    return {
        top: Math.max(0, insets?.top ?? 0),
        right: Math.max(0, insets?.right ?? 0),
        bottom: Math.max(0, insets?.bottom ?? 0),
        left: Math.max(0, insets?.left ?? 0),
    };
}

export interface FreeLoupeDimensionsInput {
    viewportWidth: number;
    viewportHeight: number;
    insets?: Partial<PopupInsets>;
    margin?: number;
    reservedLeft?: number;
    sizePreset?: FreeLoupeSizePreset;
    isTouch?: boolean;
}

export interface FreeLoupeDimensions {
    width: number;
    height: number;
}

export function computeFreeLoupeDimensions(input: FreeLoupeDimensionsInput): FreeLoupeDimensions {
    const insets = normalizeInsets(input.insets);
    const margin = Math.max(0, input.margin ?? FREE_LOUPE_VIEWPORT_MARGIN_PX);
    const reservedLeft = Math.max(0, input.reservedLeft ?? 0);
    const availW = Math.max(
        1,
        Math.floor(input.viewportWidth - insets.left - insets.right - reservedLeft - margin * 2),
    );
    const availH = Math.max(
        1,
        Math.floor(input.viewportHeight - insets.top - insets.bottom - margin * 2),
    );
    const preset = input.sizePreset ?? 'medium';
    const base = FREE_LOUPE_SIZE_DIMS[preset] ?? FREE_LOUPE_SIZE_DIMS.medium;
    const isNarrowOrTouch = Boolean(input.isTouch) || input.viewportWidth < 640;

    if (isNarrowOrTouch) {
        const ratio = base.height / base.width;
        const maxTouchW = Math.min(availW, Math.max(200, Math.round(availW * 0.88)));
        const width = Math.max(1, Math.min(availW, Math.min(base.width, maxTouchW)));
        const maxTouchH = Math.max(96, Math.floor(availH * 0.36));
        const desiredH = Math.round(width * ratio);
        const height = Math.max(1, Math.min(availH, Math.min(base.height, Math.min(desiredH, maxTouchH))));
        return { width, height };
    }

    const width = Math.max(1, Math.min(availW, base.width));
    const maxDesktopH = Math.max(120, Math.floor(availH * 0.65));
    const height = Math.max(1, Math.min(availH, Math.min(base.height, maxDesktopH)));
    return { width, height };
}

export type FreeLoupePlacementKind = 'centered' | 'above' | 'below' | 'right' | 'left';

export interface FreeLoupePlacementInput {
    pointerX: number;
    pointerY: number;
    lensWidth: number;
    lensHeight: number;
    viewportWidth: number;
    viewportHeight: number;
    insets?: Partial<PopupInsets>;
    margin?: number;
    reservedLeft?: number;
    isTouch?: boolean;
    touchClearance?: number;
}

export interface FreeLoupePlacementResult {
    x: number;
    y: number;
    placement: FreeLoupePlacementKind;
}

/**
 * Computes viewport-safe coordinates for the rounded-rectangle free loupe:
 * - Desktop: centered directly over the cursor (clamped inside safe bounds) so
 *   the reader's gaze stays on the target text.
 * - Mobile touch: offset upward above the fingertip (`touchClearance`) so the
 *   finger never obscures the magnified view; near the top edge smoothly flips
 *   below (or to the side on short landscape screens) and always stays in-bounds.
 */
export function computeFreeLoupePlacement(input: FreeLoupePlacementInput): FreeLoupePlacementResult {
    const insets = normalizeInsets(input.insets);
    const margin = Math.max(0, input.margin ?? FREE_LOUPE_VIEWPORT_MARGIN_PX);
    const reservedLeft = Math.max(0, input.reservedLeft ?? 0);
    const leftBound = insets.left + margin + reservedLeft;
    const rightBound = input.viewportWidth - insets.right - margin;
    const topBound = insets.top + margin;
    const bottomBound = input.viewportHeight - insets.bottom - margin;
    const maxX = Math.max(leftBound, rightBound - input.lensWidth);
    const maxY = Math.max(topBound, bottomBound - input.lensHeight);

    if (!input.isTouch) {
        return {
            x: clamp(input.pointerX - input.lensWidth * 0.5, leftBound, maxX),
            y: clamp(input.pointerY - input.lensHeight * 0.5, topBound, maxY),
            placement: 'centered',
        };
    }

    const clearance = Math.max(0, input.touchClearance ?? FREE_LOUPE_TOUCH_FINGER_CLEARANCE_PX);
    const centeredX = clamp(input.pointerX - input.lensWidth * 0.5, leftBound, maxX);
    const aboveY = input.pointerY - clearance - input.lensHeight;
    if (aboveY >= topBound) {
        return {
            x: centeredX,
            y: clamp(aboveY, topBound, maxY),
            placement: 'above',
        };
    }

    const belowY = input.pointerY + clearance;
    if (belowY + input.lensHeight <= bottomBound) {
        return {
            x: centeredX,
            y: clamp(belowY, topBound, maxY),
            placement: 'below',
        };
    }

    // Short landscape viewport where neither pure above nor pure below fits with clearance:
    // shift horizontally clear of the finger if room allows.
    const sideClearance = FREE_LOUPE_TOUCH_SIDE_CLEARANCE_PX;
    const rightX = input.pointerX + sideClearance;
    const leftX = input.pointerX - sideClearance - input.lensWidth;
    const centeredY = clamp(input.pointerY - input.lensHeight * 0.5, topBound, maxY);
    if (rightX + input.lensWidth <= rightBound) {
        return {
            x: clamp(rightX, leftBound, maxX),
            y: centeredY,
            placement: 'right',
        };
    }
    if (leftX >= leftBound) {
        return {
            x: clamp(leftX, leftBound, maxX),
            y: centeredY,
            placement: 'left',
        };
    }

    const spaceAbove = input.pointerY - topBound;
    const spaceBelow = bottomBound - input.pointerY;
    if (spaceBelow >= spaceAbove) {
        return {
            x: centeredX,
            y: clamp(belowY, topBound, maxY),
            placement: 'below',
        };
    }
    return {
        x: centeredX,
        y: clamp(aboveY, topBound, maxY),
        placement: 'above',
    };
}

export interface FreeLoupeDrawPlanInput {
    naturalX: number;
    naturalY: number;
    naturalWidth: number;
    naturalHeight: number;
    /** Client pixels per natural pixel from `computeImageContentRect`. */
    contentScale: number;
    lensWidth: number;
    lensHeight: number;
    zoom: number;
    devicePixelRatio?: number;
}

export interface FreeLoupeDrawPlan {
    /** Source crop strictly clamped inside `[0, naturalWidth] x [0, naturalHeight]`. */
    sx: number;
    sy: number;
    sw: number;
    sh: number;
    /** Destination sub-rectangle in canvas backing pixels. */
    dx: number;
    dy: number;
    dw: number;
    dh: number;
    canvasWidth: number;
    canvasHeight: number;
    dpr: number;
    zoom: number;
}

/**
 * Computes exact Canvas 2D `drawImage` coordinates so `(naturalX, naturalY)`
 * stays dead-center inside the loupe even right against page borders, without
 * ever passing negative or out-of-bounds source rectangles (WebKit safe).
 */
export function computeFreeLoupeDrawPlan(input: FreeLoupeDrawPlanInput): FreeLoupeDrawPlan | null {
    if (
        !(input.naturalWidth > 0) ||
        !(input.naturalHeight > 0) ||
        !(input.contentScale > 0) ||
        !(input.lensWidth > 0) ||
        !(input.lensHeight > 0) ||
        !Number.isFinite(input.naturalX) ||
        !Number.isFinite(input.naturalY) ||
        !Number.isFinite(input.contentScale)
    ) {
        return null;
    }

    const zoom = clampFreeLoupeZoom(input.zoom);
    const dpr = clamp(
        Number.isFinite(input.devicePixelRatio ?? 1) ? (input.devicePixelRatio ?? 1) : 1,
        1,
        FREE_LOUPE_MAX_DPR,
    );
    let canvasWidth = Math.max(1, Math.round(input.lensWidth * dpr));
    let canvasHeight = Math.max(1, Math.round(input.lensHeight * dpr));
    const maxSide = Math.max(canvasWidth, canvasHeight);
    if (maxSide > FREE_LOUPE_MAX_CANVAS_SIDE) {
        const down = FREE_LOUPE_MAX_CANVAS_SIDE / maxSide;
        canvasWidth = Math.max(1, Math.floor(canvasWidth * down));
        canvasHeight = Math.max(1, Math.floor(canvasHeight * down));
    }

    const natSpanW = input.lensWidth / (input.contentScale * zoom);
    const natSpanH = input.lensHeight / (input.contentScale * zoom);
    if (!(natSpanW > 0) || !(natSpanH > 0) || !Number.isFinite(natSpanW) || !Number.isFinite(natSpanH)) {
        return null;
    }

    const rawLeft = input.naturalX - natSpanW * 0.5;
    const rawTop = input.naturalY - natSpanH * 0.5;
    const rawRight = rawLeft + natSpanW;
    const rawBottom = rawTop + natSpanH;

    const sx = clamp(rawLeft, 0, input.naturalWidth);
    const sy = clamp(rawTop, 0, input.naturalHeight);
    const sRight = clamp(rawRight, 0, input.naturalWidth);
    const sBottom = clamp(rawBottom, 0, input.naturalHeight);
    const sw = Math.max(0, sRight - sx);
    const sh = Math.max(0, sBottom - sy);

    const scaleX = canvasWidth / natSpanW;
    const scaleY = canvasHeight / natSpanH;
    const dx = (sx - rawLeft) * scaleX;
    const dy = (sy - rawTop) * scaleY;
    const dw = sw * scaleX;
    const dh = sh * scaleY;

    return {
        sx,
        sy,
        sw,
        sh,
        dx,
        dy,
        dw,
        dh,
        canvasWidth,
        canvasHeight,
        dpr,
        zoom,
    };
}

/**
 * Mouse wheel live zoom stepping (`1.5x ~ 4.0x`, step `0.25x`).
 * Negative `deltaY` (scroll up) zooms in; positive `deltaY` (scroll down) zooms out.
 */
export function stepFreeLoupeZoom(currentZoom: number, wheelDeltaY: number): number {
    const safeCurrent = clampFreeLoupeZoom(currentZoom);
    if (!Number.isFinite(wheelDeltaY) || wheelDeltaY === 0) return safeCurrent;
    const direction = wheelDeltaY < 0 ? 1 : -1;
    return clampFreeLoupeZoom(safeCurrent + direction * FREE_LOUPE_ZOOM_STEP);
}

export function formatFreeLoupeZoom(zoom: number): string {
    const safe = clampFreeLoupeZoom(zoom);
    return `${Number(safe.toFixed(2))}x`;
}

export interface FreeLoupeCapabilities {
    /** PC hold hotkey (default Z) triggers free loupe. */
    hotkey: boolean;
    /** PC plain right-button drag triggers free loupe (Shift+Right passes native menu). */
    rightDrag: boolean;
    /** Mobile single-finger long-press (~350ms) + drag triggers free loupe. */
    touchLongPress: boolean;
}

/**
 * Resolves active free-loupe trigger capabilities across all 3 magnifier modes (1C + E1):
 * - `'off'`: zero listeners, zero interference.
 * - `'loupe'`: full PC (hotkey + right-drag) and mobile touch (long-press + drag),
 *   100% independent of WASM SIMD hardware support.
 * - `'bubble'`: Decision E1 — preserves AI bubble click/right-click/long-press while
 *   allowing PC hold-hotkey (`Z`) to temporarily inspect non-bubble fine print.
 */
export function resolveFreeLoupeCapabilities(
    mode: MagnifierMode,
    bubbleHardwareSupported: boolean = true,
): FreeLoupeCapabilities {
    if (mode === 'loupe') {
        return { hotkey: true, rightDrag: true, touchLongPress: true };
    }
    if (mode === 'bubble' && bubbleHardwareSupported) {
        return { hotkey: true, rightDrag: false, touchLongPress: false };
    }
    return { hotkey: false, rightDrag: false, touchLongPress: false };
}

/**
 * Shift+Right-Click rescue hatch: always passes the native browser context menu
 * through even when free loupe `'loupe'` mode is active.
 */
export function shouldAllowNativeContextMenu(
    event: { shiftKey?: boolean },
    capabilities: FreeLoupeCapabilities,
): boolean {
    if (!capabilities.rightDrag) return true;
    return Boolean(event.shiftKey);
}

/**
 * Prevents the free loupe hotkey (e.g. `Z`) from stealing keystrokes when an
 * input, textarea, select, or contentEditable element has focus.
 */
export function isEditableKeyboardTarget(target: EventTarget | null): boolean {
    if (!target || typeof target !== 'object') return false;
    const el = target as {
        tagName?: string;
        isContentEditable?: boolean;
        getAttribute?: (name: string) => string | null;
        closest?: (selector: string) => unknown;
    };
    const tag = typeof el.tagName === 'string' ? el.tagName.toUpperCase() : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
    if (el.isContentEditable === true) return true;
    if (typeof el.getAttribute === 'function') {
        const ce = el.getAttribute('contenteditable');
        if (ce !== null && ce.toLowerCase() !== 'false') return true;
        if (el.getAttribute('role') === 'textbox') return true;
    }
    if (typeof el.closest === 'function') {
        if (el.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"]')) {
            return true;
        }
    }
    return false;
}

export function shouldCancelTouchLongPress(
    startX: number,
    startY: number,
    currentX: number,
    currentY: number,
    touchCount: number,
    tolerancePx: number = FREE_LOUPE_LONG_PRESS_MOVE_TOLERANCE_PX,
): boolean {
    if (touchCount !== 1) return true;
    if (
        !Number.isFinite(startX) ||
        !Number.isFinite(startY) ||
        !Number.isFinite(currentX) ||
        !Number.isFinite(currentY)
    ) {
        return true;
    }
    return Math.hypot(currentX - startX, currentY - startY) > Math.max(0, tolerancePx);
}

/** Two-finger touch immediately cancels an active touch loupe to yield 100% to native pinch-zoom. */
export function shouldCancelActiveTouchLoupe(touchCount: number): boolean {
    return touchCount !== 1;
}

/**
 * Pierces transparent reader overlays via `document.elementsFromPoint` to find
 * the underlying decoded `<img data-reader-page-image="true">` element without
 * importing any AI/WASM bubble modules.
 */
export function findFreeLoupePageImageAt(clientX: number, clientY: number): HTMLImageElement | null {
    if (typeof document === 'undefined') return null;
    const candidates =
        typeof document.elementsFromPoint === 'function'
            ? document.elementsFromPoint(clientX, clientY)
            : [document.elementFromPoint(clientX, clientY)];
    for (const candidate of candidates) {
        if (!candidate) continue;
        const dataset = (candidate as { dataset?: DOMStringMap }).dataset;
        if (
            dataset?.readerPageImage === 'true' &&
            ((typeof HTMLImageElement !== 'undefined' && candidate instanceof HTMLImageElement) ||
                (candidate as { tagName?: string }).tagName?.toUpperCase() === 'IMG')
        ) {
            return candidate as HTMLImageElement;
        }
        const closest =
            typeof (candidate as { closest?: (selector: string) => Element | null }).closest === 'function'
                ? (candidate as Element).closest('img[data-reader-page-image="true"]')
                : null;
        if (closest) return closest as HTMLImageElement;
    }
    return null;
}
