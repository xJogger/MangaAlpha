/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';

export type SwipeLogicalDirection = 'previous' | 'next';

export const READER_SWIPE_MIN_DISTANCE_PX = 48;
export const READER_SWIPE_AXIS_RATIO = 1.5;
export const READER_SWIPE_LONG_PRESS_MS = 600;
export const READER_SWIPE_CLICK_SUPPRESS_MS = 400;
export const READER_SWIPE_ZOOM_TOLERANCE = 1.01;
export const READER_SWIPE_OVERFLOW_TOLERANCE_PX = 1;
export const READER_SWIPE_BUBBLE_SUPPRESS_MS = 900;

let swipeSuppressedUntil = 0;

/**
 * Temporarily block page swipes after a long-press bubble action. The window
 * is module-level so touch listeners and the host interaction bridge can share
 * it without threading extra props through the upstream viewer.
 */
export function suppressReaderSwipeFor(ms: number = READER_SWIPE_BUBBLE_SUPPRESS_MS, now: number = Date.now()): void {
    swipeSuppressedUntil = Math.max(swipeSuppressedUntil, now + Math.max(0, ms));
}

export function isReaderSwipeSuppressed(now: number = Date.now()): boolean {
    return now < swipeSuppressedUntil;
}

/** Test hook for the vm-based unit suite. */
export function resetReaderSwipeSuppression(): void {
    swipeSuppressedUntil = 0;
}

const INTERACTIVE_SWIPE_TARGET_SELECTOR = [
    'button',
    'a',
    'input',
    'select',
    'textarea',
    'label',
    '[role="button"]',
    '[role="slider"]',
    '[role="dialog"]',
    '[role="alertdialog"]',
    '[role="menu"]',
    '[role="listbox"]',
    '.MuiModal-root',
    '.MuiDialog-root',
    '.MuiPopover-root',
    '.MuiMenu-root',
    '.MuiDrawer-root',
    '.MuiBackdrop-root',
    '[data-no-reader-swipe]',
].join(', ');

const ACTIVE_MODAL_SELECTOR = [
    '[role="dialog"]:not([aria-hidden="true"])',
    '[role="alertdialog"]:not([aria-hidden="true"])',
    '.MuiDialog-root:not([aria-hidden="true"])',
    '.MuiModal-root:not([aria-hidden="true"])',
].join(', ');

export interface TouchLike {
    identifier: number;
    clientX: number;
    clientY: number;
}

export interface TouchEventLike {
    target: EventTarget | null;
    touches: ArrayLike<TouchLike>;
    changedTouches: ArrayLike<TouchLike>;
}

export interface SwipeScrollElementLike {
    scrollWidth: number;
    clientWidth: number;
    addEventListener(
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | AddEventListenerOptions,
    ): void;
    removeEventListener(
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | EventListenerOptions,
    ): void;
}

export interface ClickSuppressTargetLike {
    addEventListener(
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | AddEventListenerOptions,
    ): void;
    removeEventListener(
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | EventListenerOptions,
    ): void;
}

export interface ReaderTouchSwipeOptions {
    getReadingMode: () => ReadingMode;
    getReadingDirection: () => ReadingDirection;
    onSwipe: (direction: SwipeLogicalDirection) => void;
    clickTarget?: ClickSuppressTargetLike | null;
    getVisualViewport?: () => { scale?: number } | null | undefined;
    getDocument?: () => Pick<Document, 'querySelector'> | null | undefined;
    now?: () => number;
    setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
    clearTimer?: (id: ReturnType<typeof setTimeout>) => void;
}

interface ActiveTouchState {
    identifier: number;
    startX: number;
    startY: number;
    startTime: number;
}

function findTouchById(touches: ArrayLike<TouchLike>, identifier: number): TouchLike | null {
    for (let i = 0; i < touches.length; i += 1) {
        const touch = touches[i];
        if (touch && touch.identifier === identifier) {
            return touch;
        }
    }
    return null;
}

export function isSwipePagedReadingMode(readingMode: ReadingMode): boolean {
    return readingMode === ReadingMode.SINGLE_PAGE || readingMode === ReadingMode.DOUBLE_PAGE;
}

export function isInteractiveSwipeTarget(target: EventTarget | null): boolean {
    if (!target || typeof target !== 'object') {
        return false;
    }
    const candidate = target as { closest?: (selector: string) => unknown; parentElement?: unknown };
    const element =
        typeof candidate.closest === 'function'
            ? candidate
            : (candidate.parentElement as { closest?: (selector: string) => unknown } | null | undefined);
    if (!element || typeof element.closest !== 'function') {
        return false;
    }
    return Boolean(element.closest(INTERACTIVE_SWIPE_TARGET_SELECTOR));
}

export function hasActiveReaderModal(
    doc: Pick<Document, 'querySelector'> | null | undefined = typeof document !== 'undefined' ? document : null,
): boolean {
    if (!doc || typeof doc.querySelector !== 'function') {
        return false;
    }
    return Boolean(doc.querySelector(ACTIVE_MODAL_SELECTOR));
}

export function isViewportZoomedOrHorizontallyScrollable(
    element: Pick<HTMLElement, 'scrollWidth' | 'clientWidth'>,
    visualViewport?: { scale?: number } | null,
): boolean {
    if (
        visualViewport &&
        typeof visualViewport.scale === 'number' &&
        visualViewport.scale > READER_SWIPE_ZOOM_TOLERANCE
    ) {
        return true;
    }
    return element.scrollWidth - element.clientWidth > READER_SWIPE_OVERFLOW_TOLERANCE_PX;
}

export function resolveSwipeDirection(
    dx: number,
    dy: number,
    readingDirection: ReadingDirection,
    durationMs: number = 0,
): SwipeLogicalDirection | null {
    if (!Number.isFinite(dx) || !Number.isFinite(dy)) {
        return null;
    }
    const absDx = Math.abs(dx);
    const absDy = Math.abs(dy);
    if (
        durationMs > READER_SWIPE_LONG_PRESS_MS &&
        absDx < READER_SWIPE_MIN_DISTANCE_PX &&
        absDy < READER_SWIPE_MIN_DISTANCE_PX
    ) {
        return null;
    }
    if (absDx < READER_SWIPE_MIN_DISTANCE_PX || absDx < READER_SWIPE_AXIS_RATIO * absDy) {
        return null;
    }
    if (dx > 0) {
        return readingDirection === ReadingDirection.RTL ? 'next' : 'previous';
    }
    return readingDirection === ReadingDirection.RTL ? 'previous' : 'next';
}

export function attachReaderTouchSwipe(
    element: SwipeScrollElementLike,
    options: ReaderTouchSwipeOptions,
): () => void {
    const clickTarget =
        options.clickTarget !== undefined
            ? options.clickTarget
            : typeof window !== 'undefined'
              ? window
              : element;
    const getVisualViewport =
        options.getVisualViewport ?? (() => (typeof window !== 'undefined' ? window.visualViewport : undefined));
    const getDocument =
        options.getDocument ?? (() => (typeof document !== 'undefined' ? document : undefined));
    const nowFn = options.now ?? (() => Date.now());
    const setTimer = options.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms));
    const clearTimer = options.clearTimer ?? ((id: ReturnType<typeof setTimeout>) => clearTimeout(id));

    let activeTouch: ActiveTouchState | null = null;
    let clickSuppressTimer: ReturnType<typeof setTimeout> | undefined;
    let activeClickSuppressor: ((event: Event) => void) | undefined;

    const clearClickSuppressor = () => {
        if (clickSuppressTimer !== undefined) {
            clearTimer(clickSuppressTimer);
            clickSuppressTimer = undefined;
        }
        if (activeClickSuppressor && clickTarget) {
            clickTarget.removeEventListener('click', activeClickSuppressor, true);
        }
        activeClickSuppressor = undefined;
    };

    const armClickSuppressor = () => {
        clearClickSuppressor();
        if (!clickTarget) {
            return;
        }
        const suppress = (event: Event) => {
            if (typeof event.preventDefault === 'function') {
                event.preventDefault();
            }
            if (typeof event.stopPropagation === 'function') {
                event.stopPropagation();
            }
            const immediateEvent = event as Event & { stopImmediatePropagation?: () => void };
            if (typeof immediateEvent.stopImmediatePropagation === 'function') {
                immediateEvent.stopImmediatePropagation();
            }
            clearClickSuppressor();
        };
        activeClickSuppressor = suppress;
        clickTarget.addEventListener('click', suppress, true);
        clickSuppressTimer = setTimer(clearClickSuppressor, READER_SWIPE_CLICK_SUPPRESS_MS);
    };

    const isGestureBlocked = (target: EventTarget | null): boolean => {
        if (!isSwipePagedReadingMode(options.getReadingMode())) {
            return true;
        }
        if (isReaderSwipeSuppressed(nowFn())) {
            return true;
        }
        if (hasActiveReaderModal(getDocument())) {
            return true;
        }
        if (isInteractiveSwipeTarget(target)) {
            return true;
        }
        if (isViewportZoomedOrHorizontallyScrollable(element, getVisualViewport())) {
            return true;
        }
        return false;
    };

    const handleTouchStart = (rawEvent: Event) => {
        clearClickSuppressor();
        const event = rawEvent as unknown as TouchEventLike;
        if (event.touches.length !== 1) {
            activeTouch = null;
            return;
        }
        if (isGestureBlocked(event.target)) {
            activeTouch = null;
            return;
        }
        const touch = event.touches[0];
        if (!touch) {
            activeTouch = null;
            return;
        }
        activeTouch = {
            identifier: touch.identifier,
            startX: touch.clientX,
            startY: touch.clientY,
            startTime: nowFn(),
        };
    };

    const handleTouchMove = (rawEvent: Event) => {
        if (!activeTouch) {
            return;
        }
        const event = rawEvent as unknown as TouchEventLike;
        if (
            event.touches.length !== 1 ||
            !isSwipePagedReadingMode(options.getReadingMode()) ||
            hasActiveReaderModal(getDocument()) ||
            isViewportZoomedOrHorizontallyScrollable(element, getVisualViewport())
        ) {
            activeTouch = null;
            return;
        }
        if (!findTouchById(event.touches, activeTouch.identifier)) {
            activeTouch = null;
        }
    };

    const handleTouchEnd = (rawEvent: Event) => {
        const tracked = activeTouch;
        activeTouch = null;
        if (!tracked) {
            return;
        }
        const event = rawEvent as unknown as TouchEventLike;
        if (event.touches.length > 0) {
            return;
        }
        if (
            !isSwipePagedReadingMode(options.getReadingMode()) ||
            isReaderSwipeSuppressed(nowFn()) ||
            hasActiveReaderModal(getDocument()) ||
            isViewportZoomedOrHorizontallyScrollable(element, getVisualViewport())
        ) {
            return;
        }
        const touch = findTouchById(event.changedTouches, tracked.identifier);
        if (!touch) {
            return;
        }
        const dx = touch.clientX - tracked.startX;
        const dy = touch.clientY - tracked.startY;
        const durationMs = nowFn() - tracked.startTime;
        const direction = resolveSwipeDirection(dx, dy, options.getReadingDirection(), durationMs);
        if (!direction) {
            return;
        }
        armClickSuppressor();
        options.onSwipe(direction);
    };

    const handleTouchCancel = () => {
        activeTouch = null;
    };

    element.addEventListener('touchstart', handleTouchStart, { passive: true });
    element.addEventListener('touchmove', handleTouchMove, { passive: true });
    element.addEventListener('touchend', handleTouchEnd, { passive: true });
    element.addEventListener('touchcancel', handleTouchCancel, { passive: true });

    return () => {
        activeTouch = null;
        clearClickSuppressor();
        element.removeEventListener('touchstart', handleTouchStart, false);
        element.removeEventListener('touchmove', handleTouchMove, false);
        element.removeEventListener('touchend', handleTouchEnd, false);
        element.removeEventListener('touchcancel', handleTouchCancel, false);
    };
}
