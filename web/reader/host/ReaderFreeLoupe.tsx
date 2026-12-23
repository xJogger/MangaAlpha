/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.9)

/**
 * Zero-AI / zero-WASM 60fps rounded-rectangle local magnifier ("普通局部放大镜").
 *
 * - Reuses only already-decoded `<img data-reader-page-image="true">` elements
 *   via Canvas 2D + rAF throttling (0 network fetches, 0 Worker, 0 `.wasm`/`.mabm`).
 * - Works on ALL browsers including devices without WebAssembly SIMD.
 * - PC: hold custom hotkey (default Z) or right-drag (Shift+Right passes native
 *   context menu); mouse wheel dynamically adjusts 1.5x ~ 4.0x (step 0.25x).
 * - Decision E1: in AI `'bubble'` mode, holding Z temporarily invokes this loupe
 *   without touching AI bubble click / right-click / long-press interactions.
 * - Mobile: single-finger long-press (~350ms) + drag with automatic finger-avoidance
 *   placement; two-finger touch immediately cancels to yield to native pinch-zoom.
 */

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import { useTheme } from '@mui/material/styles';
import { useNavBarContext } from '@/features/navigation-bar/NavbarContext.tsx';
import { ReaderService } from '@/features/reader/services/ReaderService.ts';
import {
    useReaderChaptersStore,
    useReaderOverlayStore,
    useReaderPagesStore,
    useReaderSettingsStore,
} from '@/features/reader/stores/ReaderStore.ts';
import {
    clampFreeLoupeZoom,
    isBubbleZoomHardwareSupported,
    matchesFreeLoupeKey,
    sanitizeBubbleSettings,
    type BubbleMagnifierSettings,
} from '@/host/BubbleDetectorTypes.ts';
import {
    clientToNatural,
    computeImageContentRect,
    type ImageContentRect,
} from '@/host/BubbleGeometry.ts';
import {
    isBubbleMagnifierOpen,
    setFreeLoupeActive,
    suppressBubbleClickFor,
    suppressBubbleSwipeFor,
} from '@/host/BubbleInteraction.ts';
import {
    computeFreeLoupeDimensions,
    computeFreeLoupeDrawPlan,
    computeFreeLoupePlacement,
    findFreeLoupePageImageAt,
    formatFreeLoupeZoom,
    FREE_LOUPE_LONG_PRESS_MS,
    isEditableKeyboardTarget,
    resolveFreeLoupeCapabilities,
    shouldAllowNativeContextMenu,
    shouldCancelActiveTouchLoupe,
    shouldCancelTouchLongPress,
    stepFreeLoupeZoom,
    type FreeLoupeCapabilities,
} from '@/host/FreeLoupeGeometry.ts';
import { measureSafeAreaInsets } from '@/host/ReaderImageFilterService.ts';

export type FreeLoupeTriggerKind = 'hotkey' | 'right_drag' | 'touch';

interface ActiveLoupeSession {
    trigger: FreeLoupeTriggerKind;
    pointerX: number;
    pointerY: number;
    img: HTMLImageElement;
    contentRect: ImageContentRect;
    naturalX: number;
    naturalY: number;
}

interface PendingTouchLongPress {
    identifier: number;
    startX: number;
    startY: number;
    curX: number;
    curY: number;
    timer: ReturnType<typeof setTimeout>;
}

function hasBlockingModal(): boolean {
    if (typeof document === 'undefined') return false;
    return Boolean(
        document.querySelector(
            '.MuiDialog-root:not([aria-hidden="true"]), .MuiModal-root:not([aria-hidden="true"])',
        ),
    );
}

function isVisualViewportZoomed(): boolean {
    return typeof window !== 'undefined' && Boolean(window.visualViewport && window.visualViewport.scale > 1.01);
}

function queryPrefersReducedMotion(): boolean {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false;
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
}

function clampCoord(value: number, min: number, max: number): number {
    if (max < min) return min;
    return value < min ? min : value > max ? max : value;
}

function resolveLoupeTargetAt(
    clientX: number,
    clientY: number,
    fallbackImg: HTMLImageElement | null,
    allowEdgeClamp: boolean,
): { img: HTMLImageElement; contentRect: ImageContentRect; naturalX: number; naturalY: number } | null {
    const hitImg = findFreeLoupePageImageAt(clientX, clientY);
    if (hitImg && hitImg.complete && hitImg.naturalWidth > 0 && hitImg.naturalHeight > 0) {
        const contentRect = computeImageContentRect(hitImg);
        const nat = clientToNatural(hitImg, clientX, clientY, contentRect);
        if (contentRect && nat) {
            return { img: hitImg, contentRect, naturalX: nat.x, naturalY: nat.y };
        }
    }
    if (
        allowEdgeClamp &&
        fallbackImg &&
        fallbackImg.isConnected &&
        fallbackImg.complete &&
        fallbackImg.naturalWidth > 0 &&
        fallbackImg.naturalHeight > 0
    ) {
        const contentRect = computeImageContentRect(fallbackImg);
        if (contentRect && contentRect.scale > 0) {
            const natX = clampCoord((clientX - contentRect.x) / contentRect.scale, 0, fallbackImg.naturalWidth);
            const natY = clampCoord((clientY - contentRect.y) / contentRect.scale, 0, fallbackImg.naturalHeight);
            return { img: fallbackImg, contentRect, naturalX: natX, naturalY: natY };
        }
    }
    return null;
}

export const ReaderFreeLoupe = ({
    scrollElementRef,
}: {
    scrollElementRef: React.MutableRefObject<HTMLDivElement | null>;
}) => {
    const theme = useTheme();
    const { readerNavBarWidth } = useNavBarContext();
    const bubbleMagnifier = useReaderSettingsStore('bubbleMagnifier');
    const customFilter = useReaderSettingsStore('customFilter');
    const safeAreaInset = useReaderSettingsStore('safeAreaInset');
    const readingMode = useReaderSettingsStore('readingMode');
    const pageScaleMode = useReaderSettingsStore('pageScaleMode');
    const shouldCropBorders = useReaderSettingsStore('shouldCropBorders');
    const currentPageIndex = useReaderPagesStore('currentPageIndex');
    const currentChapter = useReaderChaptersStore('currentChapter');
    const isOverlayVisible = useReaderOverlayStore('isVisible');

    const hardwareSupported = useMemo(() => isBubbleZoomHardwareSupported(), []);
    const settings = useMemo<BubbleMagnifierSettings>(
        () => sanitizeBubbleSettings(bubbleMagnifier.value),
        [bubbleMagnifier.value],
    );
    const capabilities = useMemo<FreeLoupeCapabilities>(
        () => resolveFreeLoupeCapabilities(settings.magnifierMode, hardwareSupported),
        [hardwareSupported, settings.magnifierMode],
    );
    const anyCapability = capabilities.hotkey || capabilities.rightDrag || capabilities.touchLongPress;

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

    const [activeTrigger, setActiveTrigger] = useState<FreeLoupeTriggerKind | null>(null);
    const [prefersReducedMotion, setPrefersReducedMotion] = useState<boolean>(queryPrefersReducedMotion);

    const frameRef = useRef<HTMLDivElement | null>(null);
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const badgeRef = useRef<HTMLSpanElement | null>(null);

    const settingsRef = useRef(settings);
    const capabilitiesRef = useRef(capabilities);
    const insetsRef = useRef(insets);
    const reservedLeftRef = useRef(reservedLeft);
    const overlayVisibleRef = useRef(isOverlayVisible);
    const themeBgRef = useRef(theme.palette.background.default);

    const activeSessionRef = useRef<ActiveLoupeSession | null>(null);
    const lastPointerRef = useRef<{ x: number; y: number } | null>(null);
    const hotkeyHeldRef = useRef(false);
    const rightDragHeldRef = useRef(false);
    const touchLoupeIdRef = useRef<number | null>(null);
    const touchPendingRef = useRef<PendingTouchLongPress | null>(null);
    const suppressContextMenuUntilRef = useRef(0);
    const liveZoomRef = useRef<number>(settings.freeLoupeZoom);
    const zoomDirtyRef = useRef(false);
    const zoomCommitTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
    const rafIdRef = useRef<number>(0);

    settingsRef.current = settings;
    capabilitiesRef.current = capabilities;
    insetsRef.current = insets;
    reservedLeftRef.current = reservedLeft;
    overlayVisibleRef.current = isOverlayVisible;
    themeBgRef.current = theme.palette.background.default;

    // Keep live zoom aligned when user edits setting in drawer while loupe is closed.
    useEffect(() => {
        if (!activeSessionRef.current && !zoomDirtyRef.current) {
            liveZoomRef.current = clampFreeLoupeZoom(settings.freeLoupeZoom);
        }
    }, [settings.freeLoupeZoom]);

    const flushZoomCommit = useCallback(() => {
        if (zoomCommitTimerRef.current !== undefined) {
            clearTimeout(zoomCommitTimerRef.current);
            zoomCommitTimerRef.current = undefined;
        }
        if (!zoomDirtyRef.current) return;
        zoomDirtyRef.current = false;
        const nextZoom = clampFreeLoupeZoom(liveZoomRef.current);
        const latest = settingsRef.current;
        ReaderService.updateSetting(
            'bubbleMagnifier',
            sanitizeBubbleSettings({ ...latest, freeLoupeZoom: nextZoom }),
            true,
        );
    }, []);

    const scheduleZoomCommit = useCallback(
        (nextZoom: number) => {
            zoomDirtyRef.current = true;
            if (zoomCommitTimerRef.current !== undefined) {
                clearTimeout(zoomCommitTimerRef.current);
            }
            const latest = settingsRef.current;
            ReaderService.updateSetting(
                'bubbleMagnifier',
                sanitizeBubbleSettings({ ...latest, freeLoupeZoom: nextZoom }),
                false,
            );
            zoomCommitTimerRef.current = setTimeout(() => {
                zoomCommitTimerRef.current = undefined;
                flushZoomCommit();
            }, 250);
        },
        [flushZoomCommit],
    );

    const clearTouchPending = useCallback(() => {
        const pending = touchPendingRef.current;
        if (pending) {
            clearTimeout(pending.timer);
            touchPendingRef.current = null;
        }
    }, []);

    const paintNow = useCallback(() => {
        const session = activeSessionRef.current;
        const frame = frameRef.current;
        const canvas = canvasRef.current;
        if (!session || !frame || !canvas) return;

        const target = resolveLoupeTargetAt(
            session.pointerX,
            session.pointerY,
            session.img,
            session.trigger !== 'hotkey',
        );
        if (!target) {
            frame.style.visibility = 'hidden';
            return;
        }
        session.img = target.img;
        session.contentRect = target.contentRect;
        session.naturalX = target.naturalX;
        session.naturalY = target.naturalY;

        const visual = typeof window !== 'undefined' ? window.visualViewport : null;
        const viewportWidth = visual?.width ?? window.innerWidth;
        const viewportHeight = visual?.height ?? window.innerHeight;
        const offsetLeft = visual?.offsetLeft ?? 0;
        const offsetTop = visual?.offsetTop ?? 0;
        const isTouch = session.trigger === 'touch';

        const dims = computeFreeLoupeDimensions({
            viewportWidth,
            viewportHeight,
            insets: insetsRef.current,
            reservedLeft: reservedLeftRef.current,
            sizePreset: settingsRef.current.freeLoupeSize,
            isTouch,
        });
        const placement = computeFreeLoupePlacement({
            pointerX: session.pointerX - offsetLeft,
            pointerY: session.pointerY - offsetTop,
            lensWidth: dims.width,
            lensHeight: dims.height,
            viewportWidth,
            viewportHeight,
            insets: insetsRef.current,
            reservedLeft: reservedLeftRef.current,
            isTouch,
        });
        const plan = computeFreeLoupeDrawPlan({
            naturalX: session.naturalX,
            naturalY: session.naturalY,
            naturalWidth: session.img.naturalWidth,
            naturalHeight: session.img.naturalHeight,
            contentScale: session.contentRect.scale,
            lensWidth: dims.width,
            lensHeight: dims.height,
            zoom: liveZoomRef.current,
            devicePixelRatio: typeof window !== 'undefined' ? window.devicePixelRatio || 1 : 1,
        });
        if (!plan) {
            frame.style.visibility = 'hidden';
            return;
        }

        const x = placement.x + offsetLeft;
        const y = placement.y + offsetTop;
        frame.style.visibility = 'visible';
        frame.style.width = `${dims.width}px`;
        frame.style.height = `${dims.height}px`;
        frame.style.transform = `translate3d(${Math.round(x)}px, ${Math.round(y)}px, 0)`;
        frame.dataset.readerFreeLoupeZoom = String(plan.zoom);
        frame.dataset.readerFreeLoupePlacement = placement.placement;
        if (badgeRef.current) {
            badgeRef.current.textContent = formatFreeLoupeZoom(plan.zoom);
        }

        if (canvas.width !== plan.canvasWidth || canvas.height !== plan.canvasHeight) {
            canvas.width = plan.canvasWidth;
            canvas.height = plan.canvasHeight;
        }
        const ctx = canvas.getContext('2d', { alpha: false });
        if (!ctx) return;

        const background = themeBgRef.current || '#000';
        try {
            ctx.fillStyle = background;
            ctx.fillRect(0, 0, plan.canvasWidth, plan.canvasHeight);
            ctx.imageSmoothingEnabled = true;
            ctx.imageSmoothingQuality = 'high';
            if (plan.sw > 0 && plan.sh > 0 && plan.dw > 0 && plan.dh > 0) {
                ctx.drawImage(
                    session.img,
                    plan.sx,
                    plan.sy,
                    plan.sw,
                    plan.sh,
                    plan.dx,
                    plan.dy,
                    plan.dw,
                    plan.dh,
                );
            }
        } catch {
            ctx.fillStyle = background;
            ctx.fillRect(0, 0, plan.canvasWidth, plan.canvasHeight);
        }

        try {
            const computed = window.getComputedStyle(session.img);
            canvas.style.filter = computed.filter && computed.filter !== 'none' ? computed.filter : '';
            canvas.style.imageRendering = computed.imageRendering || '';
        } catch {
            canvas.style.filter = '';
            canvas.style.imageRendering = '';
        }
    }, []);

    const schedulePaint = useCallback(() => {
        if (rafIdRef.current !== 0) return;
        rafIdRef.current = requestAnimationFrame(() => {
            rafIdRef.current = 0;
            paintNow();
        });
    }, [paintNow]);

    const closeLoupe = useCallback(() => {
        if (rafIdRef.current !== 0) {
            cancelAnimationFrame(rafIdRef.current);
            rafIdRef.current = 0;
        }
        const wasActive = activeSessionRef.current !== null;
        activeSessionRef.current = null;
        touchLoupeIdRef.current = null;
        setFreeLoupeActive(false);
        if (wasActive) {
            setActiveTrigger(null);
            flushZoomCommit();
        }
    }, [flushZoomCommit]);

    const closeAllAndResetGestureState = useCallback(() => {
        hotkeyHeldRef.current = false;
        rightDragHeldRef.current = false;
        clearTouchPending();
        closeLoupe();
    }, [clearTouchPending, closeLoupe]);

    const activateOrUpdateAt = useCallback(
        (trigger: FreeLoupeTriggerKind, clientX: number, clientY: number): boolean => {
            if (overlayVisibleRef.current || hasBlockingModal() || isVisualViewportZoomed()) {
                return false;
            }
            if (trigger === 'hotkey' && isBubbleMagnifierOpen()) {
                return false;
            }
            const existing = activeSessionRef.current;
            const target = resolveLoupeTargetAt(
                clientX,
                clientY,
                existing?.img ?? null,
                trigger !== 'hotkey',
            );
            if (!target) {
                return false;
            }
            activeSessionRef.current = {
                trigger,
                pointerX: clientX,
                pointerY: clientY,
                img: target.img,
                contentRect: target.contentRect,
                naturalX: target.naturalX,
                naturalY: target.naturalY,
            };
            setFreeLoupeActive(true);
            setActiveTrigger((prev) => (prev === trigger ? prev : trigger));
            schedulePaint();
            return true;
        },
        [schedulePaint],
    );

    // Paint synchronously on mount of the portal frame to eliminate any 1-frame flash.
    useLayoutEffect(() => {
        if (!activeTrigger) return;
        paintNow();
    }, [activeTrigger, paintNow]);

    // Track prefers-reduced-motion dynamically.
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

    // Close on navigation, layout/filter changes, overlay open, or capability disable.
    useEffect(() => {
        closeAllAndResetGestureState();
    }, [
        anyCapability,
        closeAllAndResetGestureState,
        currentChapter?.id,
        currentPageIndex,
        isOverlayVisible,
        pageScaleMode.value,
        readingMode.value,
        settings.magnifierMode,
        shouldCropBorders.value,
    ]);

    // Unmount cleanup.
    useEffect(
        () => () => {
            closeAllAndResetGestureState();
            flushZoomCommit();
        },
        [closeAllAndResetGestureState, flushZoomCommit],
    );

    // PC interaction: passive pointer tracking + hold hotkey (Z / custom) + right-button drag.
    useEffect(() => {
        if (!capabilities.hotkey && !capabilities.rightDrag) return () => {};

        const handlePointerMove = (event: PointerEvent) => {
            if (event.pointerType === 'touch') return;
            lastPointerRef.current = { x: event.clientX, y: event.clientY };

            if (rightDragHeldRef.current) {
                if (typeof event.buttons === 'number' && (event.buttons & 2) === 0) {
                    rightDragHeldRef.current = false;
                    if (activeSessionRef.current?.trigger === 'right_drag') {
                        closeLoupe();
                    }
                    return;
                }
                const session = activeSessionRef.current;
                if (session && session.trigger === 'right_drag') {
                    session.pointerX = event.clientX;
                    session.pointerY = event.clientY;
                    schedulePaint();
                } else {
                    activateOrUpdateAt('right_drag', event.clientX, event.clientY);
                }
                return;
            }

            if (hotkeyHeldRef.current) {
                const session = activeSessionRef.current;
                if (session && session.trigger === 'hotkey') {
                    session.pointerX = event.clientX;
                    session.pointerY = event.clientY;
                    schedulePaint();
                } else {
                    activateOrUpdateAt('hotkey', event.clientX, event.clientY);
                }
            }
        };

        const handleMouseMoveFallback = (event: MouseEvent) => {
            lastPointerRef.current = { x: event.clientX, y: event.clientY };
            if (rightDragHeldRef.current) {
                if (typeof event.buttons === 'number' && (event.buttons & 2) === 0) {
                    rightDragHeldRef.current = false;
                    if (activeSessionRef.current?.trigger === 'right_drag') {
                        closeLoupe();
                    }
                    return;
                }
                const session = activeSessionRef.current;
                if (session && session.trigger === 'right_drag') {
                    session.pointerX = event.clientX;
                    session.pointerY = event.clientY;
                    schedulePaint();
                } else {
                    activateOrUpdateAt('right_drag', event.clientX, event.clientY);
                }
                return;
            }
            if (hotkeyHeldRef.current) {
                const session = activeSessionRef.current;
                if (session && session.trigger === 'hotkey') {
                    session.pointerX = event.clientX;
                    session.pointerY = event.clientY;
                    schedulePaint();
                } else {
                    activateOrUpdateAt('hotkey', event.clientX, event.clientY);
                }
            }
        };

        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape' && activeSessionRef.current) {
                event.preventDefault();
                event.stopPropagation();
                closeAllAndResetGestureState();
                return;
            }
            if (!capabilitiesRef.current.hotkey) return;
            if (event.ctrlKey || event.metaKey || event.altKey) return;
            if (!matchesFreeLoupeKey(event, settingsRef.current.freeLoupeKey)) return;
            if (
                isEditableKeyboardTarget(event.target) ||
                isEditableKeyboardTarget(typeof document !== 'undefined' ? document.activeElement : null)
            ) {
                return;
            }
            if (overlayVisibleRef.current || hasBlockingModal() || isBubbleMagnifierOpen() || isVisualViewportZoomed()) {
                return;
            }
            event.preventDefault();
            event.stopPropagation();
            if (event.repeat && hotkeyHeldRef.current) return;
            hotkeyHeldRef.current = true;
            const pt = lastPointerRef.current;
            if (pt) {
                activateOrUpdateAt('hotkey', pt.x, pt.y);
            }
        };

        const handleKeyUp = (event: KeyboardEvent) => {
            if (!hotkeyHeldRef.current) return;
            if (!matchesFreeLoupeKey(event, settingsRef.current.freeLoupeKey)) return;
            hotkeyHeldRef.current = false;
            if (activeSessionRef.current?.trigger === 'hotkey') {
                closeLoupe();
            }
        };

        const handleMouseDown = (event: MouseEvent) => {
            if (!capabilitiesRef.current.rightDrag) return;
            if (event.button !== 2) return;
            // Shift+Right-Click rescue hatch: let browser native context menu open untouched.
            if (event.shiftKey) return;
            if (overlayVisibleRef.current || hasBlockingModal() || isVisualViewportZoomed()) return;
            lastPointerRef.current = { x: event.clientX, y: event.clientY };
            const opened = activateOrUpdateAt('right_drag', event.clientX, event.clientY);
            if (!opened) return;
            rightDragHeldRef.current = true;
            suppressContextMenuUntilRef.current = Date.now() + 800;
            event.preventDefault();
        };

        const handleMouseUp = (event: MouseEvent) => {
            if (!rightDragHeldRef.current) return;
            if (event.button !== 2 && (event.buttons & 2) !== 0) return;
            rightDragHeldRef.current = false;
            suppressContextMenuUntilRef.current = Date.now() + 350;
            suppressBubbleClickFor(300);
            if (activeSessionRef.current?.trigger === 'right_drag') {
                closeLoupe();
            }
        };

        const handleContextMenu = (event: MouseEvent) => {
            if (shouldAllowNativeContextMenu(event, capabilitiesRef.current)) return;
            if (overlayVisibleRef.current || hasBlockingModal()) return;
            if (
                rightDragHeldRef.current ||
                Date.now() < suppressContextMenuUntilRef.current ||
                findFreeLoupePageImageAt(event.clientX, event.clientY) !== null
            ) {
                event.preventDefault();
                event.stopPropagation();
            }
        };

        const handleBlurOrHide = () => {
            if (document.visibilityState === 'hidden' || !document.hasFocus()) {
                closeAllAndResetGestureState();
            }
        };

        window.addEventListener('pointermove', handlePointerMove, { passive: true });
        window.addEventListener('mousemove', handleMouseMoveFallback, { passive: true });
        document.addEventListener('keydown', handleKeyDown, true);
        window.addEventListener('keyup', handleKeyUp, true);
        window.addEventListener('blur', closeAllAndResetGestureState);
        document.addEventListener('visibilitychange', handleBlurOrHide);
        if (capabilities.rightDrag) {
            window.addEventListener('mousedown', handleMouseDown, true);
            window.addEventListener('mouseup', handleMouseUp, true);
            document.addEventListener('contextmenu', handleContextMenu, true);
        }
        return () => {
            window.removeEventListener('pointermove', handlePointerMove);
            window.removeEventListener('mousemove', handleMouseMoveFallback);
            document.removeEventListener('keydown', handleKeyDown, true);
            window.removeEventListener('keyup', handleKeyUp, true);
            window.removeEventListener('blur', closeAllAndResetGestureState);
            document.removeEventListener('visibilitychange', handleBlurOrHide);
            if (capabilities.rightDrag) {
                window.removeEventListener('mousedown', handleMouseDown, true);
                window.removeEventListener('mouseup', handleMouseUp, true);
                document.removeEventListener('contextmenu', handleContextMenu, true);
            }
        };
    }, [
        activateOrUpdateAt,
        capabilities.hotkey,
        capabilities.rightDrag,
        closeAllAndResetGestureState,
        closeLoupe,
        schedulePaint,
    ]);

    // Mobile touch interaction: single-finger long-press (~350ms) + drag, two-finger immediate cancel.
    useEffect(() => {
        const element = scrollElementRef.current;
        if (!element || !capabilities.touchLongPress) return () => {};

        const handleTouchStart = (event: TouchEvent) => {
            if (event.touches.length >= 2) {
                // Two fingers landed -> immediately cancel loupe & yield 100% to native pinch-zoom.
                clearTouchPending();
                if (activeSessionRef.current?.trigger === 'touch') {
                    closeLoupe();
                }
                return;
            }
            clearTouchPending();
            if (event.touches.length !== 1) return;
            if (overlayVisibleRef.current || hasBlockingModal() || isVisualViewportZoomed()) return;
            const touch = event.touches[0];
            if (!touch) return;
            const hit = resolveLoupeTargetAt(touch.clientX, touch.clientY, null, false);
            if (!hit) return;

            const pending: PendingTouchLongPress = {
                identifier: touch.identifier,
                startX: touch.clientX,
                startY: touch.clientY,
                curX: touch.clientX,
                curY: touch.clientY,
                timer: setTimeout(() => {
                    if (touchPendingRef.current !== pending) return;
                    touchPendingRef.current = null;
                    if (overlayVisibleRef.current || hasBlockingModal() || isVisualViewportZoomed()) return;
                    const opened = activateOrUpdateAt('touch', pending.curX, pending.curY);
                    if (opened) {
                        touchLoupeIdRef.current = pending.identifier;
                        suppressBubbleClickFor(900);
                        suppressBubbleSwipeFor(1200);
                    }
                }, FREE_LOUPE_LONG_PRESS_MS),
            };
            touchPendingRef.current = pending;
        };

        const handleTouchMove = (event: TouchEvent) => {
            if (shouldCancelActiveTouchLoupe(event.touches.length)) {
                clearTouchPending();
                if (activeSessionRef.current?.trigger === 'touch') {
                    closeLoupe();
                }
                return;
            }

            const session = activeSessionRef.current;
            if (session && session.trigger === 'touch') {
                const activeTouch = Array.from(event.touches).find(
                    (item) => item.identifier === touchLoupeIdRef.current,
                );
                if (!activeTouch) {
                    closeLoupe();
                    return;
                }
                if (event.cancelable) {
                    event.preventDefault();
                }
                suppressBubbleClickFor(900);
                suppressBubbleSwipeFor(1200);
                session.pointerX = activeTouch.clientX;
                session.pointerY = activeTouch.clientY;
                schedulePaint();
                return;
            }

            const pending = touchPendingRef.current;
            if (!pending) return;
            const tracked = Array.from(event.touches).find((item) => item.identifier === pending.identifier);
            if (!tracked) {
                clearTouchPending();
                return;
            }
            pending.curX = tracked.clientX;
            pending.curY = tracked.clientY;
            if (
                shouldCancelTouchLongPress(
                    pending.startX,
                    pending.startY,
                    tracked.clientX,
                    tracked.clientY,
                    event.touches.length,
                )
            ) {
                clearTouchPending();
            }
        };

        const handleTouchEnd = (event: TouchEvent) => {
            const pending = touchPendingRef.current;
            if (pending) {
                const stillHeld = Array.from(event.touches).some(
                    (item) => item.identifier === pending.identifier,
                );
                if (!stillHeld) {
                    clearTouchPending();
                }
            }
            const session = activeSessionRef.current;
            if (session && session.trigger === 'touch') {
                const stillHeld = Array.from(event.touches).some(
                    (item) => item.identifier === touchLoupeIdRef.current,
                );
                if (!stillHeld || event.touches.length !== 1) {
                    suppressBubbleClickFor(800);
                    suppressBubbleSwipeFor(900);
                    closeLoupe();
                }
            }
        };

        const handleTouchCancel = () => {
            clearTouchPending();
            if (activeSessionRef.current?.trigger === 'touch') {
                closeLoupe();
            }
        };

        element.addEventListener('touchstart', handleTouchStart, { passive: true });
        element.addEventListener('touchmove', handleTouchMove, { passive: false });
        element.addEventListener('touchend', handleTouchEnd, { passive: true });
        element.addEventListener('touchcancel', handleTouchCancel, { passive: true });
        return () => {
            clearTouchPending();
            element.removeEventListener('touchstart', handleTouchStart);
            element.removeEventListener('touchmove', handleTouchMove);
            element.removeEventListener('touchend', handleTouchEnd);
            element.removeEventListener('touchcancel', handleTouchCancel);
        };
    }, [
        activateOrUpdateAt,
        capabilities.touchLongPress,
        clearTouchPending,
        closeLoupe,
        schedulePaint,
        scrollElementRef,
    ]);

    // Active-only wheel zoom (1.5x ~ 4.0x, step 0.25x) and viewport zoom/scroll safety.
    useEffect(() => {
        if (!activeTrigger) return () => {};

        const handleWheel = (event: WheelEvent) => {
            if (!activeSessionRef.current) return;
            event.preventDefault();
            event.stopPropagation();
            const nextZoom = stepFreeLoupeZoom(liveZoomRef.current, event.deltaY);
            if (Math.abs(nextZoom - liveZoomRef.current) > 1e-4) {
                liveZoomRef.current = nextZoom;
                schedulePaint();
                scheduleZoomCommit(nextZoom);
            }
        };

        const handleViewportChange = () => {
            if (isVisualViewportZoomed()) {
                closeAllAndResetGestureState();
                return;
            }
            schedulePaint();
        };

        const scrollEl = scrollElementRef.current;
        window.addEventListener('wheel', handleWheel, { passive: false, capture: true });
        window.addEventListener('resize', handleViewportChange);
        window.visualViewport?.addEventListener('resize', handleViewportChange);
        window.visualViewport?.addEventListener('scroll', handleViewportChange);
        scrollEl?.addEventListener('scroll', handleViewportChange, { passive: true });
        return () => {
            window.removeEventListener('wheel', handleWheel, true);
            window.removeEventListener('resize', handleViewportChange);
            window.visualViewport?.removeEventListener('resize', handleViewportChange);
            window.visualViewport?.removeEventListener('scroll', handleViewportChange);
            scrollEl?.removeEventListener('scroll', handleViewportChange);
        };
    }, [activeTrigger, closeAllAndResetGestureState, schedulePaint, scheduleZoomCommit, scrollElementRef]);

    if (!activeTrigger || typeof document === 'undefined') {
        return null;
    }

    const rgbaFilter = customFilter.value.rgba;
    const isDark = theme.palette.mode === 'dark';
    const borderColor = isDark ? 'rgba(255, 255, 255, 0.28)' : 'rgba(15, 23, 42, 0.24)';
    const badgeBg = isDark ? 'rgba(15, 23, 42, 0.78)' : 'rgba(255, 255, 255, 0.86)';
    const badgeColor = isDark ? '#f8fafc' : '#0f172a';
    const zIndex = theme.zIndex.modal + 2;

    const overlay = (
        <Box
            ref={frameRef}
            data-reader-free-loupe="true"
            data-reader-free-loupe-trigger={activeTrigger}
            data-reader-free-loupe-mode={settings.magnifierMode}
            data-reader-free-loupe-zoom={String(clampFreeLoupeZoom(liveZoomRef.current))}
            aria-hidden="true"
            sx={{
                position: 'fixed',
                left: 0,
                top: 0,
                zIndex,
                pointerEvents: 'none',
                borderRadius: '14px',
                overflow: 'hidden',
                border: `1.5px solid ${borderColor}`,
                bgcolor: 'background.default',
                boxShadow: prefersReducedMotion
                    ? 'none'
                    : isDark
                      ? '0 14px 34px rgba(0, 0, 0, 0.58), 0 0 0 1px rgba(0, 0, 0, 0.45)'
                      : '0 14px 32px rgba(15, 23, 42, 0.28), 0 0 0 1px rgba(255, 255, 255, 0.55)',
                willChange: 'transform',
                isolation: 'isolate',
                '@media (prefers-reduced-motion: reduce)': {
                    boxShadow: 'none',
                    transition: 'none',
                },
            }}
        >
            <canvas
                ref={canvasRef}
                data-reader-free-loupe-canvas="true"
                style={{
                    display: 'block',
                    width: '100%',
                    height: '100%',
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
            <Typography
                ref={badgeRef}
                component="span"
                data-reader-free-loupe-badge="true"
                sx={{
                    position: 'absolute',
                    top: 8,
                    right: 8,
                    px: 0.9,
                    py: 0.2,
                    borderRadius: '999px',
                    fontSize: '0.72rem',
                    fontWeight: 600,
                    lineHeight: 1.4,
                    letterSpacing: '0.01em',
                    color: badgeColor,
                    bgcolor: badgeBg,
                    border: `1px solid ${borderColor}`,
                    fontVariantNumeric: 'tabular-nums',
                    pointerEvents: 'none',
                }}
            >
                {formatFreeLoupeZoom(liveZoomRef.current)}
            </Typography>
        </Box>
    );

    return createPortal(overlay, document.body);
};
