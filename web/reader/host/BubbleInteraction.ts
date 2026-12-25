/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import {
    buildStage3PrewarmVerdictKey,
    clearStage3PrewarmVerdict,
    getStage3PrewarmVerdict,
    setStage3PrewarmVerdict,
    shouldAllowContextMenuPassThroughFromVerdict,
    shouldStartStage3Prewarm,
    STAGE3_PREWARM_DELAY_MS,
    STAGE3_PREWARM_MOVE_TOLERANCE_PX,
    STAGE3_PREWARM_VERDICT_TTL_MS,
    type Stage3PrewarmEligibility,
    type Stage3PrewarmVerdict,
} from './BubbleDetectionService.ts';
import { suppressReaderSwipeFor } from './ReaderSwipeGesture.ts';

export {
    buildStage3PrewarmVerdictKey,
    clearStage3PrewarmVerdict,
    getStage3PrewarmVerdict,
    setStage3PrewarmVerdict,
    shouldAllowContextMenuPassThroughFromVerdict,
    shouldStartStage3Prewarm,
    STAGE3_PREWARM_DELAY_MS,
    STAGE3_PREWARM_MOVE_TOLERANCE_PX,
    STAGE3_PREWARM_VERDICT_TTL_MS,
    type Stage3PrewarmEligibility,
    type Stage3PrewarmVerdict,
};

export type BubbleClickHandler = (event: MouseEvent) => boolean;

export const BLANK_TAP_REPLAY_MAX_AGE_MS = 420;
export const BLANK_TAP_REPLAY_MAX_SCROLL_DELTA = 6;

export interface PendingBlankTapIntent {
    generation: number;
    clientX: number;
    clientY: number;
    scrollX: number;
    scrollY: number;
    timestampMs: number;
    wasPopupOpenAtTap: boolean;
}

export interface BlankTapReplayCheckOptions {
    currentScrollX?: number;
    currentScrollY?: number;
    isPopupOpen?: boolean;
    routeUnchanged?: boolean;
    maxAgeMs?: number;
    maxScrollDelta?: number;
}

interface BubbleController {
    toggleAtViewportCenter: () => void;
    close: () => void;
    isOpen: () => boolean;
}

let clickHandler: BubbleClickHandler | null = null;
let controller: BubbleController | null = null;
let suppressClickUntil = 0;
let freeLoupeActive = false;
let syntheticBlankTapEvents = new WeakSet<Event>();

/**
 * Marks a synthetic blank-tap replay event so `consumeBubbleClick` lets it pass
 * straight through to Suwayomi's reader click handler without re-entry loops.
 */
export function markSyntheticBlankTapEvent(event: Event): void {
    syntheticBlankTapEvents.add(event);
}

export function isSyntheticBlankTapEvent(event: Event | null | undefined): boolean {
    return Boolean(event && syntheticBlankTapEvents.has(event));
}

/**
 * C4 pure veto-replay guard: replays a swallowed blank tap when Worker Stage-3
 * asynchronously rejects a false Stage-1 candidate within 420ms, strictly while
 * no popup was open at tap time, generation matches, no popup/route changed,
 * and scroll stayed within ±6px.
 */
export function maybeReplaySwallowedReaderTapOnStage3Veto(
    intent: PendingBlankTapIntent | null | undefined,
    currentGeneration: number,
    nowMs: number,
    dispatchReaderBlankTap: (clientX: number, clientY: number) => void,
    options?: BlankTapReplayCheckOptions,
): boolean {
    if (!intent) return false;
    if (intent.wasPopupOpenAtTap) return false;
    if (intent.generation !== currentGeneration) return false;
    if (options?.isPopupOpen === true) return false;
    if (options?.routeUnchanged === false) return false;
    if (!Number.isFinite(nowMs) || !Number.isFinite(intent.timestampMs)) return false;
    const maxAge = options?.maxAgeMs ?? BLANK_TAP_REPLAY_MAX_AGE_MS;
    const ageMs = nowMs - intent.timestampMs;
    if (ageMs < 0 || ageMs > maxAge) return false;
    if (!Number.isFinite(intent.clientX) || !Number.isFinite(intent.clientY)) return false;

    const currentScrollX =
        options?.currentScrollX !== undefined
            ? options.currentScrollX
            : typeof window !== 'undefined'
              ? window.scrollX || 0
              : intent.scrollX;
    const currentScrollY =
        options?.currentScrollY !== undefined
            ? options.currentScrollY
            : typeof window !== 'undefined'
              ? window.scrollY || 0
              : intent.scrollY;
    if (!Number.isFinite(currentScrollX) || !Number.isFinite(currentScrollY)) return false;
    const maxScroll = options?.maxScrollDelta ?? BLANK_TAP_REPLAY_MAX_SCROLL_DELTA;
    if (
        Math.abs(currentScrollX - intent.scrollX) > maxScroll ||
        Math.abs(currentScrollY - intent.scrollY) > maxScroll
    ) {
        return false;
    }

    dispatchReaderBlankTap(intent.clientX, intent.clientY);
    return true;
}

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
    if (isSyntheticBlankTapEvent(event)) {
        return false;
    }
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
    syntheticBlankTapEvents = new WeakSet<Event>();
    clearStage3PrewarmVerdict();
}
