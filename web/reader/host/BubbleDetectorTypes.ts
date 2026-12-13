/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/**
 * Pure types and validation for the optional speech-bubble magnifier.
 *
 * This module is intentionally free of DOM/React imports and TypeScript
 * enums so Node's type-stripping test runner can execute the shared
 * detector/geometry code directly.
 */

export type BubbleMagnifierZoom = 'auto' | '1.5' | '2' | '2.5' | '3';
export type BubbleDisplayStyle = 'natural_sticker' | 'classic_card';
export type BubbleKind = 'white' | 'dark' | 'local';
export type BubbleReadingDirection = 'ltr' | 'rtl';

export interface BubbleRect {
    x: number;
    y: number;
    w: number;
    h: number;
}

export interface BubbleMagnifierSettings {
    /** Default off: no listeners, no detection, no visual changes. */
    enabled: boolean;
    /** Optional very thin outlines on the current page/spread. Default off. */
    showOutlines: boolean;
    /** Magnification preference; the popup may clamp it down to fit the viewport. */
    zoom: BubbleMagnifierZoom;
    /** Display style: natural irregular cutout sticker (default) or classic card. */
    displayStyle: BubbleDisplayStyle;
    /** Desktop fine-pointer hover-to-zoom toggle. Default off. */
    hoverToZoom: boolean;
}

export interface BubbleCandidate {
    rect: BubbleRect;
    kind: BubbleKind;
    score: number;
    textDensity: number;
    /** Optional band original offset for diagnostics. */
    bandIndex?: number;
}

export interface BubbleDetectorInput {
    width: number;
    height: number;
    rgba: Uint8ClampedArray | Uint8Array;
}

export interface BubbleDetectorOptions {
    scoreThreshold?: number;
    allowSilent?: boolean;
    readingDirection?: BubbleReadingDirection;
    maxCandidates?: number;
    minDim?: number;
    referencePageArea?: number;
    physicalEdgeMask?: number;
}

export interface BubbleDetectorResult {
    bubbles: BubbleCandidate[];
    width: number;
    height: number;
}

/**
 * Pluggable detector contract.
 *
 * Providers register from host code (or tests) without touching the worker
 * pipeline. Interfaces instead of enums keep this file compatible with Node's
 * type-stripping test runner.
 */
export interface BubbleDetector {
    readonly id: string;
    readonly version: string;
    detect(
        input: BubbleDetectorInput,
        options?: BubbleDetectorOptions,
    ): Promise<BubbleCandidate[]> | BubbleCandidate[];
}

export interface BubbleDetectorProvider {
    readonly id: string;
    getDetector(): BubbleDetector | null;
}

export const BUBBLE_DETECTOR_VERSION = 'classic-cv-1';
export const BUBBLE_DETECTOR_WORKER_NAME = 'BubbleDetectorWorker';

export const BUBBLE_MAGNIFIER_ZOOM_VALUES: readonly BubbleMagnifierZoom[] = Object.freeze([
    'auto',
    '1.5',
    '2',
    '2.5',
    '3',
]);

export const BUBBLE_DISPLAY_STYLE_VALUES: readonly BubbleDisplayStyle[] = Object.freeze([
    'natural_sticker',
    'classic_card',
]);

export const DEFAULT_BUBBLE_SETTINGS: BubbleMagnifierSettings = Object.freeze({
    enabled: false,
    showOutlines: false,
    zoom: 'auto' as BubbleMagnifierZoom,
    displayStyle: 'natural_sticker' as BubbleDisplayStyle,
    hoverToZoom: false,
});

function asRecord(value: unknown): Record<string, unknown> {
    return value && typeof value === 'object' ? (value as Record<string, unknown>) : {};
}

export function sanitizeBubbleSettings(value: unknown): BubbleMagnifierSettings {
    const record = asRecord(value);
    const zoom = record.zoom;
    const displayStyle = record.displayStyle;
    return {
        enabled: record.enabled === true,
        showOutlines: record.showOutlines === true,
        zoom:
            typeof zoom === 'string' && (BUBBLE_MAGNIFIER_ZOOM_VALUES as readonly string[]).includes(zoom)
                ? (zoom as BubbleMagnifierZoom)
                : DEFAULT_BUBBLE_SETTINGS.zoom,
        displayStyle:
            typeof displayStyle === 'string' &&
            (BUBBLE_DISPLAY_STYLE_VALUES as readonly string[]).includes(displayStyle)
                ? (displayStyle as BubbleDisplayStyle)
                : DEFAULT_BUBBLE_SETTINGS.displayStyle,
        hoverToZoom: record.hoverToZoom === true,
    };
}

export function bubbleSettingsSignature(settings: BubbleMagnifierSettings): string {
    return `${settings.enabled ? 1 : 0}:${settings.showOutlines ? 1 : 0}:${settings.zoom}:${settings.displayStyle}:${settings.hoverToZoom ? 1 : 0}`;
}

export function isBubbleRect(value: unknown): value is BubbleRect {
    const rect = asRecord(value);
    return (
        typeof rect.x === 'number' &&
        typeof rect.y === 'number' &&
        typeof rect.w === 'number' &&
        typeof rect.h === 'number' &&
        Number.isFinite(rect.x) &&
        Number.isFinite(rect.y) &&
        Number.isFinite(rect.w) &&
        Number.isFinite(rect.h) &&
        rect.w > 0 &&
        rect.h > 0
    );
}
