/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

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
    cancelBubbleDetection,
    detectClickCandidateSync,
    detectForImage,
    detectLocalForImage,
    getBubbleDetectorSourceToken,
    getBubbleReadingDirection,
} from '@/host/BubbleDetectionService.ts';
import {
    choosePopupPlacement,
    clientToNatural,
    computeCropRect,
    computePopupScale,
    findBubbleAt,
    moveBubbleSelection,
    naturalRectToClient,
} from '@/host/BubbleGeometry.ts';
import {
    registerBubbleClickHandler,
    registerBubbleController,
    suppressBubbleClickFor,
    suppressBubbleSwipeFor,
} from '@/host/BubbleInteraction.ts';
import {
    sanitizeBubbleSettings,
    type BubbleCandidate,
} from '@/host/BubbleDetectorTypes.ts';
import { measureSafeAreaInsets } from '@/host/ReaderImageFilterService.ts';

export interface OpenPopup {
    img: HTMLImageElement;
    bubbles: BubbleCandidate[];
    index: number;
    token: string;
    point: { x: number; y: number };
    localOnly: boolean;
}

interface ScreenRect {
    x: number;
    y: number;
    w: number;
    h: number;
}

interface OutlineEntry extends ScreenRect {
    key: string;
    kind: BubbleCandidate['kind'];
}

function findPageImageAt(clientX: number, clientY: number): HTMLImageElement | null {
    if (typeof document === 'undefined') return null;
    const candidates =
        typeof document.elementsFromPoint === 'function'
            ? document.elementsFromPoint(clientX, clientY)
            : [document.elementFromPoint(clientX, clientY)];
    for (const candidate of candidates) {
        if (!candidate) continue;
        if (candidate instanceof HTMLImageElement && candidate.dataset.readerPageImage === 'true') {
            return candidate;
        }
        const closest = candidate instanceof Element ? candidate.closest('img[data-reader-page-image="true"]') : null;
        if (closest instanceof HTMLImageElement) return closest;
    }
    return null;
}

function nearestPageImageFromTarget(target: EventTarget | null): HTMLImageElement | null {
    if (!(target instanceof Element)) return null;
    const image = target.closest('img[data-reader-page-image="true"]');
    return image instanceof HTMLImageElement ? image : null;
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
    return { ...current, bubbles: fullBubbles, index: index >= 0 ? index : current.index, localOnly: false };
}

export const ReaderBubbleMagnifier = ({
    scrollElementRef,
}: {
    scrollElementRef: React.MutableRefObject<HTMLDivElement | null>;
}) => {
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
    const settings = sanitizeBubbleSettings(bubbleMagnifier.value);
    // Keep the popup clear of the viewport edge, the desktop nav bar and any
    // device safe-area insets. measureSafeAreaInsets aggregates left+right and
    // top+bottom, so each enabled side receives the aggregate.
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
    const popupRef = useRef<OpenPopup | null>(null);
    const settingsRef = useRef(settings);
    const directionRef = useRef(readingDirection.value);
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const cardRef = useRef<HTMLDivElement | null>(null);
    const openRef = useRef(false);
    const overlayVisibleRef = useRef(isOverlayVisible);

    popupRef.current = popup;
    settingsRef.current = settings;
    directionRef.current = readingDirection.value;
    openRef.current = !!popup;
    overlayVisibleRef.current = isOverlayVisible;

    const close = useCallback(() => {
        setPopup(null);
        setHovered(null);
    }, []);

    const bumpLayout = useCallback(() => setLayoutTick((tick) => tick + 1), []);

    const setBubbleIndex = useCallback((index: number) => {
        setPopup((current) => {
            if (!current || index < 0 || index >= current.bubbles.length) return current;
            if (index === current.index) return current;
            return { ...current, index };
        });
    }, []);

    const refineWithFullPage = useCallback((initial: OpenPopup) => {
        detectForImage(initial.img, {
            priority: 'high',
            readingDirection: getBubbleReadingDirection(directionRef.current),
        })
            .then((bubbles) => {
                if (bubbles.length === 0) return;
                setPopup((current) => resolveRefinedPopupState(current, initial, bubbles, 24));
            })
            .catch(() => {});
    }, []);

    const openFromClick = useCallback(
        (event: MouseEvent): boolean => {
            if (!settingsRef.current.enabled || openRef.current || overlayVisibleRef.current) return false;
            if (hasBlockingModal()) return false;
            if (typeof window !== 'undefined' && window.visualViewport && window.visualViewport.scale > 1.01) {
                return false;
            }
            const img = findPageImageAt(event.clientX, event.clientY);
            if (!img) return false;
            const point = clientToNatural(img, event.clientX, event.clientY);
            if (!point) return false;
            const candidate = detectClickCandidateSync(
                img,
                event.clientX,
                event.clientY,
                getBubbleReadingDirection(directionRef.current),
            );
            if (!candidate) return false;
            const next: OpenPopup = {
                img,
                bubbles: candidate.bubbles,
                index: candidate.index,
                token: getBubbleDetectorSourceToken(img),
                point,
                localOnly: false,
            };
            setPopup(next);
            refineWithFullPage(next);
            return true;
        },
        [refineWithFullPage],
    );

    const openLocalAt = useCallback(async (clientX: number, clientY: number) => {
        if (!settingsRef.current.enabled || overlayVisibleRef.current) return;
        if (hasBlockingModal()) return;
        if (typeof window !== 'undefined' && window.visualViewport && window.visualViewport.scale > 1.01) {
            return;
        }
        const img = findPageImageAt(clientX, clientY);
        if (!img) return;
        const point = clientToNatural(img, clientX, clientY);
        if (!point) return;
        const bubble = await detectLocalForImage(img, clientX, clientY, {
            priority: 'high',
            readingDirection: getBubbleReadingDirection(directionRef.current),
        });
        if (!bubble) return;
        setPopup({
            img,
            bubbles: [bubble],
            index: 0,
            token: getBubbleDetectorSourceToken(img),
            point,
            localOnly: true,
        });
    }, []);

    const toggleAtViewportCenter = useCallback(() => {
        if (openRef.current) {
            close();
            return;
        }
        if (!settingsRef.current.enabled) return;
        const x = window.innerWidth / 2;
        const y = window.innerHeight / 2;
        void openLocalAt(x, y);
    }, [close, openLocalAt]);

    useDisableAllHotkeysWhileMounted(!!popup);

    useEffect(() => {
        if (!settings.enabled) {
            close();
            setOutlines([]);
            setHovered(null);
            cancelBubbleDetection();
        }
    }, [close, settings.enabled]);

    useEffect(() => () => cancelBubbleDetection(), []);

    // Any navigation, layout or filter change invalidates the crop, so close
    // instead of showing a stale bubble from the previous page.
    useEffect(() => {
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

    // Long press / right click open a local high-resolution seed.
    useEffect(() => {
        const element = scrollElementRef.current;
        if (!element || !settings.enabled) return () => {};

        let timer: ReturnType<typeof setTimeout> | undefined;
        let start: { identifier: number; x: number; y: number } | null = null;
        let fired = false;

        const clear = () => {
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
            timer = setTimeout(() => {
                if (!start) return;
                fired = true;
                suppressBubbleClickFor(800);
                suppressBubbleSwipeFor(900);
                void openLocalAt(start.x, start.y);
            }, 520);
        };
        const handleTouchMove = (event: TouchEvent) => {
            if (!start) return;
            const touch = Array.from(event.touches).find((item) => item.identifier === start?.identifier);
            if (!touch) {
                clear();
                return;
            }
            if (Math.hypot(touch.clientX - start.x, touch.clientY - start.y) > 10) clear();
        };
        const handleTouchEnd = () => {
            const wasFired = fired;
            clear();
            if (wasFired) {
                suppressBubbleClickFor(800);
            }
        };
        const handleContextMenu = (event: MouseEvent) => {
            if (!settingsRef.current.enabled) return;
            const img = nearestPageImageFromTarget(event.target);
            if (!img) return;
            event.preventDefault();
            event.stopPropagation();
            suppressBubbleClickFor(800);
            void openLocalAt(event.clientX, event.clientY);
        };

        element.addEventListener('touchstart', handleTouchStart, { passive: true });
        element.addEventListener('touchmove', handleTouchMove, { passive: true });
        element.addEventListener('touchend', handleTouchEnd, { passive: true });
        element.addEventListener('touchcancel', clear, { passive: true });
        element.addEventListener('contextmenu', handleContextMenu);
        return () => {
            clear();
            element.removeEventListener('touchstart', handleTouchStart, false);
            element.removeEventListener('touchmove', handleTouchMove, false);
            element.removeEventListener('touchend', handleTouchEnd, false);
            element.removeEventListener('touchcancel', clear, false);
            element.removeEventListener('contextmenu', handleContextMenu, false);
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
            element.removeEventListener('scroll', schedule, false);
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
            element?.removeEventListener('scroll', handleScroll, false);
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

    // Desktop hover hint uses only already-detected bubbles.
    useEffect(() => {
        const element = scrollElementRef.current;
        if (!element || !settings.enabled || settings.showOutlines) {
            setHovered(null);
            return () => {};
        }
        if (typeof window === 'undefined' || !window.matchMedia('(hover: hover) and (pointer: fine)').matches) {
            return () => {};
        }
        let timer: ReturnType<typeof setTimeout> | undefined;
        const handleMove = (event: PointerEvent) => {
            if (openRef.current) return;
            const img = nearestPageImageFromTarget(event.target);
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
            element.removeEventListener('pointermove', handleMove, false);
            element.removeEventListener('pointerleave', handleLeave, false);
        };
    }, [scrollElementRef, settings.enabled, settings.showOutlines]);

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
            // All hotkey scopes are disabled while the popup is mounted, so the
            // magnifier binding must close it from here.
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
            setBubbleIndex(moveBubbleSelection(popup.index, delta, popup.bubbles.length));
        };
        document.addEventListener('keydown', handleKey, true);
        return () => document.removeEventListener('keydown', handleKey, true);
    }, [close, hotkeys, popup, setBubbleIndex]);

    useEffect(() => {
        if (!popup) return;
        const frame = requestAnimationFrame(() => cardRef.current?.focus());
        return () => cancelAnimationFrame(frame);
    }, [popup]);

    const bubble = popup?.bubbles[popup.index];
    const sourceRect = useMemo<ScreenRect | null>(
        () => (popup && bubble ? naturalRectToClient(popup.img, bubble.rect) : null),
        // Scrolling changes the client rect while the natural bubble is
        // unchanged; layoutTick deliberately forces a fresh measurement.
        [popup, bubble, layoutTick],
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
        // Scrolling and pinch zoom both change the visual viewport; layoutTick
        // is bumped by the same listeners that keep the popup aligned.
    }, [layoutTick]);
    const scaleResult = useMemo(() => {
        if (!crop) return null;
        return computePopupScale({
            cropWidth: crop.w,
            cropHeight: crop.h,
            contentScale: sourceRect ? sourceRect.w / Math.max(1, bubble?.rect.w ?? 0) : 1,
            viewportWidth: viewport.width,
            viewportHeight: viewport.height,
            insets,
            margin: 8,
            reservedLeft,
            zoom: settings.zoom,
            padding: 12,
            minCardWidth: 176,
            footerHeight: 40,
            devicePixelRatio: window.devicePixelRatio || 1,
        });
    }, [bubble?.rect.w, crop, insets, reservedLeft, settings.zoom, sourceRect, viewport]);
    const placement = useMemo(() => {
        if (!sourceRect || !scaleResult) return null;
        // `position: fixed` is relative to the layout viewport, while inset and
        // visualViewport sizes describe the visible area. Place in visual
        // coordinates, then translate back by the visual offset.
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
    }, [insets, reservedLeft, scaleResult, sourceRect, viewport]);

    // Draw the crop from the already-displayed page pixels. No fetch, no
    // ObjectURL, no archive access: the <img> is the single source of truth.
    useEffect(() => {
        const canvas = canvasRef.current;
        if (!canvas || !popup || !bubble || !crop || !scaleResult) return;
        canvas.width = scaleResult.canvasWidth;
        canvas.height = scaleResult.canvasHeight;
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
    }, [bubble, crop, popup, scaleResult, theme.palette.background.default]);

    // Recompute client rects after scrolling (the natural bubble is stable).
    useEffect(() => {
        if (!popup) return () => {};
        const element = scrollElementRef.current;
        const schedule = () => bumpLayout();
        element?.addEventListener('scroll', schedule, { passive: true });
        window.addEventListener('resize', schedule);
        return () => {
            element?.removeEventListener('scroll', schedule, false);
            window.removeEventListener('resize', schedule);
        };
    }, [bumpLayout, popup, scrollElementRef]);

    const handleBackdropClick = (event: React.MouseEvent<HTMLDivElement>) => {
        if (!popup) return;
        const point = clientToNatural(popup.img, event.clientX, event.clientY);
        if (point) {
            const hit = findBubbleAt(popup.bubbles, point.x, point.y, 24);
            if (hit && hit !== bubble) {
                setBubbleIndex(popup.bubbles.indexOf(hit));
                return;
            }
            if (hit === bubble) {
                close();
                return;
            }
        }
        // Double-page / continuous mode: the click may land on a sibling page.
        if (typeof document !== 'undefined') {
            const images = Array.from(
                document.querySelectorAll<HTMLImageElement>('img[data-reader-page-image="true"]'),
            );
            for (const img of images) {
                if (img === popup.img || !isVisibleImage(img)) continue;
                const siblingPoint = clientToNatural(img, event.clientX, event.clientY);
                if (!siblingPoint) continue;
                const candidate = detectClickCandidateSync(
                    img,
                    event.clientX,
                    event.clientY,
                    getBubbleReadingDirection(directionRef.current),
                );
                if (!candidate) continue;
                const hit = findBubbleAt(candidate.bubbles, siblingPoint.x, siblingPoint.y, 24);
                if (!hit) continue;
                const index = candidate.bubbles.indexOf(hit);
                const next: OpenPopup = {
                    img,
                    bubbles: candidate.bubbles,
                    index: index >= 0 ? index : candidate.index,
                    token: getBubbleDetectorSourceToken(img),
                    point: siblingPoint,
                    localOnly: false,
                };
                setPopup(next);
                refineWithFullPage(next);
                return;
            }
        }
        close();
    };

    const rgbaFilter = customFilter.value.rgba;
    const showPopup = popup && bubble && crop && scaleResult && placement && sourceRect;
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
            {settings.enabled && !settings.showOutlines && hovered && !popup && (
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
            {showPopup && (
                <Box
                    data-reader-bubble-backdrop="true"
                    onClick={handleBackdropClick}
                    sx={{
                        position: 'fixed',
                        inset: 0,
                        zIndex,
                        background: 'rgba(0, 0, 0, 0.32)',
                        '@media (prefers-reduced-motion: no-preference)': {
                            animation: 'reader-bubble-fade 120ms ease-out',
                        },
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
                            border: '2px solid',
                            borderColor: 'primary.main',
                            borderRadius: '12px',
                            pointerEvents: 'none',
                            boxSizing: 'border-box',
                        }}
                    />
                    <Box
                        ref={cardRef}
                        data-reader-bubble-popup="true"
                        role="dialog"
                        aria-modal="true"
                        aria-label="气泡放大"
                        tabIndex={-1}
                        onClick={(event) => event.stopPropagation()}
                        sx={{
                            position: 'fixed',
                            left: placement.x,
                            top: placement.y,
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
                                ref={canvasRef}
                                aria-label="放大的气泡"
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
                                    aria-label="上一个气泡"
                                    disabled={popup.localOnly}
                                    onClick={() => setBubbleIndex(moveBubbleSelection(popup.index, -1, popup.bubbles.length))}
                                >
                                    <ChevronLeftIcon />
                                </IconButton>
                                <Typography variant="caption" aria-live="polite" sx={{ whiteSpace: 'nowrap' }}>
                                    {popup.localOnly ? '局部' : `${popup.index + 1} / ${popup.bubbles.length}`}
                                </Typography>
                                <IconButton
                                    size="small"
                                    aria-label="下一个气泡"
                                    disabled={popup.localOnly}
                                    onClick={() => setBubbleIndex(moveBubbleSelection(popup.index, 1, popup.bubbles.length))}
                                >
                                    <ChevronRightIcon />
                                </IconButton>
                            </Stack>
                            <IconButton size="small" aria-label="关闭气泡放大" onClick={close}>
                                <CloseIcon />
                            </IconButton>
                        </Stack>
                    </Box>
                </Box>
            )}
        </>
    );

    if (typeof document === 'undefined') return null;
    return createPortal(overlay, document.body);
};
