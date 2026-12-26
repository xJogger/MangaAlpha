/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.9)

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import CloseIcon from '@mui/icons-material/Close';
import ChevronLeftIcon from '@mui/icons-material/ChevronLeft';
import ChevronRightIcon from '@mui/icons-material/ChevronRight';
import { useTheme } from '@mui/material/styles';
import { useDisableAllHotkeysWhileMounted } from '@/features/hotkeys/Hotkeys.utils.ts';
import { useNavBarContext } from '@/features/navigation-bar/NavbarContext.tsx';
import { ReaderHotkey } from '@/features/reader/Reader.types.ts';
import {
    useReaderChaptersStore,
    useReaderOverlayStore,
    useReaderPagesStore,
    useReaderSettingsStore,
} from '@/features/reader/stores/ReaderStore.ts';
import {
    canUseBubbleMagnifier,
    cancelBubbleDetection,
    detectClickCandidateSync,
    detectForImage,
    detectLocalForImage,
    getBubbleDetectorSourceToken,
    getBubbleReadingDirection,
    getCachedBubbles,
    isImageDrawableSync,
    isMainThreadWasmReady,
    LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE,
    preloadBubbleModelAsset,
    prewarmStage3VerdictForImage,
    probeLocalBubbleCandidateSync,
    probeStage3VerdictForImage,
    probeTapCenteredNeuralBubble,
    releaseBubbleWorkerArena,
    renderNaturalStickerForImage,
    setBubbleMagnifierEnabled,
    warmMainThreadWasm,
    warmUnfilteredImage,
} from '@/host/BubbleDetectionService.ts';
import {
    choosePopupPlacement,
    chooseStickerPlacement,
    clientToNatural,
    computeCropRect,
    computeImageContentRect,
    computePopupScale,
    findBubbleAt,
    moveBubbleSelection,
    naturalRectToClient,
} from '@/host/BubbleGeometry.ts';
import {
    buildStage3PrewarmVerdictKey,
    clearStage3PrewarmVerdict,
    getStage3PrewarmVerdict,
    isFreeLoupeActive,
    markSyntheticBlankTapEvent,
    maybeReplaySwallowedReaderTapOnStage3Veto,
    registerBubbleClickHandler,
    registerBubbleController,
    setStage3PrewarmVerdict,
    shouldAllowContextMenuPassThroughFromVerdict,
    shouldStartStage3Prewarm,
    STAGE3_PREWARM_DELAY_MS,
    STAGE3_PREWARM_MOVE_TOLERANCE_PX,
    suppressBubbleClickFor,
    suppressBubbleSwipeFor,
    type PendingBlankTapIntent,
    type Stage3PrewarmVerdict,
} from '@/host/BubbleInteraction.ts';
import {
    isBubbleZoomHardwareSupported,
    sanitizeBubbleSettings,
    type BubbleCandidate,
    type BubbleMagnifierZoom,
    type BubbleRect,
} from '@/host/BubbleDetectorTypes.ts';
import { measureSafeAreaInsets } from '@/host/ReaderImageFilterService.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export interface OpenPopup {
    img: HTMLImageElement;
    bubbles: BubbleCandidate[];
    index: number;
    token: string;
    point: { x: number; y: number };
    localOnly: boolean;
    openedByHover?: boolean;
    fullPageRefined?: boolean;
}

export interface LocalPopupCommitCheck {
    reqId: number;
    currentReqSeq: number;
    enabled: boolean;
    overlayVisible: boolean;
    blockingModal: boolean;
    imgConnected: boolean;
    startToken: string;
    currentToken: string;
}

/**
 * Pure guard (`Rev-P2-5`) preventing late `openLocalAt` async completions from
 * resurfacing ghost popups after close, page flip, filter/layout change,
 * overlay toggle, or a newer click.
 */
export function shouldCommitLocalPopup(check: LocalPopupCommitCheck): boolean {
    return (
        check.reqId === check.currentReqSeq &&
        check.enabled &&
        !check.overlayVisible &&
        !check.blockingModal &&
        check.imgConnected &&
        check.currentToken === check.startToken
    );
}

export interface ScreenRect {
    x: number;
    y: number;
    w: number;
    h: number;
}

export interface HoverToZoomDeps {
    getSettings: () => { enabled: boolean; hoverToZoom: boolean };
    isOverlayVisible: () => boolean;
    hasBlockingModal: () => boolean;
    getVisualViewportScale?: () => number;
    getViewportSize?: () => { width: number; height: number };
    getPopup: () => OpenPopup | null;
    setPopup: (next: OpenPopup) => void;
    close: () => void;
    refineWithFullPage: (next: OpenPopup) => void;
    getActiveSourceRect: (popup: OpenPopup) => ScreenRect | null;
    getCardRect: () => ScreenRect | null;
    findPageImageAt: (clientX: number, clientY: number) => HTMLImageElement | null;
    clientToNatural: (img: HTMLImageElement, clientX: number, clientY: number) => { x: number; y: number } | null;
    detectClickCandidateSync: (
        img: HTMLImageElement,
        clientX: number,
        clientY: number,
    ) => { bubbles: BubbleCandidate[]; index: number } | null;
    getSourceToken: (img: HTMLImageElement) => string;
    preloadDetection: (img: HTMLImageElement) => void;
    scheduleTimeout?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
    cancelTimeout?: (id: ReturnType<typeof setTimeout>) => void;
}

/**
 * Pure controller for desktop fine-pointer `hoverToZoom`:
 * 1. Ignores `pointerleave` caused by mounting the body-level bubble Portal backdrop/popup
 *    (both direct `relatedTarget` hits and `relatedTarget === null` reflow hit-test drops
 *    when the latest pointer still lies inside the active source/sticker bounds).
 * 2. Cancels stale `closeTimer` both when returning inside the active bubble/sticker and
 *    before switching to a newly hovered sibling bubble.
 * 3. Guards both `handleHoverMove` and `openTimer` against `visualViewport.scale > 1.01`
 *    so trackpad pinch-zoom never fights the rAF zoom-close listener.
 */
export function createHoverToZoomController(deps: HoverToZoomDeps) {
    const schedule = deps.scheduleTimeout ?? ((fn, ms) => setTimeout(fn, ms));
    const cancel = deps.cancelTimeout ?? ((id) => clearTimeout(id));

    let openTimer: ReturnType<typeof setTimeout> | undefined;
    let closeTimer: ReturnType<typeof setTimeout> | undefined;
    let lastPointer: { x: number; y: number } | null = null;

    const clearOpenTimer = () => {
        if (openTimer !== undefined) {
            cancel(openTimer);
            openTimer = undefined;
        }
    };

    const clearCloseTimer = () => {
        if (closeTimer !== undefined) {
            cancel(closeTimer);
            closeTimer = undefined;
        }
    };

    const clearTimers = () => {
        clearOpenTimer();
        clearCloseTimer();
    };

    const isPointInsideRect = (x: number, y: number, rect: ScreenRect, pad: number): boolean =>
        x >= rect.x - pad &&
        x <= rect.x + rect.w + pad &&
        y >= rect.y - pad &&
        y <= rect.y + rect.h + pad;

    const isBubblePortalTarget = (target: EventTarget | null): boolean => {
        if (typeof Element !== 'undefined') {
            return (
                target instanceof Element &&
                Boolean(
                    target.closest('[data-reader-bubble-backdrop="true"], [data-reader-bubble-popup="true"]'),
                )
            );
        }
        const maybeClosest = (target as unknown as { closest?: (selector: string) => unknown } | null)?.closest;
        return (
            typeof maybeClosest === 'function' &&
            Boolean(
                maybeClosest.call(
                    target,
                    '[data-reader-bubble-backdrop="true"], [data-reader-bubble-popup="true"]',
                ),
            )
        );
    };

    const isVisualViewportZoomed = (): boolean => {
        if (deps.getVisualViewportScale) {
            return deps.getVisualViewportScale() > 1.01;
        }
        return typeof window !== 'undefined' && Boolean(window.visualViewport && window.visualViewport.scale > 1.01);
    };

    const isPointInsideHoverPopup = (x: number, y: number, currentPopup: OpenPopup): boolean => {
        const activeSource = deps.getActiveSourceRect(currentPopup);
        const cardBox = deps.getCardRect();
        const insideSource = activeSource !== null && isPointInsideRect(x, y, activeSource, 16);
        const insideCard =
            cardBox !== null &&
            cardBox.w > 0 &&
            cardBox.h > 0 &&
            isPointInsideRect(x, y, cardBox, 16);
        return insideSource || insideCard;
    };

    const handleHoverMove = (event: Pick<PointerEvent, 'pointerType' | 'clientX' | 'clientY'>) => {
        if (event.pointerType && event.pointerType !== 'mouse' && event.pointerType !== 'pen') return;
        lastPointer = { x: event.clientX, y: event.clientY };
        if (isVisualViewportZoomed()) {
            clearOpenTimer();
            return;
        }
        if (deps.isOverlayVisible() || deps.hasBlockingModal()) return;
        const currentPopup = deps.getPopup();
        if (currentPopup && !currentPopup.openedByHover) return;

        if (currentPopup && currentPopup.openedByHover) {
            if (isPointInsideHoverPopup(event.clientX, event.clientY, currentPopup)) {
                clearOpenTimer();
                clearCloseTimer();
                return;
            }
            if (closeTimer === undefined) {
                closeTimer = schedule(() => {
                    closeTimer = undefined;
                    if (deps.getPopup()?.openedByHover) deps.close();
                }, 120);
            }
        }

        const img = deps.findPageImageAt(event.clientX, event.clientY);
        if (!img) {
            clearOpenTimer();
            return;
        }
        clearOpenTimer();
        const { clientX, clientY } = event;
        openTimer = schedule(() => {
            openTimer = undefined;
            const currentSettings = deps.getSettings();
            if (!currentSettings.enabled || !currentSettings.hoverToZoom) return;
            if (isVisualViewportZoomed()) return;
            if (deps.isOverlayVisible() || deps.hasBlockingModal()) return;
            const latestPopup = deps.getPopup();
            if (latestPopup && !latestPopup.openedByHover) return;
            const point = deps.clientToNatural(img, clientX, clientY);
            if (!point) return;
            const candidate = deps.detectClickCandidateSync(img, clientX, clientY);
            if (!candidate) {
                deps.preloadDetection(img);
                return;
            }
            const next: OpenPopup = {
                img,
                bubbles: candidate.bubbles,
                index: candidate.index,
                token: deps.getSourceToken(img),
                point,
                localOnly: false,
                openedByHover: true,
            };
            clearCloseTimer();
            deps.setPopup(next);
            deps.refineWithFullPage(next);
        }, 80);
    };

    const handleHoverLeave = (event: Pick<PointerEvent, 'relatedTarget' | 'clientX' | 'clientY'>) => {
        if (isBubblePortalTarget(event.relatedTarget)) {
            return;
        }
        const currentPopup = deps.getPopup();
        if (event.relatedTarget === null && currentPopup?.openedByHover) {
            const viewport = deps.getViewportSize
                ? deps.getViewportSize()
                : {
                      width: typeof window !== 'undefined' ? window.innerWidth : Number.POSITIVE_INFINITY,
                      height: typeof window !== 'undefined' ? window.innerHeight : Number.POSITIVE_INFINITY,
                  };
            const eventOutsideViewport =
                Number.isFinite(event.clientX) &&
                Number.isFinite(event.clientY) &&
                (event.clientX < 0 ||
                    event.clientY < 0 ||
                    event.clientX > viewport.width ||
                    event.clientY > viewport.height);
            if (!eventOutsideViewport) {
                const probe =
                    lastPointer ??
                    (Number.isFinite(event.clientX) && Number.isFinite(event.clientY)
                        ? { x: event.clientX, y: event.clientY }
                        : null);
                if (probe && isPointInsideHoverPopup(probe.x, probe.y, currentPopup)) {
                    return;
                }
            }
        }
        clearOpenTimer();
        if (currentPopup?.openedByHover) {
            clearCloseTimer();
            closeTimer = schedule(() => {
                closeTimer = undefined;
                if (deps.getPopup()?.openedByHover) deps.close();
            }, 120);
        }
    };

    return {
        handleHoverMove,
        handleHoverLeave,
        clearTimers,
    };
}

interface OutlineEntry extends ScreenRect {
    key: string;
    kind: BubbleCandidate['kind'];
}

export interface StickerMetrics {
    key: string;
    token: string;
    index: number;
    bubble: BubbleCandidate;
    width: number;
    height: number;
    tightWidth: number;
    tightHeight: number;
    padLeft: number;
    padTop: number;
    padRight: number;
    padBottom: number;
    tightNaturalRect: BubbleRect;
    usedNeuralModel: boolean;
    dpr: number;
}

export function findPageImageAt(clientX: number, clientY: number): HTMLImageElement | null {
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

export interface ColdWasmContextMenuProbeDeps {
    warmWasm: () => Promise<unknown>;
    isStillValid: () => boolean;
    probeSync: () => BubbleCandidate | null;
    openLocal: () => void;
    displayStyle: 'natural_sticker' | 'classic_card';
}

/**
 * Cold-WASM async handoff for desktop right-click (`contextmenu`):
 * When `mainThreadWasm` has not finished instantiating at the moment the user
 * right-clicks a page image, warms WASM without swallowing the native context menu
 * (preserving 4A blank-area pass-through), then re-probes once warm and opens the
 * local bubble magnifier only if the session is still valid and a genuine bubble
 * (or neural Stage-3 sticker in `natural_sticker` mode) is found at the click point.
 */
export async function runColdWasmContextMenuProbe(
    deps: ColdWasmContextMenuProbeDeps,
): Promise<'aborted' | 'opened-sync-hit' | 'attempted-neural' | 'miss'> {
    const wasm = await deps.warmWasm();
    if (!wasm || !deps.isStillValid()) {
        return 'aborted';
    }
    const syncHit = deps.probeSync();
    if (syncHit) {
        deps.openLocal();
        return 'opened-sync-hit';
    }
    if (deps.displayStyle === 'natural_sticker') {
        deps.openLocal();
        return 'attempted-neural';
    }
    return 'miss';
}

function isVisibleImage(img: HTMLImageElement): boolean {
    const rect = img.getBoundingClientRect();
    return rect.width > 1 && rect.height > 1 && rect.bottom > 0 && rect.right > 0;
}

function intersectsViewport(rect: ScreenRect): boolean {
    return (
        rect.x + rect.w > 0 &&
        rect.y + rect.h > 0 &&
        rect.x < window.innerWidth &&
        rect.y < window.innerHeight
    );
}

/** True while a MUI dialog/modal is open, so the magnifier never stacks on it. */
function hasBlockingModal(): boolean {
    if (typeof document === 'undefined') return false;
    return Boolean(
        document.querySelector(
            '.MuiDialog-root:not([aria-hidden="true"]), .MuiModal-root:not([aria-hidden="true"])',
        ),
    );
}

/** Minimal hotkey matcher for the popup's own close binding. */
function matchesHotkey(event: KeyboardEvent, bindings: readonly string[] | undefined): boolean {
    if (!bindings || bindings.length === 0) return false;
    const key = event.key.toLowerCase();
    return bindings.some((binding) => {
        const parts = binding
            .toLowerCase()
            .split('+')
            .map((part) => part.trim())
            .filter(Boolean);
        if (parts.length === 0) return false;
        if (parts[parts.length - 1] !== key) return false;
        const needsCtrl = parts.includes('ctrl') || parts.includes('control');
        const needsAlt = parts.includes('alt');
        const needsShift = parts.includes('shift');
        const needsMeta = parts.includes('meta') || parts.includes('cmd');
        return (
            needsCtrl === event.ctrlKey &&
            needsAlt === event.altKey &&
            needsShift === event.shiftKey &&
            needsMeta === event.metaKey
        );
    });
}

export function resolveRefinedPopupState(
    current: OpenPopup | null,
    initial: Pick<OpenPopup, 'token' | 'index' | 'point'>,
    fullBubbles: BubbleCandidate[],
    toleranceNatural = 24,
): OpenPopup | null {
    if (
        !current ||
        current.token !== initial.token ||
        Boolean(current.localOnly) ||
        current.point.x !== initial.point.x ||
        current.point.y !== initial.point.y
    ) {
        return current;
    }
    if (fullBubbles.length === 0) return current;
    const currentBubble = current.bubbles[current.index];
    const currentCenter = currentBubble
        ? {
              x: currentBubble.rect.x + currentBubble.rect.w / 2,
              y: currentBubble.rect.y + currentBubble.rect.h / 2,
          }
        : null;
    const hit =
        current.index !== initial.index && currentCenter !== null
            ? findBubbleAt(fullBubbles, currentCenter.x, currentCenter.y, toleranceNatural)
            : (findBubbleAt(fullBubbles, initial.point.x, initial.point.y, toleranceNatural) ??
                (currentCenter
                    ? findBubbleAt(fullBubbles, currentCenter.x, currentCenter.y, toleranceNatural)
                    : null));
    // The full-page pass may miss the clicked/active bubble (e.g. a
    // local seed on artwork). Keep the sync result instead of
    // replacing it with an unrelated list.
    if (!hit) return current;
    const index = fullBubbles.indexOf(hit);
    return {
        ...current,
        bubbles: fullBubbles,
        index: index >= 0 ? index : current.index,
        localOnly: false,
        fullPageRefined: true,
    };
}

export interface LazyStepCommitCheck {
    isOpen: boolean;
    stepSessionSeq: number;
    currentSessionSeq: number;
    hasPendingSingleClickClose: boolean;
    latestPopup: OpenPopup | null;
    snapshot: Pick<OpenPopup, 'token' | 'index' | 'point'>;
    fullBubbles: BubbleCandidate[];
    toleranceNatural?: number;
}

/**
 * Pure guard (`3B-P2-1`) ensuring a late lazy full-page scan inside `stepBubble`
 * only commits (and clears zoom/close state) while the exact same popup session
 * is still open with NO pending 1A single-click close intent.
 */
export function resolveLazyStepPopupState(
    check: LazyStepCommitCheck,
    delta: number,
): OpenPopup | null {
    if (
        !check.isOpen ||
        check.stepSessionSeq !== check.currentSessionSeq ||
        check.hasPendingSingleClickClose ||
        check.fullBubbles.length === 0
    ) {
        return null;
    }
    const refined = resolveRefinedPopupState(
        check.latestPopup,
        check.snapshot,
        check.fullBubbles,
        check.toleranceNatural ?? 24,
    );
    if (!refined || refined === check.latestPopup || refined.bubbles.length === 0) {
        return null;
    }
    const nextIndex = moveBubbleSelection(refined.index, delta, refined.bubbles.length);
    const nextBubble = refined.bubbles[nextIndex];
    return {
        ...refined,
        index: nextIndex,
        point: nextBubble ? bubbleCenterPoint(nextBubble) : refined.point,
        openedByHover: false,
        fullPageRefined: true,
    };
}

/**
 * Pure session-level zero-flash visibility gate for `NATURAL_STICKER` mode:
 * keeps backdrop, source highlight, and bottom capsule hidden (`opacity: 0, pointerEvents: 'none'`)
 * until the session's first sticker passes Stage-3 (`committedToken === popupToken`),
 * while keeping them continuously visible across same-page `◀ / ▶` stepping.
 */
export function isNaturalStickerSessionVisible(
    isNaturalSticker: boolean,
    popupToken: string | null | undefined,
    committedToken: string,
): boolean {
    if (!isNaturalSticker) return true;
    return Boolean(popupToken) && committedToken === popupToken;
}

/**
 * Finds the next candidate index along `dir` (`1` or `-1`) skipping indices
 * already rejected by Stage-3 in the current page session.
 */
export function findNextUnrejectedBubbleIndex(
    currentIndex: number,
    dir: -1 | 1,
    total: number,
    rejectedIndices: ReadonlySet<number>,
): number | null {
    if (total <= 1) return null;
    const stepDir = dir > 0 ? 1 : -1;
    for (let step = 1; step < total; step += 1) {
        const candidate = (((currentIndex + step * stepDir) % total) + total) % total;
        if (!rejectedIndices.has(candidate)) {
            return candidate;
        }
    }
    return null;
}

export interface Stage3RejectionContext {
    currentIndex: number;
    totalBubbles: number;
    stepDir: -1 | 0 | 1;
    lastValidIndex: number;
    sessionCommitted: boolean;
    rejectedIndices: ReadonlySet<number>;
}

export type Stage3RejectionAction =
    | { action: 'close' }
    | { action: 'step'; nextIndex: number; nextRejected: number[] }
    | { action: 'stay'; index: number; nextRejected: number[] };

/**
 * Pure decision helper (aligned with Android) when Worker Stage-3 returns `null`:
 * - Initial click (`stepDir === 0`) or uncommitted session without valid anchor -> silent `close`.
 * - Active stepping (`stepDir !== 0`) on a committed session -> record rejected index and
 *   auto-skip along the same direction to the next unrejected candidate; if none remain,
 *   stay calmly on `lastValidIndex` without forcefully closing the popup.
 */
export function resolveStage3RejectionAction(ctx: Stage3RejectionContext): Stage3RejectionAction {
    const hasValidAnchor = ctx.lastValidIndex >= 0 && ctx.lastValidIndex < ctx.totalBubbles;
    if (ctx.stepDir === 0 || (!ctx.sessionCommitted && !hasValidAnchor)) {
        return { action: 'close' };
    }
    const nextRejectedSet = new Set<number>(ctx.rejectedIndices);
    if (ctx.currentIndex >= 0 && ctx.currentIndex < ctx.totalBubbles) {
        nextRejectedSet.add(ctx.currentIndex);
    }
    const nextRejected = Array.from(nextRejectedSet).sort((a, b) => a - b);
    const dir: -1 | 1 = ctx.stepDir > 0 ? 1 : -1;
    if (ctx.totalBubbles > 1) {
        for (let step = 1; step < ctx.totalBubbles; step += 1) {
            const candidate =
                (((ctx.currentIndex + step * dir) % ctx.totalBubbles) + ctx.totalBubbles) % ctx.totalBubbles;
            if (candidate === ctx.lastValidIndex) {
                break;
            }
            if (!nextRejectedSet.has(candidate)) {
                return { action: 'step', nextIndex: candidate, nextRejected };
            }
        }
    }
    if (hasValidAnchor && !nextRejectedSet.has(ctx.lastValidIndex)) {
        return { action: 'stay', index: ctx.lastValidIndex, nextRejected };
    }
    return { action: 'close' };
}

/**
 * Remaps the last committed valid bubble anchor into a replaced `bubbles` list
 * (e.g. when `refineWithFullPage` swaps local sync candidates for full-page scan
 * results, or at `handleStage3NullRejection` entry after a list change).
 * Prefers exact object identity, then relocates via `findBubbleAt` using the
 * anchor rect center so post-refine Stage-3 `null` stays on the original valid
 * bubble instead of landing on a stale index or falsely calling `close()`.
 */
export function remapLastValidBubbleIndex(
    bubbles: BubbleCandidate[],
    lastValidBubble: Pick<BubbleCandidate, 'rect'> | null | undefined,
    toleranceNatural = 24,
): number {
    if (!lastValidBubble || bubbles.length === 0) return -1;
    const exactIndex = bubbles.indexOf(lastValidBubble as BubbleCandidate);
    if (exactIndex >= 0) return exactIndex;
    const centerX = lastValidBubble.rect.x + lastValidBubble.rect.w / 2;
    const centerY = lastValidBubble.rect.y + lastValidBubble.rect.h / 2;
    if (!Number.isFinite(centerX) || !Number.isFinite(centerY)) return -1;
    const hit = findBubbleAt(bubbles, centerX, centerY, toleranceNatural);
    return hit ? bubbles.indexOf(hit) : -1;
}

/**
 * Pure helper (`Rev441-P1-3`): computes the exact center point of a target bubble rect
 * so stepping to a new bubble resets `popup.point` instead of carrying stale tap coords.
 */
export function bubbleCenterPoint(bubble: Pick<BubbleCandidate, 'rect'>): { x: number; y: number } {
    return {
        x: bubble.rect.x + bubble.rect.w / 2,
        y: bubble.rect.y + bubble.rect.h / 2,
    };
}

export interface DisplayedNaturalStickerState {
    displayIndex: number;
    displayBubble: BubbleCandidate | undefined;
    displayMetrics: StickerMetrics | null;
    isSteppingPending: boolean;
}

/**
 * Pure display-anchor resolver (`Rev441-P1-3`):
 * During stepping inside a committed `NATURAL_STICKER` session (`committedToken === popup.token`),
 * keeps the rendered geometry box, source highlight, and capsule counter anchored to the last
 * committed `stickerMetrics` / `lastValidIndex` until the WASM Worker commits a valid sticker
 * for the new `popup.index` — preventing old sticker pixels from stretching into an unverified
 * or fake candidate rect before Stage-3 finishes.
 */
export function resolveDisplayedNaturalStickerState(params: {
    isNaturalSticker: boolean;
    popup: Pick<OpenPopup, 'token' | 'bubbles' | 'index'> | null;
    committedToken: string;
    stickerMetrics: StickerMetrics | null;
    lastValidIndex: number;
    lastValidBubble: BubbleCandidate | null;
}): DisplayedNaturalStickerState {
    const { isNaturalSticker, popup, committedToken, stickerMetrics, lastValidIndex, lastValidBubble } = params;
    if (!popup) {
        return { displayIndex: -1, displayBubble: undefined, displayMetrics: null, isSteppingPending: false };
    }
    const targetBubble = popup.bubbles[popup.index];
    if (!isNaturalSticker) {
        return {
            displayIndex: popup.index,
            displayBubble: targetBubble,
            displayMetrics: null,
            isSteppingPending: false,
        };
    }
    const activeKey = targetBubble ? `${popup.token}:${popup.index}` : '';
    const matchesTargetBubble = Boolean(
        stickerMetrics &&
            targetBubble &&
            (stickerMetrics.bubble === targetBubble ||
                (stickerMetrics.bubble.kind === targetBubble.kind &&
                    stickerMetrics.bubble.rect.x === targetBubble.rect.x &&
                    stickerMetrics.bubble.rect.y === targetBubble.rect.y &&
                    stickerMetrics.bubble.rect.w === targetBubble.rect.w &&
                    stickerMetrics.bubble.rect.h === targetBubble.rect.h)),
    );
    if (
        stickerMetrics &&
        stickerMetrics.token === popup.token &&
        stickerMetrics.key === activeKey &&
        matchesTargetBubble
    ) {
        return {
            displayIndex: popup.index,
            displayBubble: targetBubble,
            displayMetrics: stickerMetrics,
            isSteppingPending: false,
        };
    }
    if (committedToken === popup.token && stickerMetrics && stickerMetrics.token === popup.token) {
        const remapped = remapLastValidBubbleIndex(popup.bubbles, lastValidBubble ?? stickerMetrics.bubble, 24);
        const fallbackIndex =
            lastValidIndex >= 0 && lastValidIndex < popup.bubbles.length
                ? lastValidIndex
                : Math.max(0, Math.min(popup.bubbles.length - 1, stickerMetrics.index));
        const anchorIndex = remapped >= 0 ? remapped : fallbackIndex;
        const anchorBubble = popup.bubbles[anchorIndex] ?? lastValidBubble ?? stickerMetrics.bubble;
        return {
            displayIndex: anchorIndex,
            displayBubble: anchorBubble,
            displayMetrics: stickerMetrics,
            isSteppingPending: true,
        };
    }
    return {
        displayIndex: popup.index,
        displayBubble: targetBubble,
        displayMetrics: null,
        isSteppingPending: false,
    };
}

function queryPrefersReducedMotion(): boolean {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

export const ReaderBubbleMagnifier = ({
    scrollElementRef,
}: {
    scrollElementRef: React.MutableRefObject<HTMLDivElement | null>;
}) => {
    const { rt } = useReaderHostI18n();
    const theme = useTheme();
    const { readerNavBarWidth } = useNavBarContext();
    const bubbleMagnifier = useReaderSettingsStore('bubbleMagnifier');
    const readingDirection = useReaderSettingsStore('readingDirection');
    const customFilter = useReaderSettingsStore('customFilter');
    const safeAreaInset = useReaderSettingsStore('safeAreaInset');
    const hotkeys = useReaderSettingsStore('hotkeys');
    const readingMode = useReaderSettingsStore('readingMode');
    const pageScaleMode = useReaderSettingsStore('pageScaleMode');
    const shouldCropBorders = useReaderSettingsStore('shouldCropBorders');
    const currentPageIndex = useReaderPagesStore('currentPageIndex');
    const currentChapter = useReaderChaptersStore('currentChapter');
    const isOverlayVisible = useReaderOverlayStore('isVisible');
    const hardwareSupported = useMemo(() => isBubbleZoomHardwareSupported(), []);
    const rawSettings = sanitizeBubbleSettings(bubbleMagnifier.value);
    const effectiveEnabled = hardwareSupported && rawSettings.enabled;
    const settings = useMemo(
        () => ({ ...rawSettings, enabled: effectiveEnabled }),
        [effectiveEnabled, rawSettings],
    );
    const isNaturalSticker = settings.displayStyle === 'natural_sticker';

    const insets = useMemo(() => {
        const safe = measureSafeAreaInsets(safeAreaInset);
        return {
            top: 8 + (safeAreaInset?.top ? safe.vertical : 0),
            right: 8 + (safeAreaInset?.right ? safe.horizontal : 0),
            bottom: 8 + (safeAreaInset?.bottom ? safe.vertical : 0),
            left: 8 + (safeAreaInset?.left ? safe.horizontal : 0),
        };
    }, [safeAreaInset]);
    const reservedLeft = Math.max(0, readerNavBarWidth || 0);

    const [popup, setPopup] = useState<OpenPopup | null>(null);
    const [outlines, setOutlines] = useState<OutlineEntry[]>([]);
    const [hovered, setHovered] = useState<OutlineEntry | null>(null);
    const [layoutTick, setLayoutTick] = useState(0);
    const [stickerMetrics, setStickerMetrics] = useState<StickerMetrics | null>(null);
    const [committedToken, setCommittedToken] = useState<string>('');
    const [stickerZoomOverride, setStickerZoomOverride] = useState<BubbleMagnifierZoom | null>(null);
    const [prefersReducedMotion, setPrefersReducedMotion] = useState<boolean>(queryPrefersReducedMotion);

    const popupRef = useRef<OpenPopup | null>(null);
    const settingsRef = useRef(settings);
    const directionRef = useRef(readingDirection.value);
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const cardRef = useRef<HTMLDivElement | null>(null);
    const openRef = useRef(false);
    const overlayVisibleRef = useRef(isOverlayVisible);
    // Rev-P2-5: Monotonic request counter invalidating in-flight async `openLocalAt` completions.
    const localReqSeqRef = useRef(0);
    const stickerReqSeqRef = useRef(0);
    const singleClickCloseTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
    const committedTokenRef = useRef<string>('');
    const stepDirRef = useRef<-1 | 0 | 1>(0);
    const lastValidIndexRef = useRef<number>(-1);
    const lastValidBubbleRef = useRef<BubbleCandidate | null>(null);
    const lastValidBubblesRef = useRef<BubbleCandidate[] | null>(null);
    const rejectedIndicesRef = useRef<{
        token: string;
        bubbles: BubbleCandidate[] | null;
        indices: Set<number>;
    }>({ token: '', bubbles: null, indices: new Set<number>() });
    // C4 blank-tap veto replay refs: track swallowed Stage-1 click intent until Stage-3 settles.
    const blankTapGenerationRef = useRef(0);
    const pendingBlankTapRef = useRef<PendingBlankTapIntent | null>(null);
    const pendingBlankTapTargetRef = useRef<HTMLElement | null>(null);
    const pendingBlankTapRouteRef = useRef<string>('');
    // C6 in-flight stationary prewarm handle shared with openLocalAt so 520ms long-press
    // awaits a nearly-finished prewarm instead of aborting and restarting the Worker.
    const inFlightPrewarmRef = useRef<{
        key: string;
        promise: Promise<Stage3PrewarmVerdict | null>;
    } | null>(null);
    const currentRouteKey = `${currentChapter?.id ?? ''}|${currentPageIndex}|${readingMode.value}|${pageScaleMode.value}|${shouldCropBorders.value}|${typeof window !== 'undefined' ? window.location.pathname : ''}`;
    const currentRouteKeyRef = useRef(currentRouteKey);

    popupRef.current = popup;
    settingsRef.current = settings;
    directionRef.current = readingDirection.value;
    openRef.current = !!popup;
    overlayVisibleRef.current = isOverlayVisible;
    committedTokenRef.current = committedToken;
    currentRouteKeyRef.current = currentRouteKey;

    const getCurrentScrollPos = useCallback(() => {
        const el = scrollElementRef.current;
        return {
            x: (el?.scrollLeft ?? 0) + (typeof window !== 'undefined' ? window.scrollX || 0 : 0),
            y: (el?.scrollTop ?? 0) + (typeof window !== 'undefined' ? window.scrollY || 0 : 0),
        };
    }, [scrollElementRef]);

    const clearPendingBlankTap = useCallback((bumpGeneration = false) => {
        if (bumpGeneration) {
            blankTapGenerationRef.current += 1;
        }
        pendingBlankTapRef.current = null;
        pendingBlankTapTargetRef.current = null;
        pendingBlankTapRouteRef.current = '';
    }, []);

    const scheduleVetoReplay = useCallback(
        (activePopup: OpenPopup) => {
            if (stepDirRef.current === 0) {
                setStage3PrewarmVerdict(activePopup.token, activePopup.point.x, activePopup.point.y, 'vetoed');
            }
            const pendingIntent = pendingBlankTapRef.current;
            const replayTarget = pendingBlankTapTargetRef.current;
            const replayRouteKey = pendingBlankTapRouteRef.current;
            if (!pendingIntent) return;
            queueMicrotask(() => {
                const currentScroll = getCurrentScrollPos();
                const routeUnchanged =
                    replayRouteKey === currentRouteKeyRef.current &&
                    (!replayTarget || replayTarget.isConnected) &&
                    !overlayVisibleRef.current &&
                    !hasBlockingModal() &&
                    !isFreeLoupeActive();
                maybeReplaySwallowedReaderTapOnStage3Veto(
                    pendingIntent,
                    blankTapGenerationRef.current,
                    Date.now(),
                    (cx, cy) => {
                        const target =
                            (replayTarget && replayTarget.isConnected ? replayTarget : null) ??
                            findPageImageAt(cx, cy) ??
                            scrollElementRef.current;
                        if (!target || typeof MouseEvent === 'undefined') return;
                        const synthetic = new MouseEvent('click', {
                            bubbles: true,
                            cancelable: true,
                            composed: true,
                            view: typeof window !== 'undefined' ? window : undefined,
                            button: 0,
                            buttons: 0,
                            clientX: cx,
                            clientY: cy,
                        });
                        markSyntheticBlankTapEvent(synthetic);
                        target.dispatchEvent(synthetic);
                    },
                    {
                        currentScrollX: currentScroll.x,
                        currentScrollY: currentScroll.y,
                        isPopupOpen: openRef.current,
                        routeUnchanged,
                    },
                );
            });
        },
        [getCurrentScrollPos, scrollElementRef],
    );

    const clearSingleClickCloseTimer = useCallback(() => {
        if (singleClickCloseTimerRef.current !== undefined) {
            clearTimeout(singleClickCloseTimerRef.current);
            singleClickCloseTimerRef.current = undefined;
        }
    }, []);

    const getRejectedIndicesForToken = useCallback(
        (token: string, bubbles: BubbleCandidate[]): Set<number> => {
            const current = rejectedIndicesRef.current;
            if (current.token === token && current.bubbles === bubbles) {
                return current.indices;
            }
            const fresh = new Set<number>();
            rejectedIndicesRef.current = { token, bubbles, indices: fresh };
            return fresh;
        },
        [],
    );

    const resetSessionSteppingState = useCallback(
        (token = '', bubbles: BubbleCandidate[] | null = null) => {
            committedTokenRef.current = '';
            stepDirRef.current = 0;
            lastValidIndexRef.current = -1;
            lastValidBubbleRef.current = null;
            lastValidBubblesRef.current = null;
            rejectedIndicesRef.current = { token, bubbles, indices: new Set<number>() };
            setCommittedToken('');
        },
        [],
    );

    const close = useCallback(() => {
        localReqSeqRef.current += 1;
        stickerReqSeqRef.current += 1;
        clearSingleClickCloseTimer();
        clearPendingBlankTap(false);
        resetSessionSteppingState();
        openRef.current = false;
        popupRef.current = null;
        setPopup(null);
        setHovered(null);
        setStickerMetrics(null);
        setStickerZoomOverride(null);
    }, [clearPendingBlankTap, clearSingleClickCloseTimer, resetSessionSteppingState]);

    const bumpLayout = useCallback(() => setLayoutTick((tick) => tick + 1), []);

    const setBubbleIndex = useCallback(
        (index: number) => {
            clearSingleClickCloseTimer();
            setStickerZoomOverride(null);
            setPopup((current) => {
                if (!current || index < 0 || index >= current.bubbles.length) return current;
                if (index === current.index) return current;
                const nextBubble = current.bubbles[index];
                return {
                    ...current,
                    index,
                    point: nextBubble ? bubbleCenterPoint(nextBubble) : current.point,
                    openedByHover: false,
                };
            });
        },
        [clearSingleClickCloseTimer],
    );

    const syncLastValidAnchorToList = useCallback((token: string, bubbles: BubbleCandidate[]) => {
        if (committedTokenRef.current !== token) return;
        const anchorBubble = lastValidBubbleRef.current;
        if (!anchorBubble) return;
        if (lastValidBubblesRef.current === bubbles) return;
        const remapped = remapLastValidBubbleIndex(bubbles, anchorBubble, 24);
        lastValidIndexRef.current = remapped;
        lastValidBubblesRef.current = bubbles;
        if (remapped >= 0 && remapped < bubbles.length) {
            lastValidBubbleRef.current = bubbles[remapped];
        }
    }, []);

    const refineWithFullPage = useCallback(
        (initial: OpenPopup) => {
            detectForImage(initial.img, {
                priority: 'high',
                readingDirection: getBubbleReadingDirection(directionRef.current),
            })
                .then((bubbles) => {
                    if (bubbles.length === 0) return;
                    setPopup((current) => {
                        const refined = resolveRefinedPopupState(current, initial, bubbles, 24);
                        if (refined && current && refined !== current && refined.bubbles !== current.bubbles) {
                            syncLastValidAnchorToList(refined.token, refined.bubbles);
                        }
                        return refined;
                    });
                })
                .catch(() => {});
        },
        [syncLastValidAnchorToList],
    );

    const stepBubble = useCallback(
        (delta: number) => {
            const current = popupRef.current;
            if (!current || current.localOnly) return;
            clearPendingBlankTap(true);
            const dir: -1 | 1 = delta > 0 ? 1 : -1;
            if (!current.fullPageRefined && current.bubbles.length <= 1) {
                // Lazy full-page scan on first keyboard/arrow bubble navigation in natural_sticker mode.
                const snapshot = current;
                const stepSessionSeq = localReqSeqRef.current;
                detectForImage(snapshot.img, {
                    priority: 'high',
                    readingDirection: getBubbleReadingDirection(directionRef.current),
                })
                    .then((bubbles) => {
                        const nextPopup = resolveLazyStepPopupState(
                            {
                                isOpen: openRef.current,
                                stepSessionSeq,
                                currentSessionSeq: localReqSeqRef.current,
                                hasPendingSingleClickClose: singleClickCloseTimerRef.current !== undefined,
                                latestPopup: popupRef.current,
                                snapshot,
                                fullBubbles: bubbles,
                                toleranceNatural: 24,
                            },
                            delta,
                        );
                        if (!nextPopup) return;
                        clearSingleClickCloseTimer();
                        setStickerZoomOverride(null);
                        stepDirRef.current = dir;
                        rejectedIndicesRef.current = {
                            token: nextPopup.token,
                            bubbles: nextPopup.bubbles,
                            indices: new Set<number>(),
                        };
                        if (committedTokenRef.current === nextPopup.token) {
                            const fallbackAnchor = moveBubbleSelection(
                                nextPopup.index,
                                -delta,
                                nextPopup.bubbles.length,
                            );
                            const remappedAnchor = remapLastValidBubbleIndex(
                                nextPopup.bubbles,
                                lastValidBubbleRef.current,
                                24,
                            );
                            const anchorIndex = remappedAnchor >= 0 ? remappedAnchor : fallbackAnchor;
                            lastValidIndexRef.current = anchorIndex;
                            lastValidBubbleRef.current = nextPopup.bubbles[anchorIndex] ?? lastValidBubbleRef.current;
                            lastValidBubblesRef.current = nextPopup.bubbles;
                        }
                        setPopup(
                            (latest) =>
                                resolveLazyStepPopupState(
                                    {
                                        isOpen: openRef.current,
                                        stepSessionSeq,
                                        currentSessionSeq: localReqSeqRef.current,
                                        hasPendingSingleClickClose: singleClickCloseTimerRef.current !== undefined,
                                        latestPopup: latest,
                                        snapshot,
                                        fullBubbles: bubbles,
                                        toleranceNatural: 24,
                                    },
                                    delta,
                                ) ?? latest,
                        );
                    })
                    .catch(() => {});
                return;
            }
            const rejected = getRejectedIndicesForToken(current.token, current.bubbles);
            const nextIndex = findNextUnrejectedBubbleIndex(
                current.index,
                dir,
                current.bubbles.length,
                rejected,
            );
            if (nextIndex !== null) {
                stepDirRef.current = dir;
                setBubbleIndex(nextIndex);
            } else {
                stepDirRef.current = 0;
            }
            if (!current.fullPageRefined) {
                const nextBubble = nextIndex !== null ? current.bubbles[nextIndex] : undefined;
                refineWithFullPage(
                    nextIndex !== null && nextBubble
                        ? { ...current, index: nextIndex, point: bubbleCenterPoint(nextBubble) }
                        : current,
                );
            }
        },
        [clearSingleClickCloseTimer, getRejectedIndicesForToken, refineWithFullPage, setBubbleIndex],
    );

    const handleStage3NullRejection = useCallback(
        (activePopup: OpenPopup): boolean => {
            syncLastValidAnchorToList(activePopup.token, activePopup.bubbles);
            const rejected = getRejectedIndicesForToken(activePopup.token, activePopup.bubbles);
            const decision = resolveStage3RejectionAction({
                currentIndex: activePopup.index,
                totalBubbles: activePopup.bubbles.length,
                stepDir: stepDirRef.current,
                lastValidIndex: lastValidIndexRef.current,
                sessionCommitted: committedTokenRef.current === activePopup.token,
                rejectedIndices: rejected,
            });
            if (decision.action === 'close') {
                return false;
            }
            rejectedIndicesRef.current = {
                token: activePopup.token,
                bubbles: activePopup.bubbles,
                indices: new Set<number>(decision.nextRejected),
            };
            if (decision.action === 'stay') {
                stepDirRef.current = 0;
                setPopup((current) => {
                    if (!current || current.token !== activePopup.token || current.bubbles !== activePopup.bubbles) {
                        return current;
                    }
                    const targetBubble = current.bubbles[decision.index];
                    return {
                        ...current,
                        index: decision.index,
                        point: targetBubble ? bubbleCenterPoint(targetBubble) : current.point,
                        openedByHover: false,
                    };
                });
                return true;
            }
            setPopup((current) => {
                if (!current || current.token !== activePopup.token || current.bubbles !== activePopup.bubbles) {
                    return current;
                }
                const targetBubble = current.bubbles[decision.nextIndex];
                return {
                    ...current,
                    index: decision.nextIndex,
                    point: targetBubble ? bubbleCenterPoint(targetBubble) : current.point,
                    openedByHover: false,
                };
            });
            return true;
        },
        [getRejectedIndicesForToken, syncLastValidAnchorToList],
    );

    const openFromClick = useCallback(
        (event: MouseEvent): boolean => {
            if (!settingsRef.current.enabled || overlayVisibleRef.current) return false;
            if (openRef.current) {
                clearPendingBlankTap(true);
                return false;
            }
            if (hasBlockingModal()) return false;
            if (typeof window !== 'undefined' && window.visualViewport && window.visualViewport.scale > 1.01) {
                return false;
            }
            const img = findPageImageAt(event.clientX, event.clientY);
            if (!img) return false;
            const point = clientToNatural(img, event.clientX, event.clientY);
            if (!point) return false;
            const alreadyCachedFull = Boolean(getCachedBubbles(img));
            // On WebKit GTK / Safari, freshly-navigated large http:// JPEGs can report
            // `img.complete && naturalWidth > 0` before pixels are rasterized to the 2D
            // canvas backing surface (`drawImage` writes all alpha=0). Await `img.decode()`
            // once before running click detection so the first tap never falls through to
            // turn the page; if decoded pixels show blank artwork, replay via C4 cleanly.
            if (!alreadyCachedFull && !isImageDrawableSync(img)) {
                const reqId = ++localReqSeqRef.current;
                const startToken = getBubbleDetectorSourceToken(img);
                const clickX = event.clientX;
                const clickY = event.clientY;
                const clickDir = getBubbleReadingDirection(directionRef.current);
                const clickStyle = settingsRef.current.displayStyle;
                const startRouteKey = currentRouteKeyRef.current;
                const generation = ++blankTapGenerationRef.current;
                const scroll = getCurrentScrollPos();
                pendingBlankTapRef.current = {
                    generation,
                    clientX: clickX,
                    clientY: clickY,
                    scrollX: scroll.x,
                    scrollY: scroll.y,
                    timestampMs: Date.now(),
                    wasPopupOpenAtTap: false,
                };
                pendingBlankTapTargetRef.current = img;
                pendingBlankTapRouteRef.current = startRouteKey;
                void (async () => {
                    try {
                        if (typeof img.decode === 'function') {
                            await img.decode();
                        }
                    } catch {
                        // Continue and retry sync probe even if decode rejects.
                    }
                    if (!isImageDrawableSync(img) && typeof requestAnimationFrame === 'function') {
                        await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
                    }
                    if (
                        !shouldCommitLocalPopup({
                            reqId,
                            currentReqSeq: localReqSeqRef.current,
                            enabled: settingsRef.current.enabled,
                            overlayVisible: overlayVisibleRef.current,
                            blockingModal: hasBlockingModal(),
                            imgConnected: img.isConnected,
                            startToken,
                            currentToken: getBubbleDetectorSourceToken(img),
                        }) ||
                        openRef.current
                    ) {
                        return;
                    }
                    const retryPoint = clientToNatural(img, clickX, clickY);
                    const retryCandidate = retryPoint
                        ? detectClickCandidateSync(img, clickX, clickY, clickDir, { displayStyle: clickStyle })
                        : null;
                    if (retryCandidate && retryPoint) {
                        clearSingleClickCloseTimer();
                        setStickerZoomOverride(null);
                        if (clickStyle !== 'natural_sticker') {
                            clearPendingBlankTap(true);
                        }
                        const next: OpenPopup = {
                            img,
                            bubbles: retryCandidate.bubbles,
                            index: retryCandidate.index,
                            token: startToken,
                            point: retryPoint,
                            localOnly: false,
                            openedByHover: false,
                            fullPageRefined: Boolean(getCachedBubbles(img)),
                        };
                        resetSessionSteppingState(next.token, next.bubbles);
                        openRef.current = true;
                        popupRef.current = next;
                        setPopup(next);
                        if (clickStyle !== 'natural_sticker') {
                            refineWithFullPage(next);
                        }
                        return;
                    }
                    if (pendingBlankTapRef.current?.generation === generation) {
                        const pendingIntent = pendingBlankTapRef.current;
                        const curScroll = getCurrentScrollPos();
                        maybeReplaySwallowedReaderTapOnStage3Veto(
                            pendingIntent,
                            blankTapGenerationRef.current,
                            Date.now(),
                            (cx, cy) => {
                                const target =
                                    (img.isConnected ? img : null) ??
                                    findPageImageAt(cx, cy) ??
                                    scrollElementRef.current;
                                if (!target || typeof MouseEvent === 'undefined') return;
                                const synthetic = new MouseEvent('click', {
                                    bubbles: true,
                                    cancelable: true,
                                    composed: true,
                                    view: typeof window !== 'undefined' ? window : undefined,
                                    button: 0,
                                    buttons: 0,
                                    clientX: cx,
                                    clientY: cy,
                                });
                                markSyntheticBlankTapEvent(synthetic);
                                target.dispatchEvent(synthetic);
                            },
                            {
                                currentScrollX: curScroll.x,
                                currentScrollY: curScroll.y,
                                isPopupOpen: openRef.current,
                                routeUnchanged:
                                    startRouteKey === currentRouteKeyRef.current &&
                                    img.isConnected &&
                                    !overlayVisibleRef.current &&
                                    !hasBlockingModal() &&
                                    !isFreeLoupeActive(),
                            },
                        );
                    }
                })();
                return true;
            }
            const candidate = detectClickCandidateSync(
                img,
                event.clientX,
                event.clientY,
                getBubbleReadingDirection(directionRef.current),
                { displayStyle: settingsRef.current.displayStyle },
            );
            if (!candidate) return false;
            localReqSeqRef.current += 1;
            clearSingleClickCloseTimer();
            setStickerZoomOverride(null);
            if (settingsRef.current.displayStyle === 'natural_sticker') {
                const generation = ++blankTapGenerationRef.current;
                const scroll = getCurrentScrollPos();
                pendingBlankTapRef.current = {
                    generation,
                    clientX: event.clientX,
                    clientY: event.clientY,
                    scrollX: scroll.x,
                    scrollY: scroll.y,
                    timestampMs: Date.now(),
                    wasPopupOpenAtTap: false,
                };
                pendingBlankTapTargetRef.current = img;
                pendingBlankTapRouteRef.current = currentRouteKeyRef.current;
            } else {
                clearPendingBlankTap(true);
            }
            const next: OpenPopup = {
                img,
                bubbles: candidate.bubbles,
                index: candidate.index,
                token: getBubbleDetectorSourceToken(img),
                point,
                localOnly: false,
                openedByHover: false,
                fullPageRefined: alreadyCachedFull,
            };
            resetSessionSteppingState(next.token, next.bubbles);
            openRef.current = true;
            popupRef.current = next;
            setPopup(next);
            // Natural sticker mode skips default concurrent full-page scanning on open;
            // full-page scan runs lazily only if the user presses prev/next arrow navigation.
            if (settingsRef.current.displayStyle !== 'natural_sticker') {
                refineWithFullPage(next);
            }
            return true;
        },
        [clearPendingBlankTap, clearSingleClickCloseTimer, getCurrentScrollPos, refineWithFullPage, resetSessionSteppingState],
    );

    const openLocalAt = useCallback(
        async (clientX: number, clientY: number, options?: { allowFallback?: boolean }) => {
            if (!settingsRef.current.enabled || overlayVisibleRef.current) return;
            if (hasBlockingModal()) return;
            if (typeof window !== 'undefined' && window.visualViewport && window.visualViewport.scale > 1.01) {
                return;
            }
            const img = findPageImageAt(clientX, clientY);
            if (!img) return;
            const point = clientToNatural(img, clientX, clientY);
            if (!point) return;
            const allowFallback = options?.allowFallback === true;
            const reqId = ++localReqSeqRef.current;
            const startToken = getBubbleDetectorSourceToken(img);
            const verdictKey = buildStage3PrewarmVerdictKey(startToken, point.x, point.y);
            let verifiedStage3 = false;
            if (!allowFallback && settingsRef.current.displayStyle === 'natural_sticker') {
                const cachedVerdict = getStage3PrewarmVerdict(startToken, point.x, point.y);
                if (cachedVerdict === 'vetoed') {
                    return;
                }
                if (cachedVerdict === 'valid') {
                    verifiedStage3 = true;
                } else {
                    const inflight = inFlightPrewarmRef.current;
                    if (inflight && verdictKey && inflight.key === verdictKey) {
                        const settled = await inflight.promise;
                        if (settled === 'vetoed') {
                            return;
                        }
                        if (settled === 'valid') {
                            verifiedStage3 = true;
                        }
                    }
                }
            }
            let bubble = await detectLocalForImage(img, clientX, clientY, {
                priority: 'high',
                readingDirection: getBubbleReadingDirection(directionRef.current),
                allowFallback,
            });
            if (
                !bubble ||
                (!allowFallback &&
                    (!Number.isFinite(bubble.score) || bubble.score <= LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE))
            ) {
                if (!allowFallback && settingsRef.current.displayStyle === 'natural_sticker') {
                    bubble = await probeTapCenteredNeuralBubble(img, clientX, clientY);
                    if (bubble) {
                        verifiedStage3 = true;
                    }
                } else {
                    return;
                }
            }
            if (!bubble) {
                if (!allowFallback && settingsRef.current.displayStyle === 'natural_sticker') {
                    setStage3PrewarmVerdict(startToken, point.x, point.y, 'vetoed');
                }
                return;
            }
            // Pre-Stage-3 neural gate before mounting popup backdrop: prevents Stage-1 CV false
            // positives on negative artwork from flashing a ghost popup on long-press or right-click,
            // while populating the Worker probCache so Stage-4 cutout incurs zero duplicate inference.
            if (!allowFallback && !verifiedStage3 && settingsRef.current.displayStyle === 'natural_sticker') {
                const stage3Verdict = await probeStage3VerdictForImage(img, {
                    bubbleRect: bubble.rect,
                    tapPoint: point,
                    bubbleKind: bubble.kind,
                });
                if (!stage3Verdict) {
                    setStage3PrewarmVerdict(startToken, point.x, point.y, 'vetoed');
                    return;
                }
                setStage3PrewarmVerdict(startToken, point.x, point.y, 'valid');
            }
            if (
                !shouldCommitLocalPopup({
                    reqId,
                    currentReqSeq: localReqSeqRef.current,
                    enabled: settingsRef.current.enabled,
                    overlayVisible: overlayVisibleRef.current,
                    blockingModal: hasBlockingModal(),
                    imgConnected: img.isConnected,
                    startToken,
                    currentToken: getBubbleDetectorSourceToken(img),
                })
            ) {
                return;
            }
            clearSingleClickCloseTimer();
            clearPendingBlankTap(true);
            setStickerZoomOverride(null);
            const nextBubbles = [bubble];
            resetSessionSteppingState(startToken, nextBubbles);
            setPopup({
                img,
                bubbles: nextBubbles,
                index: 0,
                token: startToken,
                point,
                localOnly: true,
                openedByHover: false,
            });
        },
        [clearPendingBlankTap, clearSingleClickCloseTimer, resetSessionSteppingState],
    );

    const toggleAtViewportCenter = useCallback(() => {
        if (openRef.current) {
            close();
            return;
        }
        if (!settingsRef.current.enabled) return;
        const x = window.innerWidth / 2;
        const y = window.innerHeight / 2;
        void openLocalAt(x, y, { allowFallback: true });
    }, [close, openLocalAt]);

    useDisableAllHotkeysWhileMounted(!!popup);

    // Track prefers-reduced-motion dynamically so media emulation / OS changes apply immediately.
    useEffect(() => {
        if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {};
        const mq = window.matchMedia('(prefers-reduced-motion: reduce)');
        const update = () => setPrefersReducedMotion(mq.matches);
        update();
        if (typeof mq.addEventListener === 'function') {
            mq.addEventListener('change', update);
            return () => mq.removeEventListener('change', update);
        }
        mq.addListener(update);
        return () => mq.removeListener(update);
    }, []);

    useEffect(() => {
        setBubbleMagnifierEnabled(settings.enabled);
        if (!settings.enabled) {
            clearPendingBlankTap(true);
            clearStage3PrewarmVerdict();
            inFlightPrewarmRef.current = null;
            close();
            setOutlines([]);
            setHovered(null);
            cancelBubbleDetection();
            return;
        }
        preloadBubbleModelAsset();
    }, [clearPendingBlankTap, close, settings.displayStyle, settings.enabled]);

    // Warm offscreen decode of in-memory unfiltered page blob URLs when baked filters (`overrideSrc`) are active.
    useEffect(() => {
        if (!settings.enabled) return () => {};
        const element = scrollElementRef.current;
        if (!element) return () => {};
        const warmPageImage = (img: HTMLImageElement) => {
            warmUnfilteredImage(img);
            // Pre-decode visible page images into the browser bitmap cache (zero network fetch)
            // so WebKit/Safari first-tap synchronous canvas reads never see an undecoded blank surface.
            if (typeof img.decode === 'function' && img.complete && img.naturalWidth > 0) {
                void img.decode().catch(() => {});
            }
        };
        const warmVisible = () => {
            const images = Array.from(element.querySelectorAll<HTMLImageElement>('img[data-reader-page-image="true"]'));
            for (const img of images) {
                if (isVisibleImage(img)) warmPageImage(img);
            }
        };
        warmVisible();
        const handleLoad = (event: Event) => {
            const target = event.target;
            if (target instanceof HTMLImageElement && target.dataset.readerPageImage === 'true') {
                warmPageImage(target);
            }
        };
        element.addEventListener('load', handleLoad, true);
        const observer = new MutationObserver(warmVisible);
        observer.observe(element, { childList: true, subtree: true, attributes: true, attributeFilter: ['src'] });
        return () => {
            element.removeEventListener('load', handleLoad, true);
            observer.disconnect();
        };
    }, [scrollElementRef, settings.enabled, currentPageIndex, currentChapter?.id, customFilter.value]);

    useEffect(() => {
        setStickerZoomOverride(null);
    }, [settings.zoom, settings.displayStyle]);

    useEffect(
        () => () => {
            localReqSeqRef.current += 1;
            stickerReqSeqRef.current += 1;
            clearSingleClickCloseTimer();
            clearPendingBlankTap(true);
            clearStage3PrewarmVerdict();
            inFlightPrewarmRef.current = null;
            committedTokenRef.current = '';
            stepDirRef.current = 0;
            lastValidIndexRef.current = -1;
            lastValidBubbleRef.current = null;
            lastValidBubblesRef.current = null;
            setBubbleMagnifierEnabled(false);
            cancelBubbleDetection();
        },
        [clearPendingBlankTap, clearSingleClickCloseTimer],
    );

    // Any navigation, layout or filter change invalidates pending local requests AND open popups.
    useEffect(() => {
        localReqSeqRef.current += 1;
        releaseBubbleWorkerArena();
        if (!openRef.current) return;
        close();
    }, [
        close,
        currentPageIndex,
        currentChapter?.id,
        readingMode.value,
        pageScaleMode.value,
        shouldCropBorders.value,
        customFilter.value,
        isOverlayVisible,
    ]);

    useEffect(() => {
        clearPendingBlankTap(true);
        clearStage3PrewarmVerdict();
        inFlightPrewarmRef.current = null;
    }, [
        clearPendingBlankTap,
        currentPageIndex,
        currentChapter?.id,
        readingMode.value,
        pageScaleMode.value,
        shouldCropBorders.value,
        customFilter.value,
        isOverlayVisible,
    ]);

    useEffect(
        () =>
            registerBubbleClickHandler((event) => {
                return openFromClick(event);
            }),
        [openFromClick],
    );

    useEffect(
        () =>
            registerBubbleController({
                toggleAtViewportCenter,
                close,
                isOpen: () => openRef.current,
            }),
        [close, toggleAtViewportCenter],
    );

    // Long press / right click open a local high-resolution seed, with C6 180ms stationary touch prewarm.
    useEffect(() => {
        const element = scrollElementRef.current;
        if (!element || !settings.enabled) return () => {};

        let timer: ReturnType<typeof setTimeout> | undefined;
        let prewarmTimer: ReturnType<typeof setTimeout> | undefined;
        let prewarmCancelled = false;
        let prewarmAbortController: AbortController | null = null;
        let start: { identifier: number; x: number; y: number } | null = null;
        let fired = false;

        const cancelPrewarm = () => {
            prewarmCancelled = true;
            inFlightPrewarmRef.current = null;
            if (prewarmTimer !== undefined) {
                clearTimeout(prewarmTimer);
                prewarmTimer = undefined;
            }
            if (prewarmAbortController) {
                prewarmAbortController.abort();
                prewarmAbortController = null;
            }
        };

        const clear = () => {
            cancelPrewarm();
            if (timer !== undefined) {
                clearTimeout(timer);
                timer = undefined;
            }
            start = null;
            fired = false;
        };

        const handleTouchStart = (event: TouchEvent) => {
            clear();
            if (event.touches.length !== 1) return;
            const touch = event.touches[0];
            start = { identifier: touch.identifier, x: touch.clientX, y: touch.clientY };

            const touchX = touch.clientX;
            const touchY = touch.clientY;
            const pageImg = findPageImageAt(touchX, touchY);
            if (
                pageImg &&
                shouldStartStage3Prewarm({
                    magnifierMode: settingsRef.current.magnifierMode,
                    enabled: settingsRef.current.enabled,
                    overlayVisible: overlayVisibleRef.current,
                    hasBlockingModal: hasBlockingModal(),
                    hasOpenPopup: openRef.current,
                    freeLoupeActive: isFreeLoupeActive(),
                    visualViewportScale:
                        typeof window !== 'undefined' && window.visualViewport
                            ? window.visualViewport.scale
                            : 1,
                    touchCount: event.touches.length,
                })
            ) {
                prewarmCancelled = false;
                prewarmTimer = setTimeout(() => {
                    prewarmTimer = undefined;
                    if (prewarmCancelled || !start) return;
                    if (
                        !shouldStartStage3Prewarm({
                            magnifierMode: settingsRef.current.magnifierMode,
                            enabled: settingsRef.current.enabled,
                            overlayVisible: overlayVisibleRef.current,
                            hasBlockingModal: hasBlockingModal(),
                            hasOpenPopup: openRef.current,
                            freeLoupeActive: isFreeLoupeActive(),
                            visualViewportScale:
                                typeof window !== 'undefined' && window.visualViewport
                                    ? window.visualViewport.scale
                                    : 1,
                        })
                    ) {
                        return;
                    }
                    const currentImg = findPageImageAt(touchX, touchY);
                    if (!currentImg) return;
                    if (prewarmAbortController) {
                        prewarmAbortController.abort();
                    }
                    const controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
                    prewarmAbortController = controller;
                    const pPoint = clientToNatural(currentImg, touchX, touchY);
                    const pKey = pPoint
                        ? buildStage3PrewarmVerdictKey(getBubbleDetectorSourceToken(currentImg), pPoint.x, pPoint.y)
                        : '';
                    const prewarmPromise = prewarmStage3VerdictForImage(currentImg, touchX, touchY, {
                        readingDirection: getBubbleReadingDirection(directionRef.current),
                        displayStyle: settingsRef.current.displayStyle,
                        signal: controller ? controller.signal : undefined,
                        shouldAbort: () => prewarmCancelled,
                    }).finally(() => {
                        if (prewarmAbortController === controller) {
                            prewarmAbortController = null;
                        }
                        if (inFlightPrewarmRef.current?.promise === prewarmPromise) {
                            inFlightPrewarmRef.current = null;
                        }
                    });
                    if (pKey) {
                        inFlightPrewarmRef.current = { key: pKey, promise: prewarmPromise };
                    }
                }, STAGE3_PREWARM_DELAY_MS);
            }

            timer = setTimeout(() => {
                if (!start) return;
                if (prewarmTimer !== undefined) {
                    clearTimeout(prewarmTimer);
                    prewarmTimer = undefined;
                }
                const lpImg = findPageImageAt(start.x, start.y);
                if (lpImg && !openRef.current) {
                    const lpPoint = clientToNatural(lpImg, start.x, start.y);
                    if (
                        lpPoint &&
                        getStage3PrewarmVerdict(getBubbleDetectorSourceToken(lpImg), lpPoint.x, lpPoint.y) === 'vetoed'
                    ) {
                        return;
                    }
                }
                // Keep an already in-flight Stage-3 prewarm alive across the 520ms boundary:
                // openLocalAt awaits the same promise, and letting it finish ~5-25ms later writes
                // 'vetoed' before the 540ms contextmenu event instead of killing the Worker early.
                fired = true;
                suppressBubbleClickFor(800);
                suppressBubbleSwipeFor(900);
                void openLocalAt(start.x, start.y, { allowFallback: false });
            }, 520);
        };
        const handleTouchMove = (event: TouchEvent) => {
            if (event.touches.length > 1) {
                clear();
                return;
            }
            if (!start) return;
            const touch = Array.from(event.touches).find((item) => item.identifier === start?.identifier);
            if (!touch) {
                clear();
                return;
            }
            const moved = Math.hypot(touch.clientX - start.x, touch.clientY - start.y);
            if (moved > STAGE3_PREWARM_MOVE_TOLERANCE_PX) cancelPrewarm();
            if (moved > 10) clear();
        };
        const handleTouchEnd = () => {
            const wasFired = fired;
            if (wasFired) {
                if (timer !== undefined) {
                    clearTimeout(timer);
                    timer = undefined;
                }
                if (prewarmTimer !== undefined) {
                    clearTimeout(prewarmTimer);
                    prewarmTimer = undefined;
                }
                start = null;
                fired = false;
                suppressBubbleClickFor(800);
                suppressBubbleSwipeFor(900);
                return;
            }
            clear();
        };
        const handlePrewarmScroll = () => {
            cancelPrewarm();
        };
        const handlePointerDown = (event: PointerEvent) => {
            if (!settingsRef.current.enabled || isMainThreadWasmReady()) return;
            if (event.button === 2 || event.pointerType === 'touch') {
                void warmMainThreadWasm();
            }
        };
        const handleContextMenu = (event: MouseEvent) => {
            if (!settingsRef.current.enabled || overlayVisibleRef.current || hasBlockingModal()) return;
            const img = findPageImageAt(event.clientX, event.clientY);
            if (!img) return;
            const point = clientToNatural(img, event.clientX, event.clientY);
            const prewarmVerdict = point
                ? getStage3PrewarmVerdict(getBubbleDetectorSourceToken(img), point.x, point.y)
                : null;
            if (shouldAllowContextMenuPassThroughFromVerdict(prewarmVerdict, openRef.current)) {
                return;
            }
            const wasmCold = !isMainThreadWasmReady() && !getCachedBubbles(img);
            const hit =
                openRef.current ||
                prewarmVerdict === 'valid' ||
                Boolean(
                    probeLocalBubbleCandidateSync(
                        img,
                        event.clientX,
                        event.clientY,
                        getBubbleReadingDirection(directionRef.current),
                        { displayStyle: settingsRef.current.displayStyle },
                    ),
                );
            if (!hit && wasmCold && !openRef.current && canUseBubbleMagnifier()) {
                const reqId = ++localReqSeqRef.current;
                const startToken = getBubbleDetectorSourceToken(img);
                const clickX = event.clientX;
                const clickY = event.clientY;
                void runColdWasmContextMenuProbe({
                    warmWasm: warmMainThreadWasm,
                    isStillValid: () =>
                        !openRef.current &&
                        shouldCommitLocalPopup({
                            reqId,
                            currentReqSeq: localReqSeqRef.current,
                            enabled: settingsRef.current.enabled,
                            overlayVisible: overlayVisibleRef.current,
                            blockingModal: hasBlockingModal(),
                            imgConnected: img.isConnected,
                            startToken,
                            currentToken: getBubbleDetectorSourceToken(img),
                        }),
                    probeSync: () =>
                        probeLocalBubbleCandidateSync(
                            img,
                            clickX,
                            clickY,
                            getBubbleReadingDirection(directionRef.current),
                            { displayStyle: settingsRef.current.displayStyle },
                        ),
                    openLocal: () => {
                        void openLocalAt(clickX, clickY, { allowFallback: false });
                    },
                    displayStyle: settingsRef.current.displayStyle,
                });
            }
            if (!hit) return;
            event.preventDefault();
            event.stopPropagation();
            suppressBubbleClickFor(800);
            if (!openRef.current) {
                void openLocalAt(event.clientX, event.clientY, { allowFallback: false });
            }
        };

        element.addEventListener('pointerdown', handlePointerDown, { passive: true });
        element.addEventListener('touchstart', handleTouchStart, { passive: true });
        element.addEventListener('touchmove', handleTouchMove, { passive: true });
        element.addEventListener('touchend', handleTouchEnd, { passive: true });
        element.addEventListener('touchcancel', clear, { passive: true });
        element.addEventListener('scroll', handlePrewarmScroll, { passive: true });
        window.addEventListener('scroll', handlePrewarmScroll, { passive: true });
        element.addEventListener('contextmenu', handleContextMenu);
        return () => {
            clear();
            element.removeEventListener('pointerdown', handlePointerDown);
            element.removeEventListener('touchstart', handleTouchStart);
            element.removeEventListener('touchmove', handleTouchMove);
            element.removeEventListener('touchend', handleTouchEnd);
            element.removeEventListener('touchcancel', clear);
            element.removeEventListener('scroll', handlePrewarmScroll);
            window.removeEventListener('scroll', handlePrewarmScroll);
            element.removeEventListener('contextmenu', handleContextMenu);
        };
    }, [openLocalAt, scrollElementRef, settings.enabled]);

    const hasPopup = Boolean(popup);

    // Keep popups and outlines aligned while scrolling, resizing, or zooming.
    useEffect(() => {
        if (!settings.enabled && !hasPopup) return () => {};
        const element = scrollElementRef.current;
        if (!element) return () => {};
        let frame = 0;
        const schedule = () => {
            if (frame) return;
            frame = requestAnimationFrame(() => {
                frame = 0;
                if (window.visualViewport && window.visualViewport.scale > 1.01 && popupRef.current) {
                    close();
                    return;
                }
                bumpLayout();
            });
        };
        element.addEventListener('scroll', schedule, { passive: true });
        window.addEventListener('resize', schedule);
        window.visualViewport?.addEventListener('resize', schedule);
        window.visualViewport?.addEventListener('scroll', schedule);
        return () => {
            if (frame) cancelAnimationFrame(frame);
            element.removeEventListener('scroll', schedule);
            window.removeEventListener('resize', schedule);
            window.visualViewport?.removeEventListener('resize', schedule);
            window.visualViewport?.removeEventListener('scroll', schedule);
        };
    }, [bumpLayout, close, hasPopup, scrollElementRef, settings.enabled]);

    // Close on a decisive continuous-mode scroll or when the page src changes.
    useEffect(() => {
        if (!popup) return () => {};
        const element = scrollElementRef.current;
        let startLeft = element?.scrollLeft ?? 0;
        let startTop = element?.scrollTop ?? 0;
        const handleScroll = () => {
            if (!element) return;
            if (Math.abs(element.scrollLeft - startLeft) + Math.abs(element.scrollTop - startTop) > 48) {
                close();
            }
        };
        const handleSourceChange = () => {
            if (getBubbleDetectorSourceToken(popup.img) !== popup.token) close();
        };
        const observer = new MutationObserver(handleSourceChange);
        observer.observe(popup.img, { attributes: true, attributeFilter: ['src'] });
        popup.img.addEventListener('load', handleSourceChange);
        element?.addEventListener('scroll', handleScroll, { passive: true });
        return () => {
            observer.disconnect();
            popup.img.removeEventListener('load', handleSourceChange);
            element?.removeEventListener('scroll', handleScroll);
            startLeft = 0;
            startTop = 0;
        };
    }, [close, popup, scrollElementRef]);

    // Outlines: current visible page/spread only, idle-priority and capped.
    useEffect(() => {
        if (!settings.enabled || !settings.showOutlines) {
            setOutlines([]);
            return () => {};
        }
        let cancelled = false;
        let scanSeq = 0;
        let timer: ReturnType<typeof setTimeout> | undefined;
        const runScan = () => {
            const element = scrollElementRef.current;
            if (!element || cancelled) return;
            const seq = ++scanSeq;
            const images = Array.from(element.querySelectorAll<HTMLImageElement>('img[data-reader-page-image="true"]'))
                .filter(isVisibleImage)
                .slice(0, 4);
            void Promise.all(
                images.map(async (img) => {
                    const bubbles = await detectForImage(img, {
                        priority: 'low',
                        readingDirection: getBubbleReadingDirection(directionRef.current),
                    });
                    return bubbles.map((bubble, index) => {
                        const rect = naturalRectToClient(img, bubble.rect);
                        return rect && intersectsViewport(rect)
                            ? {
                                  ...rect,
                                  key: `${getBubbleDetectorSourceToken(img)}:${index}`,
                                  kind: bubble.kind,
                              }
                            : null;
                    });
                }),
            )
                .then((groups) => {
                    if (cancelled || seq !== scanSeq) return;
                    const next = groups.flat().filter((entry): entry is OutlineEntry => entry !== null).slice(0, 100);
                    setOutlines(next);
                })
                .catch(() => {});
        };
        const scheduleScan = () => {
            if (cancelled) return;
            if (timer !== undefined) clearTimeout(timer);
            timer = setTimeout(() => {
                timer = undefined;
                runScan();
            }, 180);
        };
        scheduleScan();

        const element = scrollElementRef.current;
        const handleImageLoad = (event: Event) => {
            const target = event.target;
            if (target instanceof HTMLImageElement && target.dataset.readerPageImage === 'true') {
                scheduleScan();
            }
        };
        let observer: MutationObserver | null = null;
        if (element) {
            element.addEventListener('load', handleImageLoad, true);
            observer = new MutationObserver((mutations) => {
                for (const mutation of mutations) {
                    if (mutation.type === 'attributes') {
                        const target = mutation.target;
                        if (target instanceof HTMLImageElement && target.dataset.readerPageImage === 'true') {
                            scheduleScan();
                            return;
                        }
                    } else if (mutation.type === 'childList') {
                        for (const nodes of [mutation.addedNodes, mutation.removedNodes]) {
                            for (const node of Array.from(nodes)) {
                                if (node instanceof HTMLImageElement && node.dataset.readerPageImage === 'true') {
                                    scheduleScan();
                                    return;
                                }
                                if (
                                    node instanceof Element &&
                                    node.querySelector('img[data-reader-page-image="true"]')
                                ) {
                                    scheduleScan();
                                    return;
                                }
                            }
                        }
                    }
                }
            });
            observer.observe(element, {
                childList: true,
                subtree: true,
                attributes: true,
                attributeFilter: ['src'],
            });
        }
        return () => {
            cancelled = true;
            if (timer !== undefined) clearTimeout(timer);
            if (element) {
                element.removeEventListener('load', handleImageLoad, true);
            }
            observer?.disconnect();
        };
    }, [
        scrollElementRef,
        settings.enabled,
        settings.showOutlines,
        readingDirection.value,
        currentPageIndex,
        currentChapter?.id,
        readingMode.value,
        pageScaleMode.value,
        shouldCropBorders.value,
        customFilter.value,
        layoutTick,
    ]);

    // Desktop fine-pointer hover hint (when hoverToZoom is off) OR 80ms hover-to-zoom auto sticker.
    useEffect(() => {
        const element = scrollElementRef.current;
        if (!element || !settings.enabled) {
            setHovered(null);
            return () => {};
        }
        if (
            typeof window === 'undefined' ||
            typeof window.matchMedia !== 'function' ||
            !window.matchMedia('(hover: hover) and (pointer: fine)').matches
        ) {
            return () => {};
        }

        if (settings.hoverToZoom) {
            setHovered(null);
            const controller = createHoverToZoomController({
                getSettings: () => settingsRef.current,
                isOverlayVisible: () => overlayVisibleRef.current || isFreeLoupeActive(),
                hasBlockingModal,
                getPopup: () => popupRef.current,
                setPopup: (next) => {
                    localReqSeqRef.current += 1;
                    clearSingleClickCloseTimer();
                    clearPendingBlankTap(true);
                    setStickerZoomOverride(null);
                    stepDirRef.current = 0;
                    if (committedTokenRef.current !== next.token) {
                        resetSessionSteppingState(next.token, next.bubbles);
                    }
                    openRef.current = true;
                    popupRef.current = next;
                    setPopup(next);
                },
                close,
                refineWithFullPage: (next) => {
                    if (settingsRef.current.displayStyle !== 'natural_sticker') {
                        refineWithFullPage(next);
                    }
                },
                getActiveSourceRect: (currentPopup) => {
                    const activeBubble = currentPopup.bubbles[currentPopup.index];
                    return activeBubble ? naturalRectToClient(currentPopup.img, activeBubble.rect) : null;
                },
                getCardRect: () => {
                    const box = cardRef.current?.getBoundingClientRect();
                    return box ? { x: box.left, y: box.top, w: box.width, h: box.height } : null;
                },
                findPageImageAt,
                clientToNatural,
                detectClickCandidateSync: (img, clientX, clientY) =>
                    detectClickCandidateSync(
                        img,
                        clientX,
                        clientY,
                        getBubbleReadingDirection(directionRef.current),
                        { displayStyle: settingsRef.current.displayStyle },
                    ),
                getSourceToken: getBubbleDetectorSourceToken,
                preloadDetection: (img) => {
                    void detectForImage(img, { priority: 'low' });
                },
            });
            window.addEventListener('pointermove', controller.handleHoverMove, { passive: true });
            element.addEventListener('pointerleave', controller.handleHoverLeave, { passive: true });
            return () => {
                controller.clearTimers();
                window.removeEventListener('pointermove', controller.handleHoverMove);
                element.removeEventListener('pointerleave', controller.handleHoverLeave);
            };
        }

        if (settings.showOutlines) {
            setHovered(null);
            return () => {};
        }

        let timer: ReturnType<typeof setTimeout> | undefined;
        const handleMove = (event: PointerEvent) => {
            if (openRef.current) return;
            const img = findPageImageAt(event.clientX, event.clientY);
            if (!img) {
                setHovered(null);
                return;
            }
            if (timer !== undefined) clearTimeout(timer);
            timer = setTimeout(() => {
                const point = clientToNatural(img, event.clientX, event.clientY);
                if (!point) {
                    setHovered(null);
                    return;
                }
                const bubbles = detectClickCandidateSync(
                    img,
                    event.clientX,
                    event.clientY,
                    getBubbleReadingDirection(directionRef.current),
                );
                if (!bubbles) {
                    setHovered(null);
                    void detectForImage(img, { priority: 'low' });
                    return;
                }
                const hit = findBubbleAt(bubbles.bubbles, point.x, point.y, 24);
                if (!hit) {
                    setHovered(null);
                    return;
                }
                const rect = naturalRectToClient(img, hit.rect);
                setHovered(rect ? { ...rect, key: `hover`, kind: hit.kind } : null);
            }, 120);
        };
        const handleLeave = () => setHovered(null);
        element.addEventListener('pointermove', handleMove, { passive: true });
        element.addEventListener('pointerleave', handleLeave, { passive: true });
        return () => {
            if (timer !== undefined) clearTimeout(timer);
            element.removeEventListener('pointermove', handleMove);
            element.removeEventListener('pointerleave', handleLeave);
        };
    }, [
        clearPendingBlankTap,
        clearSingleClickCloseTimer,
        close,
        refineWithFullPage,
        resetSessionSteppingState,
        scrollElementRef,
        settings.enabled,
        settings.hoverToZoom,
        settings.showOutlines,
    ]);

    // Keyboard handling (Escape, arrows) while the popup is open.
    useEffect(() => {
        if (!popup) return () => {};
        const magnifyBindings = hotkeys?.[ReaderHotkey.MAGNIFY_BUBBLE];
        const handleKey = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                event.stopPropagation();
                close();
                return;
            }
            if (matchesHotkey(event, magnifyBindings)) {
                event.preventDefault();
                event.stopPropagation();
                close();
                return;
            }
            if (popup.localOnly) return;
            const rtl = directionRef.current === 1;
            let delta = 0;
            if (event.key === 'ArrowDown') delta = 1;
            else if (event.key === 'ArrowUp') delta = -1;
            else if (event.key === 'ArrowLeft') delta = rtl ? 1 : -1;
            else if (event.key === 'ArrowRight') delta = rtl ? -1 : 1;
            if (delta === 0) return;
            event.preventDefault();
            event.stopPropagation();
            stepBubble(delta);
        };
        document.addEventListener('keydown', handleKey, true);
        return () => document.removeEventListener('keydown', handleKey, true);
    }, [close, hotkeys, popup, stepBubble]);

    const isStickerSessionCommitted = isNaturalStickerSessionVisible(
        isNaturalSticker,
        popup?.token,
        committedToken,
    );

    useEffect(() => {
        if (!popup || !isStickerSessionCommitted) return;
        const frame = requestAnimationFrame(() => cardRef.current?.focus());
        return () => cancelAnimationFrame(frame);
    }, [isStickerSessionCommitted, popup]);

    const bubble = popup?.bubbles[popup.index];
    const displayedSticker = resolveDisplayedNaturalStickerState({
        isNaturalSticker,
        popup,
        committedToken,
        stickerMetrics,
        lastValidIndex: lastValidIndexRef.current,
        lastValidBubble: lastValidBubbleRef.current,
    });
    const displayBubble = displayedSticker.displayBubble ?? bubble;
    const displayIndex = displayedSticker.displayIndex >= 0 ? displayedSticker.displayIndex : (popup?.index ?? 0);
    const activeStickerMetrics = displayedSticker.displayMetrics;

    const sourceRect = useMemo<ScreenRect | null>(
        () =>
            popup && displayBubble
                ? naturalRectToClient(popup.img, activeStickerMetrics?.tightNaturalRect ?? displayBubble.rect)
                : null,
        [activeStickerMetrics?.tightNaturalRect, popup, displayBubble, layoutTick],
    );
    const crop = useMemo(
        () =>
            popup && bubble
                ? computeCropRect(
                      bubble.rect,
                      popup.img.naturalWidth,
                      popup.img.naturalHeight,
                      bubble.kind === 'dark' ? 0.18 : 0.14,
                  )
                : null,
        [popup, bubble],
    );
    const viewport = useMemo(() => {
        const visual = typeof window !== 'undefined' ? window.visualViewport : null;
        return {
            width: visual?.width ?? window.innerWidth,
            height: visual?.height ?? window.innerHeight,
            offsetLeft: visual?.offsetLeft ?? 0,
            offsetTop: visual?.offsetTop ?? 0,
        };
    }, [layoutTick]);

    const effectiveZoom = stickerZoomOverride ?? settings.zoom;
    const contentScale = useMemo(
        () => (popup ? computeImageContentRect(popup.img)?.scale ?? 1 : 1),
        [popup, layoutTick],
    );

    const scaleResult = useMemo(() => {
        if (!crop || !bubble) return null;
        const targetW = isNaturalSticker ? bubble.rect.w : crop.w;
        const targetH = isNaturalSticker ? bubble.rect.h : crop.h;
        const shadowPadEstimate = isNaturalSticker ? (prefersReducedMotion ? 4 : 24) : 12;
        return computePopupScale({
            cropWidth: targetW,
            cropHeight: targetH,
            contentScale,
            viewportWidth: viewport.width,
            viewportHeight: viewport.height,
            insets,
            margin: 8,
            reservedLeft,
            zoom: effectiveZoom,
            padding: shadowPadEstimate,
            minCardWidth: 176,
            footerHeight: 40,
            devicePixelRatio: typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
        });
    }, [
        bubble,
        contentScale,
        crop,
        effectiveZoom,
        insets,
        isNaturalSticker,
        prefersReducedMotion,
        reservedLeft,
        viewport,
    ]);

    const displayScaleResult = useMemo(() => {
        if (!isNaturalSticker || !displayBubble || displayBubble === bubble) return scaleResult;
        const shadowPadEstimate = prefersReducedMotion ? 4 : 24;
        return computePopupScale({
            cropWidth: displayBubble.rect.w,
            cropHeight: displayBubble.rect.h,
            contentScale,
            viewportWidth: viewport.width,
            viewportHeight: viewport.height,
            insets,
            margin: 8,
            reservedLeft,
            zoom: effectiveZoom,
            padding: shadowPadEstimate,
            minCardWidth: 176,
            footerHeight: 40,
            devicePixelRatio: typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
        });
    }, [
        bubble,
        contentScale,
        displayBubble,
        effectiveZoom,
        insets,
        isNaturalSticker,
        prefersReducedMotion,
        reservedLeft,
        scaleResult,
        viewport,
    ]);

    const stickerCanvasCss = useMemo(() => {
        const activeScale = displayScaleResult ?? scaleResult;
        if (!activeScale) return null;
        const availW = Math.max(1, viewport.width - insets.left - insets.right - reservedLeft - 16);
        const availH = Math.max(1, viewport.height - insets.top - insets.bottom - 16 - 40);
        if (!isNaturalSticker) {
            return {
                width: activeScale.contentWidth,
                height: activeScale.contentHeight,
                cardWidth: activeScale.cardWidth,
                cardHeight: activeScale.cardHeight,
            };
        }
        let cssW = activeScale.contentWidth;
        let cssH = activeScale.contentHeight;
        if (activeStickerMetrics) {
            const rawW = activeStickerMetrics.width / Math.max(1, activeStickerMetrics.dpr);
            const rawH = activeStickerMetrics.height / Math.max(1, activeStickerMetrics.dpr);
            const fit = Math.min(1, availW / Math.max(1, rawW), availH / Math.max(1, rawH));
            cssW = Math.max(1, rawW * fit);
            cssH = Math.max(1, rawH * fit);
        } else {
            const fit = Math.min(1, availW / Math.max(1, cssW), availH / Math.max(1, cssH));
            cssW = Math.max(1, cssW * fit);
            cssH = Math.max(1, cssH * fit);
        }
        return {
            width: cssW,
            height: cssH,
            cardWidth: Math.max(cssW, Math.min(availW, 176)),
            cardHeight: cssH + 40,
        };
    }, [activeStickerMetrics, displayScaleResult, insets, isNaturalSticker, reservedLeft, scaleResult, viewport]);

    const classicPlacement = useMemo(() => {
        if (isNaturalSticker || !sourceRect || !scaleResult) return null;
        const result = choosePopupPlacement({
            source: {
                x: sourceRect.x - viewport.offsetLeft,
                y: sourceRect.y - viewport.offsetTop,
                w: sourceRect.w,
                h: sourceRect.h,
            },
            cardWidth: scaleResult.cardWidth,
            cardHeight: scaleResult.cardHeight,
            viewportWidth: viewport.width,
            viewportHeight: viewport.height,
            insets,
            gap: 14,
            margin: 8,
            reservedLeft,
        });
        return {
            ...result,
            x: result.x + viewport.offsetLeft,
            y: result.y + viewport.offsetTop,
        };
    }, [insets, isNaturalSticker, reservedLeft, scaleResult, sourceRect, viewport]);

    const stickerPlacement = useMemo(() => {
        if (!isNaturalSticker || !sourceRect || !stickerCanvasCss) return null;
        const result = chooseStickerPlacement({
            source: {
                x: sourceRect.x - viewport.offsetLeft,
                y: sourceRect.y - viewport.offsetTop,
                w: sourceRect.w,
                h: sourceRect.h,
            },
            stickerWidth: stickerCanvasCss.cardWidth,
            stickerHeight: stickerCanvasCss.cardHeight,
            contentWidth: stickerCanvasCss.width,
            viewportWidth: viewport.width,
            viewportHeight: viewport.height,
            insets,
            margin: 8,
            reservedLeft,
        });
        return {
            ...result,
            x: result.x + viewport.offsetLeft,
            y: result.y + viewport.offsetTop,
        };
    }, [insets, isNaturalSticker, reservedLeft, sourceRect, stickerCanvasCss, viewport]);

    const rgbaFilter = customFilter.value.rgba;

    // Render pipeline:
    // - NATURAL_STICKER: Worker runs U-Net / classic fallback -> R_tight -> Fast Guided Filter ->
    //   optional RGBA tint -> 3-pass O(1) box-blur shadow -> Transferable RGBA -> single putImageData!
    // - CLASSIC_CARD: synchronous canvas drawImage from displayed <img>.
    useEffect(() => {
        const canvas = canvasRef.current;
        if (!canvas || !popup || !bubble || !crop || !scaleResult) return;

        if (!isNaturalSticker) {
            canvas.width = scaleResult.canvasWidth;
            canvas.height = scaleResult.canvasHeight;
            canvas.dataset.readerBubbleStickerReady = 'true';
            delete canvas.dataset.readerBubbleTightRect;
            delete canvas.dataset.readerBubblePads;
            const context = canvas.getContext('2d', { alpha: false });
            if (!context) return;
            const background = theme.palette.background.default;
            try {
                context.fillStyle = background;
                context.fillRect(0, 0, canvas.width, canvas.height);
                context.imageSmoothingEnabled = true;
                context.imageSmoothingQuality = 'high';
                context.drawImage(
                    popup.img,
                    crop.x,
                    crop.y,
                    crop.w,
                    crop.h,
                    0,
                    0,
                    canvas.width,
                    canvas.height,
                );
            } catch {
                context.fillStyle = background;
                context.fillRect(0, 0, canvas.width, canvas.height);
            }
            const computed = window.getComputedStyle(popup.img);
            canvas.style.filter = computed.filter && computed.filter !== 'none' ? computed.filter : '';
            canvas.style.imageRendering = computed.imageRendering || '';
            return () => {
                canvas.width = 0;
                canvas.height = 0;
            };
        }

        // NATURAL_STICKER path: full calculation offloaded to BubbleDetectorWorker (`bubble_core.wasm`).
        const reqSeq = ++stickerReqSeqRef.current;
        const controller = new AbortController();
        let cancelled = false;
        const preserveCommittedCanvas = committedTokenRef.current === popup.token;
        if (!preserveCommittedCanvas) {
            canvas.dataset.readerBubbleStickerReady = 'false';
            delete canvas.dataset.readerBubbleTightRect;
            delete canvas.dataset.readerBubblePads;
        }

        const dpr = scaleResult.devicePixelRatio;
        const targetPixelScale = Math.max(0.5, scaleResult.scale * contentScale * dpr);
        const computed = window.getComputedStyle(popup.img);
        const imgFilter = computed.filter && computed.filter !== 'none' ? computed.filter : '';
        const hasInvertFilter =
            Boolean(customFilter.value.invert) ||
            popup.img.dataset.readerHasInvert === 'true' ||
            imgFilter.includes('invert(');
        const shadowEnabled = !prefersReducedMotion && !hasInvertFilter;
        const stickerKey = `${popup.token}:${popup.index}`;
        const allowManualFallback = Boolean(popup.localOnly && bubble.score <= 0.25);

        void renderNaturalStickerForImage(popup.img, {
            bubbleRect: bubble.rect,
            tapPoint: popup.point,
            bubbleKind: bubble.kind,
            targetPixelScale,
            colorFilter: customFilter.value,
            rgbaTint: rgbaFilter.enabled
                ? {
                      enabled: true,
                      red: rgbaFilter.value.red,
                      green: rgbaFilter.value.green,
                      blue: rgbaFilter.value.blue,
                      alpha: rgbaFilter.value.alpha,
                      blendMode: rgbaFilter.value.blendMode,
                  }
                : null,
            shadowEnabled,
            devicePixelRatio: dpr,
            allowManualFallback,
            signal: controller.signal,
        }).then((result) => {
            if (cancelled || reqSeq !== stickerReqSeqRef.current) return;
            if (!result) {
                if (handleStage3NullRejection(popup)) return;
                scheduleVetoReplay(popup);
                close();
                return;
            }
            clearPendingBlankTap(false);
            if (stepDirRef.current === 0) {
                setStage3PrewarmVerdict(popup.token, popup.point.x, popup.point.y, 'valid');
            }
            const activeCanvas = canvasRef.current;
            if (!activeCanvas) return;
            const context = activeCanvas.getContext('2d', { alpha: true });
            if (!context) return;
            activeCanvas.width = result.width;
            activeCanvas.height = result.height;
            // Single zero-loop paint from Worker-transferred RGBA buffer.
            const imageData = new ImageData(
                new Uint8ClampedArray(result.rgbaBuffer),
                result.width,
                result.height,
            );
            context.putImageData(imageData, 0, 0);
            // Color filters were applied strictly to foreground pixels in the Worker (`Rev44-P1-2`),
            // so the canvas itself keeps no CSS filter (independent shadow layer is never inverted).
            activeCanvas.style.filter = '';
            activeCanvas.style.imageRendering = computed.imageRendering || '';
            activeCanvas.dataset.readerBubbleStickerReady = 'true';
            activeCanvas.dataset.readerBubbleNeural = result.usedNeuralModel ? '1' : '0';
            activeCanvas.dataset.readerBubbleTightRect = `${result.tightNaturalRect.x},${result.tightNaturalRect.y},${result.tightNaturalRect.w},${result.tightNaturalRect.h}`;
            activeCanvas.dataset.readerBubblePads = `${result.padLeft},${result.padTop},${result.padRight},${result.padBottom}`;
            const committedBubble = popup.bubbles[popup.index] ?? bubble;
            committedTokenRef.current = popup.token;
            lastValidIndexRef.current = popup.index;
            lastValidBubbleRef.current = committedBubble;
            lastValidBubblesRef.current = popup.bubbles;
            stepDirRef.current = 0;
            setCommittedToken(popup.token);
            setStickerMetrics({
                key: stickerKey,
                token: popup.token,
                index: popup.index,
                bubble: committedBubble,
                width: result.width,
                height: result.height,
                tightWidth: result.tightWidth,
                tightHeight: result.tightHeight,
                padLeft: result.padLeft,
                padTop: result.padTop,
                padRight: result.padRight,
                padBottom: result.padBottom,
                tightNaturalRect: result.tightNaturalRect,
                usedNeuralModel: result.usedNeuralModel,
                dpr,
            });
        });

        return () => {
            cancelled = true;
            controller.abort();
            // Rev441-P1-3: Preserve already-painted sticker canvas across same-session stepping
            // so fake candidates never flash blank or stretch old pixels before Stage-3 commits.
            if (committedTokenRef.current !== popup.token) {
                canvas.width = 0;
                canvas.height = 0;
                delete canvas.dataset.readerBubbleTightRect;
                delete canvas.dataset.readerBubblePads;
            }
        };
    }, [
        bubble,
        clearPendingBlankTap,
        close,
        contentScale,
        crop,
        customFilter.value,
        handleStage3NullRejection,
        isNaturalSticker,
        popup,
        prefersReducedMotion,
        rgbaFilter.enabled,
        rgbaFilter.value.alpha,
        rgbaFilter.value.blendMode,
        rgbaFilter.value.blue,
        rgbaFilter.value.green,
        rgbaFilter.value.red,
        scaleResult,
        scheduleVetoReplay,
        theme.palette.background.default,
    ]);

    // Recompute client rects after scrolling (the natural bubble is stable).
    useEffect(() => {
        if (!popup) return () => {};
        const element = scrollElementRef.current;
        const schedule = () => bumpLayout();
        element?.addEventListener('scroll', schedule, { passive: true });
        window.addEventListener('resize', schedule);
        return () => {
            element?.removeEventListener('scroll', schedule);
            window.removeEventListener('resize', schedule);
        };
    }, [bumpLayout, popup, scrollElementRef]);

    // 1A deterministic single-click close: backdrop always closes directly (no silent bubble switching).
    const handleBackdropClick = () => {
        if (!popup) return;
        close();
    };

    const handleStickerCanvasClick = (event: React.MouseEvent<HTMLCanvasElement>) => {
        event.stopPropagation();
        if (!popup) return;
        if (event.detail >= 2) {
            clearSingleClickCloseTimer();
            return;
        }
        clearSingleClickCloseTimer();
        singleClickCloseTimerRef.current = setTimeout(() => {
            singleClickCloseTimerRef.current = undefined;
            close();
        }, 220);
    };

    const handleStickerCanvasDoubleClick = (event: React.MouseEvent<HTMLCanvasElement>) => {
        event.stopPropagation();
        clearSingleClickCloseTimer();
        setStickerZoomOverride((previous) => {
            const current = previous ?? settingsRef.current.zoom;
            return current === '2.5' ? 'auto' : '2.5';
        });
    };

    const activePlacement = isNaturalSticker ? stickerPlacement : classicPlacement;
    const showPopup = Boolean(
        popup && bubble && crop && scaleResult && stickerCanvasCss && activePlacement && sourceRect,
    );
    const zIndex = theme.zIndex.modal + 1;

    const overlay = (
        <>
            {settings.enabled && settings.showOutlines && outlines.length > 0 && (
                <Box
                    sx={{
                        position: 'fixed',
                        inset: 0,
                        pointerEvents: 'none',
                        zIndex: theme.zIndex.modal - 1,
                    }}
                >
                    {outlines.map((entry) => (
                        <Box
                            key={entry.key}
                            data-reader-bubble-outline={entry.kind}
                            sx={{
                                position: 'absolute',
                                left: entry.x,
                                top: entry.y,
                                width: entry.w,
                                height: entry.h,
                                border: '1px dashed',
                                borderColor: 'primary.main',
                                borderRadius: '8px',
                                opacity: 0.55,
                            }}
                        />
                    ))}
                </Box>
            )}
            {settings.enabled && !settings.showOutlines && !settings.hoverToZoom && hovered && !popup && (
                <Box
                    data-reader-bubble-outline="hover"
                    sx={{
                        position: 'fixed',
                        left: hovered.x,
                        top: hovered.y,
                        width: hovered.w,
                        height: hovered.h,
                        border: '1px solid',
                        borderColor: 'primary.main',
                        borderRadius: '10px',
                        opacity: 0.45,
                        pointerEvents: 'none',
                        zIndex: theme.zIndex.modal - 1,
                    }}
                />
            )}
            {showPopup && popup && bubble && scaleResult && stickerCanvasCss && activePlacement && sourceRect && (
                <Box
                    data-reader-bubble-backdrop="true"
                    data-reader-bubble-committed={isStickerSessionCommitted ? 'true' : 'false'}
                    onClick={handleBackdropClick}
                    sx={{
                        position: 'fixed',
                        inset: 0,
                        zIndex,
                        background: isNaturalSticker ? 'rgba(0, 0, 0, 0.16)' : 'rgba(0, 0, 0, 0.32)',
                        opacity: isStickerSessionCommitted ? 1 : 0,
                        visibility: isStickerSessionCommitted ? 'visible' : 'hidden',
                        pointerEvents: isStickerSessionCommitted ? 'auto' : 'none',
                        ...(isStickerSessionCommitted
                            ? {
                                  '@media (prefers-reduced-motion: no-preference)': {
                                      animation: 'reader-bubble-fade 120ms ease-out',
                                  },
                              }
                            : {}),
                        '@keyframes reader-bubble-fade': {
                            from: { opacity: 0 },
                            to: { opacity: 1 },
                        },
                    }}
                >
                    <Box
                        data-reader-bubble-source="true"
                        sx={{
                            position: 'fixed',
                            left: sourceRect.x,
                            top: sourceRect.y,
                            width: sourceRect.w,
                            height: sourceRect.h,
                            border: isNaturalSticker ? '1px solid' : '2px solid',
                            borderColor: 'primary.main',
                            borderRadius: '12px',
                            opacity: isStickerSessionCommitted ? (isNaturalSticker ? 0.28 : 1) : 0,
                            visibility: isStickerSessionCommitted ? 'visible' : 'hidden',
                            pointerEvents: 'none',
                            boxSizing: 'border-box',
                        }}
                    />
                    {isNaturalSticker && stickerPlacement ? (
                        <Box
                            key={popup.token}
                            ref={cardRef}
                            data-reader-bubble-popup="true"
                            data-reader-bubble-style="natural_sticker"
                            role="dialog"
                            aria-modal="true"
                            aria-label={rt('气泡放大')}
                            tabIndex={-1}
                            style={
                                {
                                    '--sticker-dx': `${stickerPlacement.originDx.toFixed(1)}px`,
                                    '--sticker-dy': `${stickerPlacement.originDy.toFixed(1)}px`,
                                    '--sticker-scale': `${stickerPlacement.initialScale.toFixed(3)}`,
                                } as React.CSSProperties
                            }
                            sx={{
                                position: 'fixed',
                                left: stickerPlacement.x,
                                top: stickerPlacement.y,
                                width: stickerCanvasCss.cardWidth,
                                height: stickerCanvasCss.cardHeight,
                                boxSizing: 'border-box',
                                p: 0,
                                display: 'flex',
                                flexDirection: 'column',
                                alignItems: 'center',
                                justifyContent: 'flex-start',
                                gap: 0,
                                background: 'transparent',
                                border: 'none',
                                boxShadow: 'none',
                                outline: 'none',
                                overflow: 'visible',
                                opacity: isStickerSessionCommitted ? 1 : 0,
                                visibility: isStickerSessionCommitted ? 'visible' : 'hidden',
                                pointerEvents: isStickerSessionCommitted ? 'auto' : 'none',
                                ...(isStickerSessionCommitted
                                    ? {
                                          '@media (prefers-reduced-motion: no-preference)': {
                                              animation:
                                                  'reader-bubble-sticker-grow 180ms cubic-bezier(0.22, 1.18, 0.36, 1)',
                                          },
                                      }
                                    : {}),
                                '@media (prefers-reduced-motion: reduce)': {
                                    animation: 'none',
                                    transition: 'none',
                                    boxShadow: 'none',
                                },
                                '@keyframes reader-bubble-sticker-grow': {
                                    from: {
                                        opacity: 0.72,
                                        transform:
                                            'translate(var(--sticker-dx), var(--sticker-dy)) scale(var(--sticker-scale))',
                                    },
                                    to: {
                                        opacity: 1,
                                        transform: 'translate(0px, 0px) scale(1)',
                                    },
                                },
                            }}
                        >
                            <Box
                                sx={{
                                    position: 'relative',
                                    flex: '0 0 auto',
                                    width: stickerCanvasCss.width,
                                    height: stickerCanvasCss.height,
                                    background: 'transparent',
                                    display: 'flex',
                                    alignItems: 'center',
                                    justifyContent: 'center',
                                }}
                            >
                                <canvas
                                    key="natural_sticker"
                                    ref={canvasRef}
                                    aria-label={rt('放大的气泡')}
                                    data-reader-bubble-sticker-canvas="true"
                                    onClick={handleStickerCanvasClick}
                                    onDoubleClick={handleStickerCanvasDoubleClick}
                                    style={{
                                        display: 'block',
                                        width: '100%',
                                        height: '100%',
                                        background: 'transparent',
                                        cursor: 'pointer',
                                    }}
                                />
                            </Box>
                            <Stack
                                direction="row"
                                onClick={(event) => event.stopPropagation()}
                                sx={{
                                    flex: '0 0 auto',
                                    mt: '4px',
                                    height: 36,
                                    minWidth: Math.min(176, stickerCanvasCss.cardWidth),
                                    px: 1,
                                    boxSizing: 'border-box',
                                    borderRadius: '999px',
                                    bgcolor: 'background.paper',
                                    color: 'text.primary',
                                    border: '1px solid',
                                    borderColor: 'divider',
                                    boxShadow: 'none',
                                    justifyContent: 'space-between',
                                    alignItems: 'center',
                                    gap: 0.5,
                                    opacity: isStickerSessionCommitted ? 0.92 : 0,
                                    pointerEvents: isStickerSessionCommitted ? 'auto' : 'none',
                                }}
                            >
                                <Stack direction="row" sx={{ alignItems: 'center', gap: 0.25 }}>
                                    <IconButton
                                        size="small"
                                        aria-label={rt('上一个气泡')}
                                        disabled={popup.localOnly}
                                        onClick={(event) => {
                                            event.stopPropagation();
                                            stepBubble(-1);
                                        }}
                                    >
                                        <ChevronLeftIcon fontSize="small" />
                                    </IconButton>
                                    <Typography variant="caption" aria-live="polite" sx={{ whiteSpace: 'nowrap' }}>
                                        {popup.localOnly ? rt('局部') : `${displayIndex + 1} / ${popup.bubbles.length}`}
                                    </Typography>
                                    <IconButton
                                        size="small"
                                        aria-label={rt('下一个气泡')}
                                        disabled={popup.localOnly}
                                        onClick={(event) => {
                                            event.stopPropagation();
                                            stepBubble(1);
                                        }}
                                    >
                                        <ChevronRightIcon fontSize="small" />
                                    </IconButton>
                                </Stack>
                                <IconButton
                                    size="small"
                                    aria-label={rt('关闭气泡放大')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        close();
                                    }}
                                >
                                    <CloseIcon fontSize="small" />
                                </IconButton>
                            </Stack>
                        </Box>
                    ) : (
                        <Box
                            ref={cardRef}
                            data-reader-bubble-popup="true"
                            data-reader-bubble-style="classic_card"
                            role="dialog"
                            aria-modal="true"
                            aria-label={rt('气泡放大')}
                            tabIndex={-1}
                            onClick={(event) => event.stopPropagation()}
                            sx={{
                                position: 'fixed',
                                left: activePlacement.x,
                                top: activePlacement.y,
                                width: scaleResult.cardWidth,
                                height: scaleResult.cardHeight,
                                boxSizing: 'border-box',
                                p: '12px',
                                display: 'flex',
                                flexDirection: 'column',
                                gap: 0,
                                bgcolor: 'background.paper',
                                color: 'text.primary',
                                border: '1px solid',
                                borderColor: 'divider',
                                borderRadius: '16px',
                                boxShadow: 8,
                                isolation: 'isolate',
                                overflow: 'hidden',
                                outline: 'none',
                                '@media (prefers-reduced-motion: reduce)': {
                                    boxShadow: 'none',
                                    transition: 'none',
                                },
                            }}
                        >
                            <Box
                                sx={{
                                    position: 'relative',
                                    flex: '0 0 auto',
                                    width: scaleResult.contentWidth,
                                    height: scaleResult.contentHeight,
                                    mx: 'auto',
                                    borderRadius: '10px',
                                    overflow: 'hidden',
                                    background: theme.palette.background.default,
                                }}
                            >
                                <canvas
                                    key="classic_card"
                                    ref={canvasRef}
                                    aria-label={rt('放大的气泡')}
                                    style={{
                                        display: 'block',
                                        width: '100%',
                                        height: '100%',
                                        objectFit: 'contain',
                                    }}
                                />
                                {rgbaFilter.enabled && (
                                    <Box
                                        sx={{
                                            position: 'absolute',
                                            inset: 0,
                                            pointerEvents: 'none',
                                            background: `rgba(${rgbaFilter.value.red} ${rgbaFilter.value.green} ${rgbaFilter.value.blue} / ${rgbaFilter.value.alpha}%)`,
                                            mixBlendMode: rgbaFilter.value.blendMode,
                                        }}
                                    />
                                )}
                            </Box>
                            <Stack
                                direction="row"
                                sx={{
                                    flex: '0 0 auto',
                                    mt: '4px',
                                    height: 36,
                                    boxSizing: 'border-box',
                                    borderTop: '1px solid',
                                    borderColor: 'divider',
                                    pt: 0.5,
                                    justifyContent: 'space-between',
                                    alignItems: 'center',
                                    gap: 1,
                                }}
                            >
                                <Stack direction="row" sx={{ alignItems: 'center', gap: 0.5 }}>
                                    <IconButton
                                        size="small"
                                        aria-label={rt('上一个气泡')}
                                        disabled={popup.localOnly}
                                        onClick={(event) => {
                                            event.stopPropagation();
                                            setBubbleIndex(moveBubbleSelection(popup.index, -1, popup.bubbles.length));
                                        }}
                                    >
                                        <ChevronLeftIcon />
                                    </IconButton>
                                    <Typography variant="caption" aria-live="polite" sx={{ whiteSpace: 'nowrap' }}>
                                        {popup.localOnly ? rt('局部') : `${displayIndex + 1} / ${popup.bubbles.length}`}
                                    </Typography>
                                    <IconButton
                                        size="small"
                                        aria-label={rt('下一个气泡')}
                                        disabled={popup.localOnly}
                                        onClick={(event) => {
                                            event.stopPropagation();
                                            setBubbleIndex(moveBubbleSelection(popup.index, 1, popup.bubbles.length));
                                        }}
                                    >
                                        <ChevronRightIcon />
                                    </IconButton>
                                </Stack>
                                <IconButton
                                    size="small"
                                    aria-label={rt('关闭气泡放大')}
                                    onClick={(event) => {
                                        event.stopPropagation();
                                        close();
                                    }}
                                >
                                    <CloseIcon />
                                </IconButton>
                            </Stack>
                        </Box>
                    )}
                </Box>
            )}
        </>
    );

    if (typeof document === 'undefined') return null;
    return createPortal(overlay, document.body);
};
