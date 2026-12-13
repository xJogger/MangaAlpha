/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type {
    BubbleCandidate,
    BubbleDetectorInput,
    BubbleDetectorOptions,
    BubbleReadingDirection,
    BubbleRect,
} from './BubbleDetectorTypes.ts';

/**
 * Classic, dependency-free speech-bubble detector.
 *
 * The pipeline is deliberately plain-array based so the exact same code runs
 * in a Web Worker (transferred RGBA buffer), on the main thread as a fallback,
 * and under Node's type-stripping test runner.
 */

interface Component {
    id: number;
    area: number;
    x: number;
    y: number;
    w: number;
    h: number;
    borderTouch: boolean;
    /** 4-bit edge touch mask: 1=left (x===0), 2=right (x===w-1), 4=top (y===0), 8=bottom (y===h-1). */
    borderMask: number;
}

interface LabelResult {
    labels: Int32Array;
    components: Component[];
}

interface StrokeBox {
    x: number;
    y: number;
    w: number;
    h: number;
    area: number;
}

export interface LocalSeedOptions extends BubbleDetectorOptions {
    /** Working-space scale factor (min(workW/roiW, workH/roiH)), defaults to 1. */
    workScale?: number;
    /** Explicit manual local loupe fallback (true only for user long-press/right-click/hotkey). */
    allowFallback?: boolean;
}

interface TextEvidence {
    count: number;
    rows: number;
    density: number;
    score: number;
    hasCenteredDetachedStroke: boolean;
}

const WHITE_PAPER = 255;
const DARK_FLOOR = 64;
const DARK_FILL_FLOOR = 96;
const BRIGHT_HOLE_FLOOR = 200;

function clamp(value: number, min: number, max: number): number {
    return value < min ? min : value > max ? max : value;
}

function median(values: number[]): number {
    if (values.length === 0) return 0;
    const sorted = [...values].sort((a, b) => a - b);
    return sorted[Math.floor(sorted.length / 2)];
}

function odd(value: number): number {
    return value % 2 === 0 ? value + 1 : value;
}

function rgbaToGray(input: BubbleDetectorInput): Uint8Array {
    const { width, height, rgba } = input;
    const gray = new Uint8Array(width * height);
    for (let i = 0, p = 0; i < gray.length; i += 1, p += 4) {
        const alpha = rgba[p + 3] ?? 255;
        const r = ((rgba[p] ?? WHITE_PAPER) * alpha + WHITE_PAPER * (255 - alpha)) / 255;
        const g = ((rgba[p + 1] ?? WHITE_PAPER) * alpha + WHITE_PAPER * (255 - alpha)) / 255;
        const b = ((rgba[p + 2] ?? WHITE_PAPER) * alpha + WHITE_PAPER * (255 - alpha)) / 255;
        gray[i] = Math.round(0.299 * r + 0.587 * g + 0.114 * b);
    }
    return gray;
}

function contrastStretch(gray: Uint8Array): void {
    const histogram = new Uint32Array(256);
    for (let i = 0; i < gray.length; i += 1) histogram[gray[i]] += 1;
    const total = gray.length;
    const lowTarget = Math.max(1, Math.floor(total * 0.02));
    const highTarget = Math.max(1, Math.floor(total * 0.02));
    let low = 0;
    let high = 255;
    let accum = 0;
    for (let i = 0; i < 256; i += 1) {
        accum += histogram[i];
        if (accum >= lowTarget) {
            low = i;
            break;
        }
    }
    accum = 0;
    for (let i = 255; i >= 0; i -= 1) {
        accum += histogram[i];
        if (accum >= highTarget) {
            high = i;
            break;
        }
    }
    if (high - low < 24) return;
    const scale = 255 / (high - low);
    for (let i = 0; i < gray.length; i += 1) {
        gray[i] = Math.round(clamp((gray[i] - low) * scale, 0, 255));
    }
}

function boxBlur3(source: Uint8Array, width: number, height: number): Uint8Array {
    const target = new Uint8Array(source.length);
    for (let y = 0; y < height; y += 1) {
        const y0 = y > 0 ? y - 1 : y;
        const y1 = y + 1 < height ? y + 1 : y;
        for (let x = 0; x < width; x += 1) {
            const x0 = x > 0 ? x - 1 : x;
            const x1 = x + 1 < width ? x + 1 : x;
            let sum = 0;
            let count = 0;
            for (let yy = y0; yy <= y1; yy += 1) {
                const row = yy * width;
                for (let xx = x0; xx <= x1; xx += 1) {
                    sum += source[row + xx];
                    count += 1;
                }
            }
            target[y * width + x] = Math.round(sum / count);
        }
    }
    return target;
}

function buildInkMasks(gray: Uint8Array, width: number, height: number): {
    ink: Uint8Array;
    dark: Uint8Array;
} {
    const ink = new Uint8Array(gray.length);
    const dark = new Uint8Array(gray.length);
    const stride = width + 1;
    const sum = new Float64Array(stride * (height + 1));
    const sumSq = new Float64Array(stride * (height + 1));

    for (let y = 0; y < height; y += 1) {
        let rowSum = 0;
        let rowSq = 0;
        const srcRow = y * width;
        const current = (y + 1) * stride;
        const previous = y * stride;
        for (let x = 0; x < width; x += 1) {
            const value = gray[srcRow + x];
            rowSum += value;
            rowSq += value * value;
            sum[current + x + 1] = sum[previous + x + 1] + rowSum;
            sumSq[current + x + 1] = sumSq[previous + x + 1] + rowSq;
        }
    }

    const windowSize = clamp(odd(Math.round(0.03 * Math.min(width, height))), 15, 101);
    const radius = Math.floor(windowSize / 2);
    const k = 0.2;
    const minContrast = 4;

    for (let y = 0; y < height; y += 1) {
        const y0 = Math.max(0, y - radius);
        const y1 = Math.min(height - 1, y + radius);
        for (let x = 0; x < width; x += 1) {
            const x0 = Math.max(0, x - radius);
            const x1 = Math.min(width - 1, x + radius);
            const count = (x1 - x0 + 1) * (y1 - y0 + 1);
            const a = y0 * stride + x0;
            const b = y0 * stride + (x1 + 1);
            const c = (y1 + 1) * stride + x0;
            const d = (y1 + 1) * stride + (x1 + 1);
            const mean = (sum[d] - sum[b] - sum[c] + sum[a]) / count;
            const meanSq = (sumSq[d] - sumSq[b] - sumSq[c] + sumSq[a]) / count;
            const std = Math.sqrt(Math.max(0, meanSq - mean * mean));
            const value = gray[y * width + x];
            const threshold = mean * (1 + k * (std / 128 - 1));
            const index = y * width + x;
            if (value < DARK_FLOOR || (value < threshold && std >= minContrast)) {
                ink[index] = 1;
            }
            if (value < DARK_FILL_FLOOR) {
                dark[index] = 1;
            }
        }
    }
    return { ink, dark };
}

function labelComponents(
    mask: Uint8Array,
    width: number,
    height: number,
    eightConnected: boolean,
): LabelResult {
    const labels = new Int32Array(mask.length);
    labels.fill(-1);
    const stack = new Int32Array(mask.length);
    const components: Component[] = [];
    const neighbors = eightConnected
        ? [
              [-1, -1],
              [0, -1],
              [1, -1],
              [-1, 0],
              [1, 0],
              [-1, 1],
              [0, 1],
              [1, 1],
          ]
        : [
              [0, -1],
              [-1, 0],
              [1, 0],
              [0, 1],
          ];

    for (let seed = 0; seed < mask.length; seed += 1) {
        if (mask[seed] === 0 || labels[seed] !== -1) continue;
        const id = components.length;
        let top = 0;
        stack[top++] = seed;
        labels[seed] = id;
        let area = 0;
        let minX = width;
        let minY = height;
        let maxX = 0;
        let maxY = 0;
        let borderMask = 0;
        while (top > 0) {
            const index = stack[--top];
            const x = index % width;
            const y = (index - x) / width;
            area += 1;
            if (x < minX) minX = x;
            if (x > maxX) maxX = x;
            if (y < minY) minY = y;
            if (y > maxY) maxY = y;
            if (x === 0) borderMask |= 1;
            if (x === width - 1) borderMask |= 2;
            if (y === 0) borderMask |= 4;
            if (y === height - 1) borderMask |= 8;
            for (const [dx, dy] of neighbors) {
                const nx = x + dx;
                const ny = y + dy;
                if (nx < 0 || ny < 0 || nx >= width || ny >= height) continue;
                const next = ny * width + nx;
                if (mask[next] === 0 || labels[next] !== -1) continue;
                labels[next] = id;
                stack[top++] = next;
            }
        }
        components.push({
            id,
            area,
            x: minX,
            y: minY,
            w: maxX - minX + 1,
            h: maxY - minY + 1,
            borderTouch: borderMask !== 0,
            borderMask,
        });
    }
    return { labels, components };
}

function dilate(mask: Uint8Array, width: number, height: number): Uint8Array {
    const target = new Uint8Array(mask.length);
    for (let y = 0; y < height; y += 1) {
        for (let x = 0; x < width; x += 1) {
            const index = y * width + x;
            if (mask[index] === 0) continue;
            for (let dy = -1; dy <= 1; dy += 1) {
                const ny = y + dy;
                if (ny < 0 || ny >= height) continue;
                for (let dx = -1; dx <= 1; dx += 1) {
                    const nx = x + dx;
                    if (nx < 0 || nx >= width) continue;
                    target[ny * width + nx] = 1;
                }
            }
        }
    }
    return target;
}

function erode(mask: Uint8Array, width: number, height: number): Uint8Array {
    // Replicate-border clamped separable 3x3 erosion (1:1 with C++17 closeMaskInPlace):
    // preserves 1px borders touching image edges instead of wiping them out with zero-padding.
    const scratch = new Uint8Array(mask.length);
    for (let y = 0; y < height; y += 1) {
        const row = y * width;
        if (width === 1) {
            scratch[row] = mask[row];
        } else {
            scratch[row] = mask[row] & mask[row + 1];
            for (let x = 1; x + 1 < width; x += 1) {
                scratch[row + x] = mask[row + x - 1] & mask[row + x] & mask[row + x + 1];
            }
            scratch[row + width - 1] = mask[row + width - 2] & mask[row + width - 1];
        }
    }
    const target = new Uint8Array(mask.length);
    for (let y = 0; y < height; y += 1) {
        const r0 = (y > 0 ? y - 1 : 0) * width;
        const r1 = y * width;
        const r2 = (y + 1 < height ? y + 1 : height - 1) * width;
        const dRow = y * width;
        for (let x = 0; x < width; x += 1) {
            target[dRow + x] = scratch[r0 + x] & scratch[r1 + x] & scratch[r2 + x];
        }
    }
    return target;
}

function closeMask(mask: Uint8Array, width: number, height: number, iterations: number): Uint8Array {
    let current = mask;
    for (let i = 0; i < iterations; i += 1) {
        current = erode(dilate(current, width, height), width, height);
    }
    return current;
}

function classifyInk(
    inkLabels: LabelResult,
    width: number,
    height: number,
    gray: Uint8Array,
): { barrier: Uint8Array; strokes: StrokeBox[] } {
    const barrier = new Uint8Array(gray.length);
    const strokeLabels = new Uint8Array(inkLabels.components.length);
    const minDim = Math.min(width, height);
    const maxStrokeArea = Math.max(2600, Math.round(0.0012 * width * height));
    const maxStrokeWidth = Math.max(24, Math.round(0.08 * width));
    const maxStrokeHeight = Math.max(20, Math.round(0.07 * minDim));
    const strokes: StrokeBox[] = [];

    for (const component of inkLabels.components) {
        const isStroke =
            component.area >= 4 &&
            component.area <= maxStrokeArea &&
            component.w <= maxStrokeWidth &&
            component.h <= maxStrokeHeight;
        if (isStroke) {
            strokeLabels[component.id] = 1;
            strokes.push({
                x: component.x,
                y: component.y,
                w: component.w,
                h: component.h,
                area: component.area,
            });
        }
    }

    for (let i = 0; i < inkLabels.labels.length; i += 1) {
        const label = inkLabels.labels[i];
        if (label < 0) continue;
        if (strokeLabels[label] === 1) continue;
        barrier[i] = 1;
    }
    return { barrier, strokes };
}

function componentBoundaryClosure(
    labels: Int32Array,
    component: Component,
    barrier: Uint8Array,
    width: number,
    height: number,
): number {
    let boundary = 0;
    let covered = 0;
    const x0 = component.x;
    const x1 = component.x + component.w;
    const y0 = component.y;
    const y1 = component.y + component.h;
    for (let y = y0; y < y1; y += 1) {
        for (let x = x0; x < x1; x += 1) {
            const index = y * width + x;
            if (labels[index] !== component.id) continue;
            let isBoundary = false;
            let isCovered = false;
            for (let dy = -1; dy <= 1; dy += 1) {
                const ny = y + dy;
                for (let dx = -1; dx <= 1; dx += 1) {
                    if (dx === 0 && dy === 0) continue;
                    const nx = x + dx;
                    if (nx < 0 || ny < 0 || nx >= width || ny >= height) continue;
                    const next = ny * width + nx;
                    if (labels[next] !== component.id) {
                        isBoundary = true;
                        if (barrier[next] === 1) isCovered = true;
                    }
                }
            }
            if (isBoundary) {
                boundary += 1;
                if (isCovered) covered += 1;
            }
        }
    }
    if (boundary === 0) return 0;
    return covered / boundary;
}

function interiorStats(
    labels: Int32Array,
    component: Component,
    gray: Uint8Array,
    rawGray: Uint8Array,
    ink: Uint8Array,
    width: number,
    height: number,
): { mean: number; rawMean: number; std: number } {
    let sum = 0;
    let sumSq = 0;
    let rawAllSum = 0;
    let count = 0;
    let paperSum = 0;
    let rawPaperSum = 0;
    let paperCount = 0;
    const x0 = component.x;
    const x1 = component.x + component.w;
    const y0 = component.y;
    const y1 = component.y + component.h;
    for (let y = y0; y < y1; y += 2) {
        for (let x = x0; x < x1; x += 2) {
            const index = y * width + x;
            if (labels[index] !== component.id) continue;
            const value = gray[index];
            sum += value;
            sumSq += value * value;
            rawAllSum += rawGray[index];
            count += 1;
            if (ink[index] === 0) {
                paperSum += value;
                rawPaperSum += rawGray[index];
                paperCount += 1;
            }
        }
    }
    if (count === 0) return { mean: 0, rawMean: 0, std: 255 };
    const allMean = sum / count;
    const mean = paperCount > 0 ? paperSum / paperCount : allMean;
    const rawMean = paperCount > 0 ? rawPaperSum / paperCount : rawAllSum / count;
    return { mean, rawMean, std: Math.sqrt(Math.max(0, sumSq / count - allMean * allMean)) };
}

function isTextSizedStroke(
    stroke: StrokeBox,
    minDim: number,
    maxWidth: number,
    maxHeight: number,
): boolean {
    if (stroke.w < 1 || stroke.h < 2 || stroke.area < 4) return false;
    if (stroke.h > maxHeight || stroke.w > maxWidth) return false;
    const aspect = stroke.w / stroke.h;
    if (aspect < 0.12 || aspect > 6) return false;
    if (stroke.area > Math.max(2600, 0.002 * minDim * minDim)) return false;
    return true;
}

function collectTextEvidence(
    candidate: Component,
    strokes: StrokeBox[],
    labels: Int32Array,
    barrier: Uint8Array,
    gray: Uint8Array,
    width: number,
    height: number,
): TextEvidence {
    const minDim = Math.min(width, height);
    const maxStrokeHeight = Math.max(4, Math.round(0.08 * minDim));
    const maxStrokeWidth = Math.max(8, Math.round(0.22 * minDim));
    const inside: StrokeBox[] = [];
    let textArea = 0;
    let hasCenteredDetachedStroke = false;
    const ccx = candidate.x + candidate.w / 2;
    const ccy = candidate.y + candidate.h / 2;

    for (const stroke of strokes) {
        const cx = stroke.x + stroke.w / 2;
        const cy = stroke.y + stroke.h / 2;
        if (
            stroke.x <= candidate.x + 1 ||
            stroke.x + stroke.w >= candidate.x + candidate.w - 1 ||
            stroke.y <= candidate.y + 1 ||
            stroke.y + stroke.h >= candidate.y + candidate.h - 1
        ) {
            continue;
        }
        if (!isTextSizedStroke(stroke, minDim, maxStrokeWidth, maxStrokeHeight)) continue;
        if (stroke.w > candidate.w * 0.72 && stroke.h > candidate.h * 0.72) continue;
        // Stage-1 (1:1 with C++17 countDetachedTextStrokes): verify the stroke sits inside the
        // candidate cavity and its ink pixels (or entire bbox if faint) never touch the outer barrier.
        const sx0 = Math.max(0, stroke.x);
        const sy0 = Math.max(0, stroke.y);
        const sx1 = Math.min(width, stroke.x + stroke.w);
        const sy1 = Math.min(height, stroke.y + stroke.h);
        if (sx1 <= sx0 || sy1 <= sy0) continue;

        let insideCompPx = 0;
        let totalBoxPx = 0;
        let darkInkPx = 0;
        let attached = false;

        for (let py = sy0; py < sy1 && !attached; py += 1) {
            const rowBase = py * width;
            for (let px = sx0; px < sx1; px += 1) {
                const idx = rowBase + px;
                totalBoxPx += 1;
                if (labels[idx] === candidate.id) insideCompPx += 1;
                if (gray[idx] < 180) {
                    darkInkPx += 1;
                    if (barrier[idx] !== 0) {
                        attached = true;
                        break;
                    }
                    const ny0 = py > 0 ? py - 1 : py;
                    const ny1 = py + 1 < height ? py + 1 : py;
                    const nx0 = px > 0 ? px - 1 : px;
                    const nx1 = px + 1 < width ? px + 1 : px;
                    for (let ny = ny0; ny <= ny1 && !attached; ny += 1) {
                        const nRow = ny * width;
                        for (let nx = nx0; nx <= nx1; nx += 1) {
                            if (barrier[nRow + nx] !== 0) {
                                attached = true;
                                break;
                            }
                        }
                    }
                    if (attached) break;
                }
            }
        }
        if (!attached && darkInkPx === 0) {
            for (let py = sy0; py < sy1 && !attached; py += 1) {
                const ny0 = py > 0 ? py - 1 : py;
                const ny1 = py + 1 < height ? py + 1 : py;
                for (let px = sx0; px < sx1 && !attached; px += 1) {
                    const nx0 = px > 0 ? px - 1 : px;
                    const nx1 = px + 1 < width ? px + 1 : px;
                    for (let ny = ny0; ny <= ny1 && !attached; ny += 1) {
                        const nRow = ny * width;
                        for (let nx = nx0; nx <= nx1; nx += 1) {
                            if (barrier[nRow + nx] !== 0) {
                                attached = true;
                                break;
                            }
                        }
                    }
                }
            }
        }
        if (attached || insideCompPx === 0 || insideCompPx * 2 < totalBoxPx) {
            continue;
        }
        inside.push(stroke);
        textArea += stroke.area;
        if (Math.abs(cx - ccx) <= candidate.w * 0.3 && Math.abs(cy - ccy) <= candidate.h * 0.3) {
            hasCenteredDetachedStroke = true;
        }
    }
    if (inside.length === 0) {
        return { count: 0, rows: 0, density: 0, score: 0, hasCenteredDetachedStroke: false };
    }
    inside.sort((a, b) => a.y + a.h / 2 - (b.y + b.h / 2));
    const rowTolerance = Math.max(2, 0.6 * median(inside.map((stroke) => stroke.h)));
    let rows = 1;
    let rowCenter = inside[0].y + inside[0].h / 2;
    for (let i = 1; i < inside.length; i += 1) {
        const center = inside[i].y + inside[i].h / 2;
        if (Math.abs(center - rowCenter) > rowTolerance) {
            rows += 1;
            rowCenter = center;
        }
    }
    const density = textArea / Math.max(1, candidate.area);
    const densityScore = Math.min(1, density / 0.16);
    const rowScore = Math.min(1, rows / 3);
    const countScore = Math.min(1, inside.length / 6);
    const candidateAspect = candidate.w / Math.max(1, candidate.h);
    // Compare the stroke bounding-box aspect with the candidate's. A plain loop
    // avoids spreading a potentially large array into Math.min/Math.max, which
    // can blow the argument limit on dense pages.
    let minX = Number.POSITIVE_INFINITY;
    let maxX = Number.NEGATIVE_INFINITY;
    let minY = Number.POSITIVE_INFINITY;
    let maxY = Number.NEGATIVE_INFINITY;
    for (const stroke of inside) {
        if (stroke.x < minX) minX = stroke.x;
        if (stroke.x + stroke.w > maxX) maxX = stroke.x + stroke.w;
        if (stroke.y < minY) minY = stroke.y;
        if (stroke.y + stroke.h > maxY) maxY = stroke.y + stroke.h;
    }
    const textAspect = (maxX - minX) / Math.max(1, maxY - minY);
    const textAspectScore = clamp(
        1 - Math.abs(Math.log(Math.max(0.2, candidateAspect) / Math.max(0.2, textAspect))),
        0,
        1,
    );
    const score = 0.35 * densityScore + 0.25 * rowScore + 0.2 * countScore + 0.2 * textAspectScore;
    return { count: inside.length, rows, density, score, hasCenteredDetachedStroke };
}

function shapeScore(component: Component, pageArea: number): number {
    const aspect = component.w / Math.max(1, component.h);
    const aspectScore = clamp(1 - Math.abs(Math.log(Math.max(0.2, aspect))) / Math.log(5), 0, 1);
    const areaFraction = component.area / Math.max(1, pageArea);
    const areaScore =
        areaFraction >= 0.002 && areaFraction <= 0.18
            ? 1
            : areaFraction < 0.002
              ? clamp(areaFraction / 0.002, 0, 1)
              : clamp(1 - (areaFraction - 0.18) / 0.2, 0, 1);
    const solidity = component.area / Math.max(1, component.w * component.h);
    const solidityScore = solidity <= 0.9 ? clamp(solidity / 0.9, 0, 1) : clamp((1 - solidity) / 0.1, 0, 1);
    const sizePrior = clamp(Math.min(component.w, component.h) / 80, 0, 1);
    return 0.45 * aspectScore + 0.3 * areaScore + 0.15 * solidityScore + 0.1 * sizePrior;
}

function containsCandidate(parent: Component, child: Component): boolean {
    const cx = child.x + child.w / 2;
    const cy = child.y + child.h / 2;
    return (
        child.id !== parent.id &&
        cx > parent.x &&
        cx < parent.x + parent.w &&
        cy > parent.y &&
        cy < parent.y + parent.h &&
        child.area < parent.area
    );
}

function detectWhiteBubbles(
    gray: Uint8Array,
    rawGray: Uint8Array,
    ink: Uint8Array,
    width: number,
    height: number,
    barrier: Uint8Array,
    strokes: StrokeBox[],
    options: BubbleDetectorOptions,
): BubbleCandidate[] {
    const nonInk = new Uint8Array(gray.length);
    for (let i = 0; i < nonInk.length; i += 1) nonInk[i] = barrier[i] === 0 ? 1 : 0;
    const labeled = labelComponents(nonInk, width, height, false);
    const roiArea = width * height;
    const pageArea = Math.max(
        roiArea,
        typeof options.referencePageArea === 'number' && Number.isFinite(options.referencePageArea)
            ? options.referencePageArea
            : roiArea,
    );
    const physEdgeMask =
        typeof options.physicalEdgeMask === 'number' && Number.isFinite(options.physicalEdgeMask)
            ? options.physicalEdgeMask
            : 15;
    const scoreThreshold = options.scoreThreshold ?? 0.45;
    const allowSilent = options.allowSilent === true;
    const candidates: BubbleCandidate[] = [];
    const candidateByComponent = new Map<number, Component>();

    for (const component of labeled.components) {
        const bt = component.borderMask;
        const physBt = bt & physEdgeMask;
        const innerRoiBt = bt & ~physEdgeMask;
        const areaFraction = component.area / pageArea;
        if (physBt !== 0) {
            // 5-gate safe admission for physical page-edge bleed bubbles (1:1 with C++17):
            // 1. Reject full-width (L+R) or full-height (T+B) spanning strips/margins.
            if ((physBt & 3) === 3 || (physBt & 12) === 12) continue;
            // 2. Single-side span ceiling & area fraction cap.
            if ((physBt & 3) !== 0 && component.h > 0.62 * height) continue;
            if ((physBt & 12) !== 0 && component.w > 0.62 * width) continue;
            if (areaFraction > 0.16) continue;
            // 3. Solidity gate excluding L-shaped page-corner margins.
            const solidity = component.area / Math.max(1, component.w * component.h);
            const cornerTouch = (physBt & 3) !== 0 && (physBt & 12) !== 0;
            if (solidity < (cornerTouch ? 0.52 : 0.42)) continue;
        } else if (innerRoiBt !== 0) {
            // R1: Non-physical local FastROI crop edge admission (1:1 with C++17):
            // Reject full-ROI 4-side sweep; allow single-axis span up to 0.86 with strict text evidence.
            const spansBothX = (innerRoiBt & 3) === 3;
            const spansBothY = (innerRoiBt & 12) === 12;
            if (spansBothX && spansBothY) continue;
            if ((innerRoiBt & 3) !== 0 && component.h > 0.86 * height) continue;
            if ((innerRoiBt & 12) !== 0 && component.w > 0.86 * width) continue;
            const innerAreaCap = spansBothX || spansBothY ? 0.22 : 0.26;
            if (areaFraction > innerAreaCap) continue;
            const solidity = component.area / Math.max(1, component.w * component.h);
            if (solidity < 0.30) continue;
        }
        if (areaFraction < 0.0002 || areaFraction > 0.35) continue;
        if (component.w < 12 || component.h < 12) continue;
        const aspect = component.w / component.h;
        if (aspect < 0.2 || aspect > 5) continue;
        const borderClosure = componentBoundaryClosure(labeled.labels, component, barrier, width, height);
        // 4. Interior ink-frame closure: 0.72 for physical page edge, 0.48 for inner ROI edge, 0.42 interior.
        const minBorderClosure = physBt !== 0 ? 0.72 : innerRoiBt !== 0 ? 0.48 : 0.42;
        if (borderClosure < minBorderClosure) continue;
        const stats = interiorStats(labeled.labels, component, gray, rawGray, ink, width, height);
        // Stage-1 white-paper luminance gate (1:1 with C++17): reject gray faces/clothes/backgrounds.
        if (stats.mean < 196.0 || stats.rawMean < 170.0) continue;
        const text = collectTextEvidence(component, strokes, labeled.labels, barrier, gray, width, height);
        const shape = shapeScore(component, pageArea);
        const uniformity = clamp(1 - stats.std / 48, 0, 1);
        // 5. Border-touching components (physical or inner ROI) must carry real detached text strokes (never silent).
        const silent =
            bt === 0 &&
            allowSilent &&
            text.score < 0.25 &&
            areaFraction >= 0.002 &&
            areaFraction <= 0.08 &&
            aspect >= 0.5 &&
            aspect <= 2.5 &&
            stats.std < 14 &&
            borderClosure > 0.8;
        const isInnerRoiClipped = physBt === 0 && innerRoiBt !== 0;
        // Stage-1 bright white enclosed bubble: allow a single strictly detached centered glyph (e.g. ♡ / ー / 一),
        // explicitly never bypassing R1 innerRoiBt >= 2 detached strokes & text.score >= 0.18 requirement.
        const singleGlyphBrightBubble =
            !isInnerRoiClipped &&
            text.count === 1 &&
            text.hasCenteredDetachedStroke &&
            stats.mean >= 210 &&
            stats.rawMean >= 195 &&
            borderClosure >= (physBt !== 0 ? 0.72 : 0.65);
        if (isInnerRoiClipped) {
            if (silent || text.count < 2 || text.score < 0.18) continue;
        } else if (!silent && !singleGlyphBrightBubble && (text.count < 2 || text.score < 0.12)) {
            continue;
        }
        if (stats.std > 34 && text.score < 0.5) continue;
        const score =
            0.35 * text.score +
            0.25 * shape +
            0.2 * uniformity +
            0.1 * clamp(Math.min(component.w, component.h) / 80, 0, 1) +
            0.1 * borderClosure;
        if (!silent && score < scoreThreshold) continue;
        candidateByComponent.set(component.id, component);
        candidates.push({
            rect: { x: component.x, y: component.y, w: component.w, h: component.h },
            kind: 'white',
            score,
            textDensity: text.density,
        });
    }

    const filtered: BubbleCandidate[] = [];
    for (const [id, component] of candidateByComponent) {
        let childCount = 0;
        // Only other *candidate* components can be nested bubbles. Scanning all
        // labeled components counted tiny noise specks inside a bubble as
        // children and degraded to O(N^2) on busy pages.
        for (const other of candidateByComponent.values()) {
            if (other.id === id) continue;
            if (containsCandidate(component, other)) childCount += 1;
        }
        const areaFraction = component.area / pageArea;
        if (childCount >= 2) continue;
        if (childCount >= 1 && areaFraction > 0.15) continue;
        if (areaFraction > 0.3) continue;
        const nearEdge =
            ((physEdgeMask & 1) !== 0 && component.x < width * 0.08) ||
            ((physEdgeMask & 4) !== 0 && component.y < height * 0.08) ||
            ((physEdgeMask & 2) !== 0 && component.x + component.w > width * 0.92) ||
            ((physEdgeMask & 8) !== 0 && component.y + component.h > height * 0.92);
        if (nearEdge && areaFraction > 0.18) continue;
        const index = candidates.findIndex(
            (candidate) =>
                candidate.rect.x === component.x &&
                candidate.rect.y === component.y &&
                candidate.rect.w === component.w &&
                candidate.rect.h === component.h,
        );
        if (index >= 0) filtered.push(candidates[index]);
    }
    return filtered;
}

function brightHoleTextScore(
    hole: Component,
    dark: Component,
    minDim: number,
): number {
    if (hole.area < 3) return 0;
    if (hole.h < Math.max(2, 0.006 * minDim) || hole.h > 0.1 * minDim) return 0;
    if (hole.w < 1 || hole.w > 0.35 * dark.w) return 0;
    const aspect = hole.w / Math.max(1, hole.h);
    if (aspect < 0.1 || aspect > 8) return 0;
    return clamp(Math.min(hole.area / 90, 1) * 0.6 + Math.min(hole.w / 16, 1) * 0.4, 0, 1);
}

function detectDarkBubbles(
    gray: Uint8Array,
    width: number,
    height: number,
    dark: Uint8Array,
    options: BubbleDetectorOptions,
): BubbleCandidate[] {
    const labeled = labelComponents(dark, width, height, true);
    const brightMask = new Uint8Array(gray.length);
    for (let i = 0; i < gray.length; i += 1) brightMask[i] = gray[i] > BRIGHT_HOLE_FLOOR ? 1 : 0;
    const brightLabeled = labelComponents(brightMask, width, height, false);
    const pageArea = width * height;
    const scoreThreshold = options.scoreThreshold ?? 0.5;
    const results: BubbleCandidate[] = [];

    for (const component of labeled.components) {
        if (component.borderTouch) continue;
        const areaFraction = component.area / pageArea;
        // Stage-1 dark bubble gates (1:1 with C++17): >= 0.45% page area, short side >= 26px.
        if (areaFraction < 0.0045 || areaFraction > 0.22) continue;
        if (component.w < 26 || component.h < 26) continue;
        const aspect = component.w / component.h;
        if (aspect < 0.25 || aspect > 4) continue;
        const solidity = component.area / Math.max(1, component.w * component.h);
        if (solidity < 0.45) continue;
        const minDim = Math.min(width, height);
        const padX = component.w * 0.1;
        const padY = component.h * 0.1;
        const innerMinX = component.x + padX;
        const innerMaxX = component.x + component.w - padX;
        const innerMinY = component.y + padY;
        const innerMaxY = component.y + component.h - padY;
        const holes: number[] = [];
        for (const hole of brightLabeled.components) {
            if (hole.borderTouch || hole.area < 3) continue;
            // Require the entire bright-hole bounding box within >= 10% inset from all 4 edges (1:1 with C++17).
            if (
                hole.x < innerMinX ||
                hole.x + hole.w > innerMaxX ||
                hole.y < innerMinY ||
                hole.y + hole.h > innerMaxY
            ) {
                continue;
            }
            const score = brightHoleTextScore(hole, component, minDim);
            if (score <= 0) continue;
            // Require at least 3 of 4 outer 2px cross samples around the bright glyph to sit on dark fill (< 112).
            const hcx = clamp(Math.floor(hole.x + hole.w / 2), 0, width - 1);
            const hcy = clamp(Math.floor(hole.y + hole.h / 2), 0, height - 1);
            let darkCross = 0;
            if (hole.y - 2 >= 0 && gray[(hole.y - 2) * width + hcx] < 112) darkCross += 1;
            if (hole.y + hole.h + 1 < height && gray[(hole.y + hole.h + 1) * width + hcx] < 112) darkCross += 1;
            if (hole.x - 2 >= 0 && gray[hcy * width + (hole.x - 2)] < 112) darkCross += 1;
            if (hole.x + hole.w + 1 < width && gray[hcy * width + (hole.x + hole.w + 1)] < 112) darkCross += 1;
            if (darkCross < 3) continue;
            holes.push(score);
        }
        if (holes.length < 3) continue;
        const holeScore = clamp(holes.reduce((sum, value) => sum + value, 0) / Math.max(2, holes.length), 0, 1);
        let surroundBright = 0;
        let surroundCount = 0;
        const sample = 5;
        for (let i = 0; i < 16; i += 1) {
            const angle = (Math.PI * 2 * i) / 16;
            const x = Math.round(component.x + component.w / 2 + Math.cos(angle) * (component.w / 2 + sample));
            const y = Math.round(component.y + component.h / 2 + Math.sin(angle) * (component.h / 2 + sample));
            if (x < 0 || y < 0 || x >= width || y >= height) continue;
            surroundCount += 1;
            if (gray[y * width + x] > 150) surroundBright += 1;
        }
        const surround = surroundCount > 0 ? surroundBright / surroundCount : 0;
        if (surround < 0.4) continue;
        const score =
            0.45 * holeScore +
            0.25 * shapeScore(component, pageArea) +
            0.15 * surround +
            0.15 * clamp(holes.length / 4, 0, 1);
        if (score < scoreThreshold) continue;
        results.push({
            rect: { x: component.x, y: component.y, w: component.w, h: component.h },
            kind: 'dark',
            score,
            textDensity: clamp(holeScore, 0, 1),
        });
    }
    return results;
}

function iou(a: BubbleRect, b: BubbleRect): number {
    const left = Math.max(a.x, b.x);
    const top = Math.max(a.y, b.y);
    const right = Math.min(a.x + a.w, b.x + b.w);
    const bottom = Math.min(a.y + a.h, b.y + b.h);
    if (right <= left || bottom <= top) return 0;
    const intersection = (right - left) * (bottom - top);
    const union = a.w * a.h + b.w * b.h - intersection;
    return union > 0 ? intersection / union : 0;
}

export function dedupeBubbles(bubbles: BubbleCandidate[]): BubbleCandidate[] {
    const sorted = [...bubbles].sort((a, b) => b.score - a.score);
    const kept: BubbleCandidate[] = [];
    for (const candidate of sorted) {
        const duplicate = kept.some((existing) => {
            const overlap = iou(existing.rect, candidate.rect);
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

export function sortBubbles(
    bubbles: BubbleCandidate[],
    readingDirection: BubbleReadingDirection = 'rtl',
): BubbleCandidate[] {
    if (bubbles.length < 2) return [...bubbles];
    const tolerance = Math.max(12, 0.6 * median(bubbles.map((bubble) => bubble.rect.h)));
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

export function detectBubbles(
    input: BubbleDetectorInput,
    options: BubbleDetectorOptions = {},
): BubbleCandidate[] {
    const width = Math.max(1, Math.floor(input.width));
    const height = Math.max(1, Math.floor(input.height));
    if (!Number.isFinite(width) || !Number.isFinite(height) || input.rgba.length < width * height * 4) {
        return [];
    }
    const rawGray = rgbaToGray({ width, height, rgba: input.rgba });
    const gray = new Uint8Array(rawGray);
    contrastStretch(gray);
    const blurred = boxBlur3(gray, width, height);
    const { ink, dark } = buildInkMasks(blurred, width, height);
    const inkLabels = labelComponents(ink, width, height, true);
    const { barrier, strokes } = classifyInk(inkLabels, width, height, blurred);
    const closedBarrier = closeMask(
        barrier,
        width,
        height,
        Math.min(width, height) >= 1400 ? 2 : 1,
    );
    const white = detectWhiteBubbles(blurred, rawGray, ink, width, height, closedBarrier, strokes, options);
    const darkBubbles = detectDarkBubbles(blurred, width, height, dark, {
        ...options,
        scoreThreshold: options.scoreThreshold ?? 0.5,
    });
    const merged = dedupeBubbles([...white, ...darkBubbles]);
    const sorted = sortBubbles(merged, options.readingDirection ?? 'rtl');
    const maxCandidates = options.maxCandidates ?? 200;
    return sorted.slice(0, maxCandidates);
}

function analyzeLocalStrokes(input: BubbleDetectorInput): {
    rawGray: Uint8Array;
    ink: Uint8Array;
    strokes: StrokeBox[];
} {
    const width = Math.max(1, Math.floor(input.width));
    const height = Math.max(1, Math.floor(input.height));
    if (input.rgba.length < width * height * 4) {
        return { rawGray: new Uint8Array(0), ink: new Uint8Array(0), strokes: [] };
    }
    const rawGray = rgbaToGray({ width, height, rgba: input.rgba });
    const stretched = new Uint8Array(rawGray);
    contrastStretch(stretched);
    const blurred = boxBlur3(stretched, width, height);
    const { ink } = buildInkMasks(blurred, width, height);
    const inkLabels = labelComponents(ink, width, height, true);
    return {
        rawGray,
        ink,
        strokes: classifyInk(inkLabels, width, height, blurred).strokes,
    };
}

function fallbackLocalBox(width: number, height: number, pointX: number, pointY: number): BubbleRect {
    const size = clamp(0.35 * Math.min(width, height), 120, 640);
    const w = Math.min(width, size * 1.2);
    const h = Math.min(height, size);
    return {
        x: clamp(pointX - w / 2, 0, Math.max(0, width - w)),
        y: clamp(pointY - h / 2, 0, Math.max(0, height - h)),
        w,
        h,
    };
}

export function detectLocalSeed(
    input: BubbleDetectorInput,
    pointX: number,
    pointY: number,
    options: LocalSeedOptions = {},
): BubbleCandidate | null {
    const width = Math.max(1, Math.floor(input.width));
    const height = Math.max(1, Math.floor(input.height));
    if (input.rgba.length < width * height * 4) return null;
    const bubbles = detectBubbles(input, {
        ...options,
        scoreThreshold: Math.min(0.28, options.scoreThreshold ?? 0.28),
        allowSilent: options.allowSilent === true,
        maxCandidates: 64,
    });
    let best: BubbleCandidate | null = null;
    let bestDistance = Infinity;
    for (const bubble of bubbles) {
        const { x, y, w, h } = bubble.rect;
        const inside = pointX >= x && pointX <= x + w && pointY >= y && pointY <= y + h;
        const cx = x + w / 2;
        const cy = y + h / 2;
        const distance = inside ? 0 : Math.hypot(pointX - cx, pointY - cy);
        if (distance < bestDistance && (inside || distance < 48)) {
            best = bubble;
            bestDistance = distance;
        }
    }
    if (best) return { ...best, kind: 'local' };

    // Stage-1 Tier-2 (1:1 with C++17 detectLocalBubbleRgba): tightened search radius,
    // >= 4 text-sized strokes, raw paper luminance mean >= 204, and ink ratio <= 0.34.
    const minWorkScale =
        typeof options.workScale === 'number' && Number.isFinite(options.workScale) && options.workScale > 0
            ? options.workScale
            : 1;
    const clusterRadius = Math.max(36, 84 * minWorkScale);
    const { rawGray, ink, strokes: allStrokes } = analyzeLocalStrokes(input);
    const minDim = Math.min(width, height);
    const maxStrokeW = Math.max(8, 0.22 * minDim);
    const maxStrokeH = Math.max(4, 0.08 * minDim);
    const strokes = allStrokes.filter((stroke) => {
        if (!isTextSizedStroke(stroke, minDim, maxStrokeW, maxStrokeH)) {
            return false;
        }
        const cx = stroke.x + stroke.w / 2;
        const cy = stroke.y + stroke.h / 2;
        return Math.hypot(cx - pointX, cy - pointY) <= clusterRadius;
    });
    if (strokes.length >= 4) {
        let left = width;
        let top = height;
        let right = 0;
        let bottom = 0;
        for (const stroke of strokes) {
            if (stroke.x < left) left = stroke.x;
            if (stroke.y < top) top = stroke.y;
            if (stroke.x + stroke.w > right) right = stroke.x + stroke.w;
            if (stroke.y + stroke.h > bottom) bottom = stroke.y + stroke.h;
        }
        const pad = Math.max(8, Math.round(0.18 * Math.max(right - left, bottom - top)));
        const rect = {
            x: clamp(left - pad, 0, width),
            y: clamp(top - pad, 0, height),
            w: 0,
            h: 0,
        };
        rect.w = clamp(right + pad - rect.x, Math.min(24, width - rect.x), width - rect.x);
        rect.h = clamp(bottom + pad - rect.y, Math.min(24, height - rect.y), height - rect.y);

        const rx0 = clamp(Math.floor(rect.x), 0, width);
        const ry0 = clamp(Math.floor(rect.y), 0, height);
        const rx1 = clamp(Math.ceil(rect.x + rect.w), rx0, width);
        const ry1 = clamp(Math.ceil(rect.y + rect.h), ry0, height);
        let totalPixels = 0;
        let inkPixels = 0;
        let paperSum = 0;
        let paperCount = 0;
        for (let y = ry0; y < ry1; y += 1) {
            const row = y * width;
            for (let x = rx0; x < rx1; x += 1) {
                const idx = row + x;
                totalPixels += 1;
                if (ink[idx] === 1) {
                    inkPixels += 1;
                } else {
                    paperSum += rawGray[idx];
                    paperCount += 1;
                }
            }
        }
        const inkRatio = totalPixels > 0 ? inkPixels / totalPixels : 1;
        const paperMean = paperCount > 0 ? paperSum / paperCount : 0;
        if (paperMean >= 204 && inkRatio <= 0.34) {
            return { rect, kind: 'local', score: 0.34, textDensity: clamp(inkRatio, 0, 1) };
        }
    }

    if (options.allowFallback === true) {
        return {
            rect: fallbackLocalBox(width, height, pointX, pointY),
            kind: 'local',
            score: 0.2,
            textDensity: 0,
        };
    }

    return null;
}
