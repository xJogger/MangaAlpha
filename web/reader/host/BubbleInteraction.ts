/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { suppressReaderSwipeFor } from './ReaderSwipeGesture.ts';

export type BubbleClickHandler = (event: MouseEvent) => boolean;

interface BubbleController {
    toggleAtViewportCenter: () => void;
    close: () => void;
    isOpen: () => boolean;
}

let clickHandler: BubbleClickHandler | null = null;
let controller: BubbleController | null = null;
let suppressClickUntil = 0;
let freeLoupeActive = false;

/**
 * Bridge between the upstream `ReaderViewer` click predicate and the host
 * magnifier component. Keeping this in a tiny module avoids threading new
 * props through the entire upstream viewer tree.
 */
export function registerBubbleClickHandler(handler: BubbleClickHandler): () => void {
    clickHandler = handler;
    return () => {
        if (clickHandler === handler) clickHandler = null;
    };
}

export function consumeBubbleClick(event: MouseEvent): boolean {
    if (Date.now() < suppressClickUntil) {
        if (typeof event.preventDefault === 'function') event.preventDefault();
        return true;
    }
    return clickHandler ? clickHandler(event) : false;
}

/** Suppress the synthetic click after a long-press/right-click opened the popup. */
export function suppressBubbleClickFor(ms: number = 800, now: number = Date.now()): void {
    suppressClickUntil = Math.max(suppressClickUntil, now + Math.max(0, ms));
}

/** Prevent a long-press drag from turning into a page swipe. */
export function suppressBubbleSwipeFor(ms: number = 900): void {
    if (typeof window !== 'undefined') {
        suppressReaderSwipeFor(ms);
    }
}

export function registerBubbleController(next: BubbleController): () => void {
    controller = next;
    return () => {
        if (controller === next) controller = null;
    };
}

export function toggleBubbleAtViewportCenter(): void {
    if (!controller) return;
    if (controller.isOpen()) {
        controller.close();
        return;
    }
    controller.toggleAtViewportCenter();
}

export function closeBubbleMagnifier(): void {
    controller?.close();
}

export function isBubbleMagnifierOpen(): boolean {
    return controller?.isOpen() ?? false;
}

export function setFreeLoupeActive(active: boolean): void {
    freeLoupeActive = Boolean(active);
}

export function isFreeLoupeActive(): boolean {
    return freeLoupeActive;
}

/** Test hook: clear module-level state without importing React. */
export function resetBubbleInteractionForTests(): void {
    clickHandler = null;
    controller = null;
    suppressClickUntil = 0;
    freeLoupeActive = false;
}
