#!/usr/bin/env python3
"""Shared Ratchet Baseline Engine for 5A Real-Manga Bubble Verification (WP5).

Used by:
  - Web visual & conflict runner (`web/reader/real_bubble_visual.e2e.py`)
  - Android KVM dual-mode runner (`scripts/lib/android_harness/real_bubble_runner.py`)
  - Unified suite orchestrator (`scripts/verify-real-bubble-suite.sh`)

Design invariants:
  1. Hardcoded zero-tolerance red lines (crashes, fatal/ANR, same-page refetch,
     static .wasm/.mabm refetch > 1, Web C1/C2/C3/C5, Android single-page menu
     and gesture conflicts) can NEVER be waived in ``known_limitations.json``.
     Listing any zero-tolerance item raises ``RatchetConfigError`` and exits 1.
  2. Allowed model-precision limitations are indexed by the exact 5-tuple
     ``(platform, browser, caseId, mode, category)`` and MUST declare a finite
     ``max_metric_ceiling`` (dict or numeric). Exceeding the ceiling immediately
     yields ``VERDICT: FAIL (REGRESSION)`` and exits 1.
  3. One-way ratchet tightening: when a baseline entry turns PASS on an
     evaluated scope, highlight ``[RATCHET TIGHTEN]`` and with
     ``--tighten-ratchet`` strictly delete-only write back ``known_limitations.json``
     without disturbing unevaluated scopes or relaxing any ceiling.
"""

from __future__ import annotations

import argparse
from collections import deque
from dataclasses import asdict, dataclass, field
from datetime import datetime, timezone
import json
import math
import os
from pathlib import Path
import sys
import tempfile
from typing import Any


HOLLOW_CORE_MIN_OPAQUE_RATIO = 0.60
CENTER_MAX_ALPHA_THRESHOLD = 200
RIM_DARK_BLEED_MAX_RATIO = 0.025
CONTOUR_JAGGEDNESS_TV_MAX = 3.5


def compute_sticker_3d_edge_metrics(
    rgba_bytes: bytes | bytearray | memoryview,
    width: int,
    height: int,
    *,
    touch_left: bool = False,
    touch_right: bool = False,
    touch_top: bool = False,
    touch_bottom: bool = False,
) -> dict[str, Any]:
    """Compute 3D edge quality metrics on a Straight-Alpha RGBA sticker buffer.

    Metrics returned:
      - ``roiBorderClipPixels``: non-physical outer 1px border pixels with ``alpha > 4``
      - ``rimDarkBleedRatio``: fraction of 2px Manhattan inner-rim pixels belonging to
        external dark bleed/halftone/overhang (exempting dark/inverted bubbles, interior
        text strokes grazing the rim, and clean thin closed black bubble outlines)
      - ``contourJaggednessTv``: Moore-neighbor outer contour step-8 chord tangent
        turning total variation normalized by ``8 * 2 * pi``
    """
    if width <= 2 or height <= 2 or len(rgba_bytes) < width * height * 4:
        return {
            "roiBorderClipPixels": 0,
            "rimDarkBleedRatio": 0.0,
            "contourJaggednessTv": 0.0,
            "fgPixels": 0,
            "rimPixels": 0,
            "medianInteriorLuma": 0.0,
        }

    mv = memoryview(rgba_bytes)
    w = int(width)
    h = int(height)
    n = w * h

    # 1. RoiBorderClipPixels: outer 1px borders that are NOT physical page edges must have 0 pixels with alpha > 4.
    roi_border_clip_pixels = 0
    last_row_off = (h - 1) * w * 4
    if not touch_top:
        for x in range(w):
            if mv[x * 4 + 3] > 4:
                roi_border_clip_pixels += 1
    if not touch_bottom:
        for x in range(w):
            if mv[last_row_off + x * 4 + 3] > 4:
                roi_border_clip_pixels += 1
    if not touch_left:
        for y in range(1, h - 1):
            if mv[y * w * 4 + 3] > 4:
                roi_border_clip_pixels += 1
    if not touch_right:
        right_x4 = (w - 1) * 4 + 3
        for y in range(1, h - 1):
            if mv[y * w * 4 + right_x4] > 4:
                roi_border_clip_pixels += 1

    # Build foreground binary mask (alpha >= 128), BT.709 integer luma, fg bbox, and luma histogram.
    bin_mask = bytearray(n)
    luma = bytearray(n)
    hist = [0] * 256
    fg_pixels = 0
    min_x = w
    max_x = -1
    min_y = h
    max_y = -1

    for y in range(h):
        row_idx = y * w
        row_off = row_idx * 4
        for x in range(w):
            off = row_off + x * 4
            if mv[off + 3] >= 128:
                lv = (54 * mv[off] + 183 * mv[off + 1] + 19 * mv[off + 2] + 128) >> 8
                idx = row_idx + x
                bin_mask[idx] = 1
                luma[idx] = lv
                hist[lv] += 1
                fg_pixels += 1
                if x < min_x:
                    min_x = x
                if x > max_x:
                    max_x = x
                if y < min_y:
                    min_y = y
                if y > max_y:
                    max_y = y

    if fg_pixels == 0:
        return {
            "roiBorderClipPixels": roi_border_clip_pixels,
            "rimDarkBleedRatio": 0.0,
            "contourJaggednessTv": 0.0,
            "fgPixels": 0,
            "rimPixels": 0,
            "medianInteriorLuma": 0.0,
        }

    # Median interior luma of alpha >= 128.
    half_fg = fg_pixels // 2
    cum = 0
    median_luma = 0
    for v in range(256):
        cum += hist[v]
        if cum >= half_fg:
            median_luma = v
            break

    # 2. RimDarkBleedRatio: 2px Manhattan inner rim (dist_out in {1, 2}) inside fg bbox.
    dist_out = bytearray(n)
    rim_pixels = 0
    for y in range(min_y, max_y + 1):
        row_idx = y * w
        on_edge_y = (y == 0) or (y == h - 1)
        for x in range(min_x, max_x + 1):
            idx = row_idx + x
            if not bin_mask[idx]:
                continue
            if (
                on_edge_y
                or x == 0
                or x == w - 1
                or not bin_mask[idx - 1]
                or not bin_mask[idx + 1]
                or not bin_mask[idx - w]
                or not bin_mask[idx + w]
            ):
                dist_out[idx] = 1
                rim_pixels += 1

    for y in range(min_y, max_y + 1):
        row_idx = y * w
        for x in range(min_x, max_x + 1):
            idx = row_idx + x
            if not bin_mask[idx] or dist_out[idx]:
                continue
            if (
                (x > 0 and dist_out[idx - 1] == 1)
                or (x + 1 < w and dist_out[idx + 1] == 1)
                or (y > 0 and dist_out[idx - w] == 1)
                or (y + 1 < h and dist_out[idx + w] == 1)
            ):
                dist_out[idx] = 2
                rim_pixels += 1

    rim_dark_bleed_ratio = 0.0
    if rim_pixels > 0 and median_luma >= 140:
        dark_thresh = median_luma - 45
        rim_dark_seeds: list[int] = []
        for y in range(min_y, max_y + 1):
            row_idx = y * w
            for x in range(min_x, max_x + 1):
                idx = row_idx + x
                if dist_out[idx] and luma[idx] < dark_thresh:
                    rim_dark_seeds.append(idx)

        if rim_dark_seeds:
            fg_w = max_x - min_x + 1
            fg_h = max_y - min_y + 1
            visited = bytearray(n)
            bright_integral: list[list[int]] | None = None
            bleed_rim_count = 0

            def _ensure_bright_integral() -> list[list[int]]:
                nonlocal bright_integral
                if bright_integral is not None:
                    return bright_integral
                sat = [[0] * (fg_w + 1) for _ in range(fg_h + 1)]
                for yy in range(fg_h):
                    row_idx = (min_y + yy) * w
                    prev_row = sat[yy]
                    cur_row = sat[yy + 1]
                    acc = 0
                    for xx in range(fg_w):
                        idx = row_idx + min_x + xx
                        if bin_mask[idx] and dist_out[idx] == 0 and luma[idx] >= dark_thresh:
                            acc += 1
                        cur_row[xx + 1] = prev_row[xx + 1] + acc
                bright_integral = sat
                return sat

            q: deque[int] = deque()
            for seed in rim_dark_seeds:
                if visited[seed]:
                    continue
                visited[seed] = 1
                q.append(seed)
                comp_size = 0
                comp_rim: list[tuple[int, int]] = []
                c_min_x = w
                c_max_x = -1
                c_min_y = h
                c_max_y = -1
                while q:
                    cur = q.popleft()
                    comp_size += 1
                    cy, cx = divmod(cur, w)
                    if cx < c_min_x:
                        c_min_x = cx
                    if cx > c_max_x:
                        c_max_x = cx
                    if cy < c_min_y:
                        c_min_y = cy
                    if cy > c_max_y:
                        c_max_y = cy
                    if dist_out[cur]:
                        comp_rim.append((cx, cy))
                    y0 = cy - 1 if cy > min_y else min_y
                    y1 = cy + 1 if cy < max_y else max_y
                    x0 = cx - 1 if cx > min_x else min_x
                    x1 = cx + 1 if cx < max_x else max_x
                    for ny in range(y0, y1 + 1):
                        n_row = ny * w
                        for nx in range(x0, x1 + 1):
                            n_idx = n_row + nx
                            if not visited[n_idx] and bin_mask[n_idx] and luma[n_idx] < dark_thresh:
                                visited[n_idx] = 1
                                q.append(n_idx)

                comp_rim_len = len(comp_rim)
                if comp_rim_len == 0:
                    continue
                comp_w = c_max_x - c_min_x + 1
                comp_h = c_max_y - c_min_y + 1
                is_closed_outline = (
                    (comp_rim_len / float(rim_pixels)) >= 0.55
                    and comp_w >= 0.70 * fg_w
                    and comp_h >= 0.70 * fg_h
                )
                if is_closed_outline:
                    # Own closed black ink frame: keep thin border pixels near bright interior
                    # (Chebyshev <= 6) exempt; count only thick (>= 7px deep) dark overhangs.
                    sat = _ensure_bright_integral()
                    rad = 6
                    for rx, ry in comp_rim:
                        lx0 = max(0, (rx - min_x) - rad)
                        ly0 = max(0, (ry - min_y) - rad)
                        lx1 = min(fg_w, (rx - min_x) + rad + 1)
                        ly1 = min(fg_h, (ry - min_y) + rad + 1)
                        bright_near = (
                            sat[ly1][lx1]
                            - sat[ly0][lx1]
                            - sat[ly1][lx0]
                            + sat[ly0][lx0]
                        )
                        if bright_near == 0:
                            bleed_rim_count += 1
                elif (comp_rim_len / float(comp_size)) < 0.35:
                    # Predominantly interior dark text stroke grazing the 2px rim.
                    continue
                else:
                    # One-sided dark bleed patch or disconnected halftone dots on rim.
                    bleed_rim_count += comp_rim_len

            rim_dark_bleed_ratio = bleed_rim_count / float(rim_pixels)

    # 3. ContourJaggednessTV: Moore-neighbor outer contour trace + step-8 chord turning TV / (8 * 2*pi).
    start_x = -1
    start_y = -1
    mid_row = h // 2
    for dr in range(h):
        cands = (mid_row,) if dr == 0 else (mid_row - dr, mid_row + dr)
        for cy in cands:
            if cy < 0 or cy >= h:
                continue
            row_idx = cy * w
            for cx in range(min_x, max_x + 1):
                if bin_mask[row_idx + cx]:
                    start_x = cx
                    start_y = cy
                    break
            if start_y >= 0:
                break
        if start_y >= 0:
            break

    contour_jaggedness_tv = 0.0
    if start_x >= 0:
        ddx = (1, 1, 0, -1, -1, -1, 0, 1)
        ddy = (0, 1, 1, 1, 0, -1, -1, -1)
        max_pts = (w + h) * 8 + 64
        cx_arr: list[int] = []
        cy_arr: list[int] = []
        cur_x = start_x
        cur_y = start_y
        back_dir = 4  # entered from outside on the left
        first_dir = -1
        for _ in range(max_pts):
            cx_arr.append(cur_x)
            cy_arr.append(cur_y)
            found_dir = -1
            for k in range(1, 9):
                d = (back_dir + k) & 7
                nx = cur_x + ddx[d]
                ny = cur_y + ddy[d]
                if 0 <= nx < w and 0 <= ny < h and bin_mask[ny * w + nx]:
                    found_dir = d
                    break
            if found_dir < 0:
                break
            if len(cx_arr) == 1:
                first_dir = found_dir
            elif cur_x == start_x and cur_y == start_y and found_dir == first_dir:
                cx_arr.pop()
                cy_arr.pop()
                break
            cur_x += ddx[found_dir]
            cur_y += ddy[found_dir]
            back_dir = (found_dir + 4) & 7

        cnt = len(cx_arr)
        stride_k = 8
        if cnt >= stride_k * 3:
            total_turn = 0.0
            for i in range(cnt):
                ip = (i - stride_k) % cnt
                inext = (i + stride_k) % cnt
                vx1 = float(cx_arr[i] - cx_arr[ip])
                vy1 = float(cy_arr[i] - cy_arr[ip])
                vx2 = float(cx_arr[inext] - cx_arr[i])
                vy2 = float(cy_arr[inext] - cy_arr[i])
                cross = vx1 * vy2 - vy1 * vx2
                dot = vx1 * vx2 + vy1 * vy2
                total_turn += abs(math.atan2(cross, dot))
            contour_jaggedness_tv = total_turn / (float(stride_k) * 2.0 * math.pi)

    return {
        "roiBorderClipPixels": roi_border_clip_pixels,
        "rimDarkBleedRatio": round(rim_dark_bleed_ratio, 5),
        "contourJaggednessTv": round(contour_jaggedness_tv, 4),
        "fgPixels": fg_pixels,
        "rimPixels": rim_pixels,
        "medianInteriorLuma": float(median_luma),
    }

ZERO_TOLERANCE_CATEGORIES: frozenset[str] = frozenset({
    "page_error",
    "page_crash",
    "worker_crash",
    "android_crash",
    "android_fatal",
    "android_anr",
    "android_oom",
    "circuit_breaker",
    "same_page_refetch",
    "static_asset_refetch",
    "conflicts_skipped",
    "conflict_c1",
    "conflict_c2",
    "conflict_c3",
    "conflict_c5",
    "c1",
    "c2",
    "c3",
    "c5",
    "menu_conflict",
    "mode_a_menu",
    "mode_b_menu",
    "gesture_conflict",
    "drop_shadow_forbidden",
    "roi_border_clip",
    "stage_missing_report",
})

ZERO_TOLERANCE_MODES: frozenset[str] = frozenset({"C1", "C2", "C3", "C5"})

ZERO_TOLERANCE_SUBSTRINGS: tuple[str, ...] = (
    "page_error",
    "page_crash",
    "worker_crash",
    "android_crash",
    "android_fatal",
    "android_anr",
    "same_page_refetch",
    "static_asset_refetch",
    "conflicts_skipped",
    "menu_conflict",
    "mode_a_menu",
    "mode_b_menu",
    "gesture_conflict",
    "circuit_breaker",
    "drop_shadow",
    "roi_border_clip",
)

BINARY_INDICATOR_METRICS: frozenset[str] = frozenset({
    "not_opened",
    "false_positive",
    "missed",
    "timeout",
    "one_sided",
    "failed",
})


class RatchetConfigError(ValueError):
    """Raised when known_limitations.json violates zero-tolerance or schema rules."""


@dataclass(frozen=True)
class FailureObservation:
    platform: str
    browser: str
    case_id: str
    mode: str
    category: str
    metrics: dict[str, float] = field(default_factory=dict)
    zero_tolerance: bool = False
    detail: str = ""

    @property
    def key(self) -> tuple[str, str, str, str, str]:
        return (self.platform, self.browser, self.case_id, self.mode, self.category)

    @property
    def scope_key(self) -> tuple[str, str, str, str]:
        return (self.platform, self.browser, self.case_id, self.mode)

    @property
    def key_str(self) -> str:
        return format_limitation_key(self.platform, self.browser, self.case_id, self.mode, self.category)

    def to_dict(self) -> dict[str, Any]:
        return {
            "key": self.key_str,
            "platform": self.platform,
            "browser": self.browser,
            "caseId": self.case_id,
            "mode": self.mode,
            "category": self.category,
            "metrics": dict(self.metrics),
            "zeroTolerance": self.zero_tolerance,
            "detail": self.detail,
        }


@dataclass(frozen=True)
class LimitationEntry:
    platform: str
    browser: str
    case_id: str
    mode: str
    category: str
    max_metric_ceiling: dict[str, float] | float
    baseline_metrics: dict[str, float] = field(default_factory=dict)
    note: str = ""

    @property
    def key(self) -> tuple[str, str, str, str, str]:
        return (self.platform, self.browser, self.case_id, self.mode, self.category)

    @property
    def scope_key(self) -> tuple[str, str, str, str]:
        return (self.platform, self.browser, self.case_id, self.mode)

    @property
    def key_str(self) -> str:
        return format_limitation_key(self.platform, self.browser, self.case_id, self.mode, self.category)

    def to_json_dict(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "platform": self.platform,
            "browser": self.browser,
            "caseId": self.case_id,
            "mode": self.mode,
            "category": self.category,
            "max_metric_ceiling": (
                dict(self.max_metric_ceiling)
                if isinstance(self.max_metric_ceiling, dict)
                else float(self.max_metric_ceiling)
            ),
        }
        if self.baseline_metrics:
            out["baseline_metrics"] = dict(self.baseline_metrics)
        if self.note:
            out["note"] = self.note
        return out


@dataclass(frozen=True)
class NarrowedTransition:
    old_entries: tuple[LimitationEntry, ...]
    new_entry: LimitationEntry
    rule: str = ""

    @property
    def old_keys(self) -> list[str]:
        return [e.key_str for e in self.old_entries]

    def to_dict(self) -> dict[str, Any]:
        return {
            "rule": self.rule,
            "oldKeys": self.old_keys,
            "newKey": self.new_entry.key_str,
            "newEntry": self.new_entry.to_json_dict(),
        }


@dataclass
class RatchetEvaluation:
    verdict: str
    passed: bool
    exit_code: int
    baseline_path: str
    zero_tolerance_violations: list[FailureObservation]
    unlisted_regressions: list[FailureObservation]
    ceiling_breaches: list[dict[str, Any]]
    ratcheted_known: list[dict[str, Any]]
    tightenable_entries: list[LimitationEntry]
    tighten_notices: list[str]
    narrowed_transitions: list[NarrowedTransition] = field(default_factory=list)
    tightened_count: int = 0
    narrowed_count: int = 0
    initialized_count: int = 0

    def to_dict(self) -> dict[str, Any]:
        return {
            "verdict": self.verdict,
            "passed": self.passed,
            "exitCode": self.exit_code,
            "baselinePath": self.baseline_path,
            "zeroToleranceViolations": [o.to_dict() for o in self.zero_tolerance_violations],
            "unlistedRegressions": [o.to_dict() for o in self.unlisted_regressions],
            "ceilingBreaches": list(self.ceiling_breaches),
            "ratchetedKnown": list(self.ratcheted_known),
            "tightenableKeys": [e.key_str for e in self.tightenable_entries],
            "tightenNotices": list(self.tighten_notices),
            "narrowed_transitions": [t.to_dict() for t in self.narrowed_transitions],
            "tightenedCount": self.tightened_count,
            "narrowedCount": self.narrowed_count,
            "initializedCount": self.initialized_count,
        }


def format_limitation_key(platform: str, browser: str, case_id: str, mode: str, category: str) -> str:
    return f"{platform}:{browser}:{case_id}:{mode}:{category}"


def _is_finite_number(val: Any) -> bool:
    return isinstance(val, (int, float)) and not isinstance(val, bool) and math.isfinite(float(val))


def is_zero_tolerance_entry(category: str, mode: str = "", case_id: str = "") -> bool:
    cat_l = (category or "").strip().lower()
    mode_u = (mode or "").strip().upper()
    case_u = (case_id or "").strip().upper()
    if cat_l in ZERO_TOLERANCE_CATEGORIES:
        return True
    if mode_u in ZERO_TOLERANCE_MODES or case_u in ZERO_TOLERANCE_MODES:
        return True
    if any(tok in cat_l for tok in ZERO_TOLERANCE_SUBSTRINGS):
        return True
    return False


def validate_and_parse_baseline(raw: Any) -> list[LimitationEntry]:
    if not isinstance(raw, dict):
        raise RatchetConfigError("known_limitations.json root must be a JSON object")
    items = raw.get("limitations")
    if not isinstance(items, list):
        raise RatchetConfigError("known_limitations.json must contain a 'limitations' list")

    entries: list[LimitationEntry] = []
    seen_keys: set[tuple[str, str, str, str, str]] = set()
    for idx, item in enumerate(items):
        if not isinstance(item, dict):
            raise RatchetConfigError(f"known_limitations.json limitations[{idx}] must be an object")
        platform = str(item.get("platform") or "").strip().lower()
        browser = str(item.get("browser") or "").strip().lower()
        case_id = str(item.get("caseId") if item.get("caseId") is not None else (item.get("case_id") or "")).strip()
        mode = str(item.get("mode") or "").strip()
        category = str(item.get("category") or "").strip()

        if not all((platform, browser, case_id, mode, category)):
            raise RatchetConfigError(
                f"limitations[{idx}] missing required index field(s) (platform, browser, caseId, mode, category)"
            )

        if is_zero_tolerance_entry(category, mode=mode, case_id=case_id):
            raise RatchetConfigError(
                f"Zero-tolerance red-line item is FORBIDDEN in known_limitations.json: "
                f"{format_limitation_key(platform, browser, case_id, mode, category)}"
            )

        if "max_metric_ceiling" not in item:
            raise RatchetConfigError(
                f"limitations[{idx}] ({format_limitation_key(platform, browser, case_id, mode, category)}) "
                "must define 'max_metric_ceiling'"
            )
        raw_ceil = item["max_metric_ceiling"]
        parsed_ceil: dict[str, float] | float
        if _is_finite_number(raw_ceil):
            parsed_ceil = float(raw_ceil)
        elif isinstance(raw_ceil, dict) and len(raw_ceil) > 0:
            parsed_ceil = {}
            for mk, mv in raw_ceil.items():
                if not isinstance(mk, str) or not mk.strip() or not _is_finite_number(mv):
                    raise RatchetConfigError(
                        f"limitations[{idx}] max_metric_ceiling[{mk!r}] must be a finite number"
                    )
                parsed_ceil[mk.strip()] = float(mv)
        else:
            raise RatchetConfigError(
                f"limitations[{idx}] max_metric_ceiling must be a finite number or non-empty dict of finite numbers"
            )

        baseline_metrics: dict[str, float] = {}
        raw_bm = item.get("baseline_metrics")
        if isinstance(raw_bm, dict):
            for mk, mv in raw_bm.items():
                if isinstance(mk, str) and _is_finite_number(mv):
                    baseline_metrics[mk] = float(mv)

        entry = LimitationEntry(
            platform=platform,
            browser=browser,
            case_id=case_id,
            mode=mode,
            category=category,
            max_metric_ceiling=parsed_ceil,
            baseline_metrics=baseline_metrics,
            note=str(item.get("note") or "").strip(),
        )
        if entry.key in seen_keys:
            raise RatchetConfigError(f"Duplicate limitation entry in known_limitations.json: {entry.key_str}")
        seen_keys.add(entry.key)
        entries.append(entry)

    return entries


def load_baseline(path: Path) -> list[LimitationEntry]:
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError as exc:
        raise RatchetConfigError(f"Ratchet baseline file not found: {path}") from exc
    except (OSError, json.JSONDecodeError) as exc:
        raise RatchetConfigError(f"Failed to read/parse ratchet baseline {path}: {exc}") from exc
    return validate_and_parse_baseline(raw)


def save_baseline_atomic(path: Path, entries: list[LimitationEntry], *, commit: str = "") -> None:
    # Re-validate before writing so invalid/zero-tolerance entries can never hit disk.
    payload = {
        "schemaVersion": 1,
        "updatedAt": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "commit": commit or "unknown",
        "limitations": [e.to_json_dict() for e in sorted(entries, key=lambda x: x.key)],
    }
    validate_and_parse_baseline(payload)

    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{path.name}.", suffix=".tmp", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(json.dumps(payload, ensure_ascii=False, indent=2) + "\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_name, path)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def compute_ceiling_for_metrics(metrics: dict[str, float]) -> dict[str, float]:
    """Auto-compute max_metric_ceiling (+0.05 or +5% headroom for continuous metrics; 1.0 for binary indicators)."""
    if not metrics:
        return {"failed": 1.0}
    ceilings: dict[str, float] = {}
    for name, val in sorted(metrics.items()):
        fval = float(val)
        if name in BINARY_INDICATOR_METRICS:
            ceilings[name] = max(1.0, round(fval, 4))
        else:
            headroom = max(0.05, abs(fval) * 0.05)
            ceilings[name] = round(fval + headroom, 4)
    return ceilings


def check_metric_ceiling(
    observed_metrics: dict[str, float],
    ceiling: dict[str, float] | float,
) -> tuple[bool, list[str]]:
    eps = 1e-9
    breaches: list[str] = []
    if isinstance(ceiling, (int, float)) and not isinstance(ceiling, bool):
        limit = float(ceiling)
        if not observed_metrics:
            return True, []
        for k, v in sorted(observed_metrics.items()):
            if float(v) > limit + eps:
                breaches.append(f"{k}={float(v):.4f} > max_metric_ceiling {limit:.4f}")
        return len(breaches) == 0, breaches

    if isinstance(ceiling, dict):
        if not observed_metrics:
            return True, []
        for k, v in sorted(observed_metrics.items()):
            if k not in ceiling:
                breaches.append(f"untracked metric {k}={float(v):.4f} not declared in max_metric_ceiling")
                continue
            limit = float(ceiling[k])
            if float(v) > limit + eps:
                breaches.append(f"{k}={float(v):.4f} > max_metric_ceiling[{k!r}] {limit:.4f}")
        return len(breaches) == 0, breaches

    return False, ["invalid max_metric_ceiling type"]


# ---------------------------------------------------------------------------
# Report extractors (Web results.json & Android android_real_bubble_summary.json)
# ---------------------------------------------------------------------------

def _extract_web_path_observations(
    *,
    browser: str,
    case_id: str,
    mode: str,
    path_metrics: dict[str, Any],
    max_page_area_ratio: float,
) -> list[FailureObservation]:
    obs: list[FailureObservation] = []
    failures = [str(f) for f in (path_metrics.get("failures") or [])]
    opened = bool(path_metrics.get("opened"))

    if not opened:
        timeout_cat = "tap_sticker_timeout" if mode == "tap" else "lp_sticker_timeout"
        detail = str(path_metrics.get("error") or (failures[0] if failures else "sticker did not open"))
        if "worker" in detail.lower() and "crash" in detail.lower():
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="worker_crash",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=detail,
                )
            )
        else:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category=timeout_cat,
                    metrics={"not_opened": 1.0},
                    zero_tolerance=False,
                    detail=detail,
                )
            )
        return obs

    has_hollow = False
    core_ratio = path_metrics.get("coreOpaqueRatio")
    if _is_finite_number(core_ratio) and float(core_ratio) < HOLLOW_CORE_MIN_OPAQUE_RATIO:
        deficit = round(HOLLOW_CORE_MIN_OPAQUE_RATIO - float(core_ratio), 4)
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="hollow_core",
                metrics={"core_opaque_deficit": deficit},
                zero_tolerance=False,
                detail=f"coreOpaqueRatio={float(core_ratio):.4f} < {HOLLOW_CORE_MIN_OPAQUE_RATIO:.2f}",
            )
        )
        has_hollow = True

    has_area_overflow = False
    page_area = path_metrics.get("pageAreaRatio")
    if _is_finite_number(page_area) and float(page_area) > max_page_area_ratio:
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="area_ratio_overflow",
                metrics={"page_area_ratio": round(float(page_area), 5)},
                zero_tolerance=False,
                detail=f"pageAreaRatio={float(page_area):.4f} > limit {max_page_area_ratio:.4f}",
            )
        )
        has_area_overflow = True

    has_center_low = False
    cmax = path_metrics.get("centerMaxAlpha")
    if _is_finite_number(cmax) and float(cmax) <= CENTER_MAX_ALPHA_THRESHOLD:
        deficit = round((CENTER_MAX_ALPHA_THRESHOLD - float(cmax)) / 255.0, 4)
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="center_alpha_low",
                metrics={"center_alpha_deficit": deficit},
                zero_tolerance=False,
                detail=f"centerMaxAlpha={int(cmax)} <= {CENTER_MAX_ALPHA_THRESHOLD}",
            )
        )
        has_center_low = True

    has_corner_nonzero = False
    corners = path_metrics.get("corners")
    if isinstance(corners, list) and len(corners) == 4 and corners != [0, 0, 0, 0]:
        max_corner = max(float(c) for c in corners if _is_finite_number(c))
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="corner_alpha_nonzero",
                metrics={"max_corner_alpha": max_corner},
                zero_tolerance=False,
                detail=f"4-corner alpha not zero: {corners}",
            )
        )
        has_corner_nonzero = True

    has_roi_border_clip = False
    clip_px = path_metrics.get("roiBorderClipPixels")
    if _is_finite_number(clip_px) and float(clip_px) > 0.0:
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="roi_border_clip",
                metrics={"roi_border_clip_pixels": float(clip_px)},
                zero_tolerance=True,
                detail=f"roiBorderClipPixels={int(float(clip_px))} > 0 (hard ROI border truncation)",
            )
        )
        has_roi_border_clip = True

    has_rim_dark_bleed = False
    rim_bleed = path_metrics.get("rimDarkBleedRatio")
    if _is_finite_number(rim_bleed) and float(rim_bleed) > RIM_DARK_BLEED_MAX_RATIO:
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="rim_dark_bleed",
                metrics={"rim_dark_bleed_ratio": round(float(rim_bleed), 5)},
                zero_tolerance=False,
                detail=f"rimDarkBleedRatio={float(rim_bleed):.4f} > {RIM_DARK_BLEED_MAX_RATIO:.3f}",
            )
        )
        has_rim_dark_bleed = True

    has_contour_jaggedness = False
    jagged_tv = path_metrics.get("contourJaggednessTv")
    if _is_finite_number(jagged_tv) and float(jagged_tv) > CONTOUR_JAGGEDNESS_TV_MAX:
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="contour_jaggedness",
                metrics={"contour_jaggedness_tv": round(float(jagged_tv), 4)},
                zero_tolerance=False,
                detail=f"contourJaggednessTv={float(jagged_tv):.3f} > {CONTOUR_JAGGEDNESS_TV_MAX:.1f}",
            )
        )
        has_contour_jaggedness = True

    for msg in failures:
        low = msg.lower()
        claimed = False
        if "drop-shadow" in low:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="drop_shadow_forbidden",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=msg,
                )
            )
            claimed = True
        elif "flipped page" in low:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="gesture_conflict",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=msg,
                )
            )
            claimed = True
        elif "same-page" in low and "refetch" in low:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="same_page_refetch",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=msg,
                )
            )
            claimed = True
        elif "0 opaque pixels" in low:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="empty_sticker",
                    metrics={"failed": 1.0},
                    zero_tolerance=False,
                    detail=msg,
                )
            )
            claimed = True
        elif "worker" in low and ("crash" in low or "error" in low or "circuit" in low):
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="worker_crash",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=msg,
                )
            )
            claimed = True
        elif "roi_border_clip" in low or "roi border clip" in low or "roiborderclip" in low:
            if not has_roi_border_clip:
                obs.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=case_id,
                        mode=mode,
                        category="roi_border_clip",
                        metrics={"roi_border_clip_pixels": 1.0},
                        zero_tolerance=True,
                        detail=msg,
                    )
                )
            claimed = True
        elif has_hollow and ("hollowcoreratio" in low or "coreopaqueratio" in low or "hollow core" in low):
            claimed = True
        elif has_area_overflow and ("pagearearatio" in low or "area ratio" in low):
            claimed = True
        elif has_center_low and ("centermaxalpha" in low or "center max alpha" in low):
            claimed = True
        elif has_corner_nonzero and "corner" in low and ("alpha" in low or "transparent" in low or "not" in low):
            claimed = True
        elif has_rim_dark_bleed and ("rimdarkbleed" in low or "rim_dark_bleed" in low or "rim dark bleed" in low):
            claimed = True
        elif has_contour_jaggedness and ("contourjaggedness" in low or "contour_jaggedness" in low or "contour jaggedness" in low):
            claimed = True

        if not claimed:
            obs.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode=mode,
                    category="sticker_metric_failure",
                    metrics={"failed": 1.0},
                    zero_tolerance=False,
                    detail=msg,
                )
            )

    if not obs and not bool(path_metrics.get("passed", True)):
        obs.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id=case_id,
                mode=mode,
                category="sticker_metric_failure",
                metrics={"failed": 1.0},
                zero_tolerance=False,
                detail="sticker marked failed without detailed reason",
            )
        )
    return obs


def extract_web_observations(
    report: dict[str, Any],
) -> tuple[list[FailureObservation], set[tuple[str, str, str, str]]]:
    browser = str(report.get("browser") or "chromium").strip().lower()
    observations: list[FailureObservation] = []
    scopes: set[tuple[str, str, str, str]] = set()

    # Global zero-tolerance checks
    page_errors = report.get("pageErrors") or []
    if page_errors:
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="runtime",
                category="page_error",
                metrics={"count": float(len(page_errors))},
                zero_tolerance=True,
                detail=f"{len(page_errors)} page error(s): {str(page_errors[0])[:160]}",
            )
        )

    raw_crashes = report.get("pageCrashes")
    page_crashes = len(raw_crashes) if isinstance(raw_crashes, list) else int(raw_crashes or 0)
    if page_crashes > 0:
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="runtime",
                category="page_crash",
                metrics={"count": float(page_crashes)},
                zero_tolerance=True,
                detail=f"pageCrashes={page_crashes} > 0",
            )
        )

    worker_errors = report.get("workerErrors") or []
    if worker_errors:
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="runtime",
                category="worker_crash",
                metrics={"count": float(len(worker_errors))},
                zero_tolerance=True,
                detail=f"{len(worker_errors)} worker error(s): {str(worker_errors[0])[:160]}",
            )
        )

    if bool(report.get("circuitBreakerTripped")):
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="runtime",
                category="circuit_breaker",
                metrics={"failed": 1.0},
                zero_tolerance=True,
                detail="Web bubble session circuit breaker tripped",
            )
        )

    same_page_refetches = int(report.get("samePageRefetches") or 0)
    if same_page_refetches > 0:
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="network",
                category="same_page_refetch",
                metrics={"count": float(same_page_refetches)},
                zero_tolerance=True,
                detail=f"samePageRefetches={same_page_refetches} > 0",
            )
        )

    wasm_fetches = int(report.get("wasmFetches") or 0)
    model_fetches = int(report.get("modelFetches") or 0)
    has_doc_tracking = (
        "documentLoads" in report
        or "maxWasmFetchesPerDoc" in report
        or "maxModelFetchesPerDoc" in report
    )
    if has_doc_tracking:
        doc_loads = max(1, int(report.get("documentLoads") or 1))
        max_wasm_doc = int(report.get("maxWasmFetchesPerDoc") or 0)
        max_model_doc = int(report.get("maxModelFetchesPerDoc") or 0)
        static_refetched = (
            max_wasm_doc > 1
            or max_model_doc > 1
            or wasm_fetches > doc_loads
            or model_fetches > doc_loads
        )
    else:
        doc_loads = 1
        max_wasm_doc = wasm_fetches
        max_model_doc = model_fetches
        static_refetched = wasm_fetches > 1 or model_fetches > 1
    if static_refetched:
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__global__",
                mode="network",
                category="static_asset_refetch",
                metrics={"wasm_fetches": float(wasm_fetches), "model_fetches": float(model_fetches)},
                zero_tolerance=True,
                detail=(
                    f"static asset refetched: wasmFetches={wasm_fetches}, modelFetches={model_fetches}, "
                    f"documentLoads={doc_loads}, maxPerDoc=({max_wasm_doc},{max_model_doc})"
                ),
            )
        )

    # Positive cases
    for entry in report.get("positiveResults") or []:
        if not isinstance(entry, dict):
            continue
        case_id = str(entry.get("id") or "unknown_case").strip()
        max_area = float(entry.get("maxPageAreaRatio") or 0.28)
        scopes.add(("web", browser, case_id, "tap"))
        scopes.add(("web", browser, case_id, "longPress"))
        scopes.add(("web", browser, case_id, "tap_vs_lp"))

        tap_m = entry.get("tap") or {}
        lp_m = entry.get("longPress") or {}
        observations.extend(
            _extract_web_path_observations(
                browser=browser, case_id=case_id, mode="tap", path_metrics=tap_m, max_page_area_ratio=max_area
            )
        )
        observations.extend(
            _extract_web_path_observations(
                browser=browser, case_id=case_id, mode="longPress", path_metrics=lp_m, max_page_area_ratio=max_area
            )
        )

        if bool(entry.get("consistencyFail")) and bool(tap_m.get("opened")) and bool(lp_m.get("opened")):
            adev = entry.get("tapVsLongPressAreaDev")
            ardev = entry.get("tapVsLongPressAspectDev")
            m: dict[str, float] = {}
            if _is_finite_number(adev):
                m["area_dev"] = round(float(adev), 4)
            if _is_finite_number(ardev):
                m["aspect_dev"] = round(float(ardev), 4)
            if not m:
                m["one_sided"] = 1.0
            observations.append(
                FailureObservation(
                    platform="web",
                    browser=browser,
                    case_id=case_id,
                    mode="tap_vs_lp",
                    category="tap_vs_lp_split",
                    metrics=m,
                    zero_tolerance=False,
                    detail=f"tap vs lp split: {m}",
                )
            )

        # Catch any case-level same-page refetch note
        for fmsg in entry.get("failures") or []:
            if "same-page" in str(fmsg).lower() and "refetch" in str(fmsg).lower():
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=case_id,
                        mode="network",
                        category="same_page_refetch",
                        metrics={"failed": 1.0},
                        zero_tolerance=True,
                        detail=str(fmsg),
                    )
                )

    # Conflict matrix C1-C6 (formal ratchet/baseline gate forbids skipping or omitting C1/C2/C3/C5)
    conflicts = report.get("conflicts") or {}
    if bool(conflicts.get("skipped")):
        observations.append(
            FailureObservation(
                platform="web",
                browser=browser,
                case_id="__conflicts__",
                mode="conflicts",
                category="conflicts_skipped",
                metrics={"failed": 1.0},
                zero_tolerance=True,
                detail="Web conflict matrix (C1-C6) was skipped; formal ratchet/baseline gate requires C1-C6",
            )
        )
    else:
        checks = conflicts.get("checks") if isinstance(conflicts.get("checks"), dict) else {}
        for cname in ("C1", "C2", "C3", "C5"):
            cdata = checks.get(cname)
            if not isinstance(cdata, dict) or not cdata:
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cname,
                        mode=cname,
                        category=f"conflict_{cname.lower()}",
                        metrics={"failed": 1.0},
                        zero_tolerance=True,
                        detail=f"Web conflict contract {cname} missing or empty in report",
                    )
                )
            elif not bool(cdata.get("passed")):
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cname,
                        mode=cname,
                        category=f"conflict_{cname.lower()}",
                        metrics={"failed": 1.0},
                        zero_tolerance=True,
                        detail=f"Web conflict contract {cname} failed",
                    )
                )

        # C4: Blank negative samples single click
        c4 = checks.get("C4") or {}
        for item in c4.get("details") or []:
            if not isinstance(item, dict):
                continue
            cid = str(item.get("caseId") or f"c4_{item.get('zone', 'unknown')}").strip()
            scopes.add(("web", browser, cid, "C4"))
            if bool(item.get("passed")):
                continue
            if int(item.get("samePageRefetches") or 0) > 0:
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C4",
                        category="same_page_refetch",
                        metrics={"count": float(item["samePageRefetches"])},
                        zero_tolerance=True,
                        detail=f"C4 {cid} triggered same-page refetch",
                    )
                )
            elif bool(item.get("popupOpened")):
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C4",
                        category="negative_false_positive",
                        metrics={"false_positive": 1.0},
                        zero_tolerance=False,
                        detail=f"C4 negative sample {cid} opened false-positive sticker",
                    )
                )
            elif (
                str(item.get("zone") or "") == "center"
                and not bool(item.get("overlayOpened"))
                and bool(item.get("pageUnchanged", True))
            ):
                # Stage-1 fast candidate detector falsely intercepted a center negative spot
                # (suppressing overlay toggle) while Stage-2 neural net cleanly rejected it.
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C4",
                        category="stage1_negative_intercept",
                        metrics={"false_positive": 1.0},
                        zero_tolerance=False,
                        detail=f"C4 center negative sample {cid} intercepted by Stage-1 false candidate (no popup, page unchanged)",
                    )
                )
            else:
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C4",
                        category="menu_conflict",
                        metrics={"failed": 1.0},
                        zero_tolerance=True,
                        detail=f"C4 gesture/menu contract failed without false popup on {cid}",
                    )
                )

        # C6: Negative samples long-press / right-click
        c6 = checks.get("C6") or {}
        for item in c6.get("details") or []:
            if not isinstance(item, dict):
                continue
            cid = str(item.get("caseId") or f"c6_{item.get('zone', 'unknown')}").strip()
            scopes.add(("web", browser, cid, "C6"))
            if bool(item.get("passed")):
                continue
            lp_d = item.get("longPress") or {}
            rc_d = item.get("rightClick") or {}
            same_sum = int(lp_d.get("samePageRefetches") or 0) + int(rc_d.get("samePageRefetches") or 0)
            if same_sum > 0:
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C6",
                        category="same_page_refetch",
                        metrics={"count": float(same_sum)},
                        zero_tolerance=True,
                        detail=f"C6 {cid} triggered same-page refetch",
                    )
                )
            elif bool(lp_d.get("fakePopupOpened")) or bool(rc_d.get("fakePopupOpened")):
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C6",
                        category="negative_false_positive",
                        metrics={"false_positive": 1.0},
                        zero_tolerance=False,
                        detail=f"C6 negative sample {cid} opened false-positive sticker",
                    )
                )
            elif (
                (bool(lp_d.get("contextMenuDefaultPrevented")) or bool(rc_d.get("contextMenuDefaultPrevented")))
                and bool(lp_d.get("pageUnchanged", True))
                and bool(rc_d.get("pageUnchanged", True))
                and bool(lp_d.get("overlayClosed", True))
                and bool(rc_d.get("overlayClosed", True))
            ):
                # Stage-1 fast candidate detector falsely called preventDefault() on contextmenu
                # for a negative sample while Stage-2 rejected it without popup/page-flip/overlay leak.
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C6",
                        category="stage1_negative_contextmenu_intercept",
                        metrics={"false_positive": 1.0},
                        zero_tolerance=False,
                        detail=f"C6 negative sample {cid} contextmenu intercepted by Stage-1 false candidate (no popup/page/overlay leak)",
                    )
                )
            else:
                observations.append(
                    FailureObservation(
                        platform="web",
                        browser=browser,
                        case_id=cid,
                        mode="C6",
                        category="menu_conflict",
                        metrics={"failed": 1.0},
                        zero_tolerance=True,
                        detail=f"C6 contextmenu/gesture contract failed on {cid} without false popup",
                    )
                )

    return _dedupe_observations(observations), scopes


def extract_android_observations(
    summary: dict[str, Any],
) -> tuple[list[FailureObservation], set[tuple[str, str, str, str]]]:
    browser = "kvm"
    observations: list[FailureObservation] = []
    scopes: set[tuple[str, str, str, str]] = set()

    if str(summary.get("status") or "").lower() == "skipped":
        return observations, scopes

    # Check logcat audit signals if present
    logcat = summary.get("logcat") or {}
    if isinstance(logcat, dict):
        for bad_key, cat in (
            ("fatalCount", "android_fatal"),
            ("crashCount", "android_crash"),
            ("anrCount", "android_anr"),
            ("oomCount", "android_oom"),
            ("circuitBreakerCount", "circuit_breaker"),
        ):
            if int(logcat.get(bad_key) or 0) > 0:
                observations.append(
                    FailureObservation(
                        platform="android",
                        browser=browser,
                        case_id="__logcat__",
                        mode="runtime",
                        category=cat,
                        metrics={"count": float(logcat[bad_key])},
                        zero_tolerance=True,
                        detail=f"Android logcat {bad_key}={logcat[bad_key]}",
                    )
                )

    mode_a = summary.get("modeA")
    mode_b = summary.get("modeB")

    # Fatal abort before Mode A/B completed
    if str(summary.get("status") or "").lower() == "failed" and not (isinstance(mode_a, dict) and isinstance(mode_b, dict)):
        err_text = str(summary.get("error") or "Android verification aborted")
        low = err_text.lower()
        if "anr" in low:
            cat = "android_anr"
        elif any(tok in low for tok in ("single-page", "menu", "chrome", "page actions", "control bar", "classic_card")):
            cat = "mode_b_menu" if "mode b" in low else ("mode_a_menu" if "mode a" in low else "menu_conflict")
        elif any(tok in low for tok in ("sigsegv", "fatal", "crash", "died", "pid")):
            cat = "android_crash"
        else:
            cat = "android_fatal"
        observations.append(
            FailureObservation(
                platform="android",
                browser=browser,
                case_id="__runtime__",
                mode="runtime",
                category=cat,
                metrics={"failed": 1.0},
                zero_tolerance=True,
                detail=err_text[:240],
            )
        )
        return _dedupe_observations(observations), scopes

    # Mode A cases & blank menu
    if isinstance(mode_a, dict):
        for item in mode_a.get("cases") or []:
            if not isinstance(item, dict):
                continue
            cid = str(item.get("caseId") or item.get("slot") or "mode_a_case").strip()
            scopes.add(("android", browser, cid, "mode_a"))
            if not bool(item.get("passed", True)):
                err = str(item.get("error") or "")
                low = err.lower()
                is_menu = any(tok in low for tok in ("menu", "chrome", "page actions", "dismiss", "flipped page"))
                observations.append(
                    FailureObservation(
                        platform="android",
                        browser=browser,
                        case_id=cid,
                        mode="mode_a",
                        category="mode_a_menu" if is_menu else "android_proto_miss",
                        metrics={"failed": 1.0} if is_menu else {"missed": 1.0},
                        zero_tolerance=is_menu,
                        detail=err or f"Mode A case {cid} failed",
                    )
                )
        blank_a = mode_a.get("blankLongPress")
        if isinstance(blank_a, dict) and not bool(blank_a.get("passed", True)):
            cid = str(blank_a.get("caseId") or "mode_a_blank").strip()
            observations.append(
                FailureObservation(
                    platform="android",
                    browser=browser,
                    case_id=cid,
                    mode="mode_a",
                    category="mode_a_menu",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=str(blank_a.get("error") or "Mode A blank long-press menu check failed"),
                )
            )

    # Mode B prototypes, classic card control bar, and blank woods
    if isinstance(mode_b, dict):
        for proto in mode_b.get("prototypes") or []:
            if not isinstance(proto, dict):
                continue
            cid = str(proto.get("caseId") or f"proto_{proto.get('index', 'x')}").strip()
            scopes.add(("android", browser, cid, "mode_b"))
            if bool(proto.get("passed", True)):
                continue
            err = str(proto.get("error") or "")
            low = err.lower()
            # In Android Mode B (long-press=bubble), when BubbleMicroUNet misses a hard
            # prototype bubble, Android intentionally falls back to opening the single-page
            # menu; that is a ratchetable model-accuracy miss (android_proto_miss), whereas
            # dismiss/collapse/page-flip/chrome/leaked-menu faults remain zero-tolerance.
            is_menu_or_gesture = any(
                tok in low
                for tok in (
                    "menu leaked",
                    "changed page",
                    "chrome",
                    "page actions",
                    "dismiss",
                    "collapsed",
                )
            )
            observations.append(
                FailureObservation(
                    platform="android",
                    browser=browser,
                    case_id=cid,
                    mode="mode_b",
                    category="mode_b_menu" if is_menu_or_gesture else "android_proto_miss",
                    metrics={"failed": 1.0} if is_menu_or_gesture else {"missed": 1.0},
                    zero_tolerance=is_menu_or_gesture,
                    detail=err or f"Mode B prototype {cid} failed",
                )
            )

        classic = mode_b.get("classicCardControlBar")
        if isinstance(classic, dict) and not bool(classic.get("passed", True)):
            cid = str(classic.get("caseId") or "classic_card").strip()
            observations.append(
                FailureObservation(
                    platform="android",
                    browser=browser,
                    case_id=cid,
                    mode="mode_b",
                    category="mode_b_menu",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=str(classic.get("error") or "Mode B classic card menu bar failed"),
                )
            )

        blank_b = mode_b.get("blankWoodsLongPress")
        if isinstance(blank_b, dict):
            cid = str(blank_b.get("caseId") or "blank_woods").strip()
            scopes.add(("android", browser, cid, "mode_b_blank"))
            if not bool(blank_b.get("passed", True)):
                false_cnt = int(blank_b.get("falseStickerCount") or 0)
                if false_cnt > 0 and bool(blank_b.get("pageActionsMenuOpened", False)) is False:
                    observations.append(
                        FailureObservation(
                            platform="android",
                            browser=browser,
                            case_id=cid,
                            mode="mode_b_blank",
                            category="mode_b_menu",
                            metrics={"false_positive": float(false_cnt)},
                            zero_tolerance=True,
                            detail=str(blank_b.get("error") or "Mode B blank-woods menu blocked by false sticker"),
                        )
                    )
                else:
                    observations.append(
                        FailureObservation(
                            platform="android",
                            browser=browser,
                            case_id=cid,
                            mode="mode_b_blank",
                            category="mode_b_menu",
                            metrics={"failed": 1.0},
                            zero_tolerance=True,
                            detail=str(blank_b.get("error") or "Mode B blank-woods single-page menu failed"),
                        )
                    )

    return _dedupe_observations(observations), scopes


def _dedupe_observations(observations: list[FailureObservation]) -> list[FailureObservation]:
    merged: dict[tuple[str, str, str, str, str], FailureObservation] = {}
    for obs in observations:
        prev = merged.get(obs.key)
        if prev is None:
            merged[obs.key] = obs
            continue
        combined_metrics = dict(prev.metrics)
        for k, v in obs.metrics.items():
            combined_metrics[k] = max(combined_metrics.get(k, float("-inf")), float(v))
        merged[obs.key] = FailureObservation(
            platform=obs.platform,
            browser=obs.browser,
            case_id=obs.case_id,
            mode=obs.mode,
            category=obs.category,
            metrics=combined_metrics,
            zero_tolerance=prev.zero_tolerance or obs.zero_tolerance,
            detail=prev.detail if prev.detail == obs.detail else f"{prev.detail}; {obs.detail}".strip("; "),
        )
    return list(merged.values())


# ---------------------------------------------------------------------------
# Core Ratchet Evaluation, One-Way Tightening & Baseline Initialization
# ---------------------------------------------------------------------------

def evaluate_ratchet(
    observations: list[FailureObservation],
    evaluated_scopes: set[tuple[str, str, str, str]],
    baseline_entries: list[LimitationEntry],
    *,
    baseline_path: str = "",
) -> RatchetEvaluation:
    baseline_map: dict[tuple[str, str, str, str, str], LimitationEntry] = {
        e.key: e for e in baseline_entries
    }
    observed_keys: set[tuple[str, str, str, str, str]] = {obs.key for obs in observations}

    zt_violations: list[FailureObservation] = []
    unlisted: list[FailureObservation] = []
    breaches: list[dict[str, Any]] = []
    ratcheted: list[dict[str, Any]] = []
    unmatched: list[FailureObservation] = []
    zt_scopes: set[tuple[str, str, str, str]] = set()
    breach_scopes: set[tuple[str, str, str, str]] = set()

    # Pass 1: Immutable zero-tolerance red lines FIRST, then exact 5-tuple baseline matching.
    for obs in observations:
        if obs.zero_tolerance or is_zero_tolerance_entry(obs.category, mode=obs.mode, case_id=obs.case_id):
            zt_violations.append(obs)
            zt_scopes.add(obs.scope_key)
            continue

        entry = baseline_map.get(obs.key)
        if entry is None:
            unmatched.append(obs)
            continue

        within, breach_reasons = check_metric_ceiling(obs.metrics, entry.max_metric_ceiling)
        if not within:
            breaches.append({
                "key": obs.key_str,
                "observed": obs.to_dict(),
                "max_metric_ceiling": entry.max_metric_ceiling,
                "reasons": breach_reasons,
            })
            breach_scopes.add(obs.scope_key)
        else:
            ratcheted.append({
                "key": obs.key_str,
                "observed": obs.to_dict(),
                "max_metric_ceiling": entry.max_metric_ceiling,
            })

    # Pass 2: Strict monotonic severity subsumption for unmatched non-zero-tolerance observations.
    # Neither Rule A nor Rule B can ever subsume a single-path (tap / longPress) failure, so any
    # unmatched tap/longPress observation is guaranteed to be an unlisted regression.
    bad_single_path_scopes: set[tuple[str, str, str, str]] = (
        zt_scopes
        | breach_scopes
        | {o.scope_key for o in unmatched if o.mode in ("tap", "longPress")}
    )
    narrowed_transitions: list[NarrowedTransition] = []
    subsumed_old_keys: set[tuple[str, str, str, str, str]] = set()

    for obs in unmatched:
        # Rule A: C6 negative_false_positive -> stage1_negative_contextmenu_intercept
        # (Stage-2 rejected the false candidate with zero popup/page/overlay leak).
        if obs.mode == "C6" and obs.category == "stage1_negative_contextmenu_intercept":
            old_key = (obs.platform, obs.browser, obs.case_id, "C6", "negative_false_positive")
            old = baseline_map.get(old_key)
            has_other_c6_bad = (
                obs.scope_key in zt_scopes
                or obs.scope_key in breach_scopes
                or any(o is not obs and o.scope_key == obs.scope_key for o in unmatched)
            )
            if (
                old is not None
                and old.key not in observed_keys
                and old.key not in subsumed_old_keys
                and not has_other_c6_bad
            ):
                narrowed_entry = LimitationEntry(
                    platform=obs.platform,
                    browser=obs.browser,
                    case_id=obs.case_id,
                    mode="C6",
                    category="stage1_negative_contextmenu_intercept",
                    max_metric_ceiling=compute_ceiling_for_metrics(obs.metrics),
                    baseline_metrics=dict(obs.metrics),
                    note=obs.detail[:160] if obs.detail else f"Narrowed from {old.key_str}",
                )
                subsumed_old_keys.add(old.key)
                narrowed_transitions.append(
                    NarrowedTransition(
                        old_entries=(old,),
                        new_entry=narrowed_entry,
                        rule="c6_false_positive_to_stage1_intercept",
                    )
                )
                ratcheted.append({
                    "key": obs.key_str,
                    "observed": obs.to_dict(),
                    "max_metric_ceiling": narrowed_entry.max_metric_ceiling,
                    "subsumed_from": old.key_str,
                })
                continue

        # Rule B: Fixing a pre-existing tap_sticker_timeout and/or lp_sticker_timeout unmasks
        # tap_vs_lp_split, provided neither tap nor longPress has any zero-tolerance, unlisted,
        # or ceiling-breach failure in the current run.
        if obs.mode == "tap_vs_lp" and obs.category == "tap_vs_lp_split":
            candidate_timeout_keys = (
                (obs.platform, obs.browser, obs.case_id, "tap", "tap_sticker_timeout"),
                (obs.platform, obs.browser, obs.case_id, "longPress", "lp_sticker_timeout"),
            )
            has_active_timeout = any(k in observed_keys for k in candidate_timeout_keys)
            subsumed_old = (
                []
                if has_active_timeout
                else [
                    baseline_map[k]
                    for k in candidate_timeout_keys
                    if k in baseline_map and k not in observed_keys and k not in subsumed_old_keys
                ]
            )
            tap_scope = (obs.platform, obs.browser, obs.case_id, "tap")
            lp_scope = (obs.platform, obs.browser, obs.case_id, "longPress")
            has_split_or_path_bad = (
                obs.scope_key in zt_scopes
                or obs.scope_key in breach_scopes
                or tap_scope in bad_single_path_scopes
                or lp_scope in bad_single_path_scopes
            )
            if subsumed_old and not has_split_or_path_bad:
                narrowed_entry = LimitationEntry(
                    platform=obs.platform,
                    browser=obs.browser,
                    case_id=obs.case_id,
                    mode="tap_vs_lp",
                    category="tap_vs_lp_split",
                    max_metric_ceiling=compute_ceiling_for_metrics(obs.metrics),
                    baseline_metrics=dict(obs.metrics),
                    note=(
                        obs.detail[:160]
                        if obs.detail
                        else f"Narrowed from {', '.join(e.key_str for e in subsumed_old)}"
                    ),
                )
                for oe in subsumed_old:
                    subsumed_old_keys.add(oe.key)
                narrowed_transitions.append(
                    NarrowedTransition(
                        old_entries=tuple(subsumed_old),
                        new_entry=narrowed_entry,
                        rule="timeout_fixed_unmasked_tap_vs_lp_split",
                    )
                )
                ratcheted.append({
                    "key": obs.key_str,
                    "observed": obs.to_dict(),
                    "max_metric_ceiling": narrowed_entry.max_metric_ceiling,
                    "subsumed_from": [e.key_str for e in subsumed_old],
                })
                continue

        unlisted.append(obs)

    failed_scopes: set[tuple[str, str, str, str]] = {obs.scope_key for obs in observations}
    tightenable: list[LimitationEntry] = []
    for entry in baseline_entries:
        if entry.key in subsumed_old_keys:
            continue
        if entry.scope_key not in evaluated_scopes or entry.key in observed_keys:
            continue
        if entry.scope_key in failed_scopes:
            continue
        if entry.mode == "tap_vs_lp":
            tap_scope = (entry.platform, entry.browser, entry.case_id, "tap")
            lp_scope = (entry.platform, entry.browser, entry.case_id, "longPress")
            if (
                tap_scope not in evaluated_scopes
                or lp_scope not in evaluated_scopes
                or tap_scope in failed_scopes
                or lp_scope in failed_scopes
            ):
                continue
        tightenable.append(entry)

    tighten_notices = [
        f"[RATCHET TIGHTEN] {entry.key_str} is now PASS! Run with --tighten-ratchet to lock in the gain."
        for entry in tightenable
    ] + [
        f"[RATCHET NARROW] {' + '.join(tr.old_keys)} -> {tr.new_entry.key_str} "
        f"(strict improvement; run with --tighten-ratchet to lock in the narrower ceiling)."
        for tr in narrowed_transitions
    ]

    if zt_violations or unlisted or breaches:
        verdict = "VERDICT: FAIL (REGRESSION)"
        passed = False
        exit_code = 1
    elif ratcheted:
        verdict = "VERDICT: PASS (RATCHETED)"
        passed = True
        exit_code = 0
    else:
        verdict = "VERDICT: PASS"
        passed = True
        exit_code = 0

    return RatchetEvaluation(
        verdict=verdict,
        passed=passed,
        exit_code=exit_code,
        baseline_path=baseline_path,
        zero_tolerance_violations=zt_violations,
        unlisted_regressions=unlisted,
        ceiling_breaches=breaches,
        ratcheted_known=ratcheted,
        tightenable_entries=tightenable,
        tighten_notices=tighten_notices,
        narrowed_transitions=narrowed_transitions,
    )


def tighten_baseline_entries(
    baseline_entries: list[LimitationEntry],
    tightenable_entries: list[LimitationEntry],
    replacements: list[NarrowedTransition] | None = None,
) -> list[LimitationEntry]:
    """One-way ratchet tightening: delete newly-PASS entries and narrow subsumed transitions."""
    drop_keys = {e.key for e in tightenable_entries}
    if not replacements:
        return [e for e in baseline_entries if e.key not in drop_keys]

    existing_keys = {e.key for e in baseline_entries}
    new_entries: list[LimitationEntry] = []
    seen_new_keys: set[tuple[str, str, str, str, str]] = set()
    for tr in replacements:
        if not tr.old_entries:
            raise RatchetConfigError("NarrowedTransition must reference at least one subsumed baseline entry")
        if is_zero_tolerance_entry(
            tr.new_entry.category,
            mode=tr.new_entry.mode,
            case_id=tr.new_entry.case_id,
        ):
            raise RatchetConfigError(
                f"Refusing to write zero-tolerance entry during ratchet narrowing: {tr.new_entry.key_str}"
            )
        matched_old = [oe for oe in tr.old_entries if oe.key in existing_keys]
        if not matched_old:
            raise RatchetConfigError(
                f"NarrowedTransition subsumed entry not found in baseline: {tr.old_keys}"
            )
        for oe in matched_old:
            drop_keys.add(oe.key)
        if tr.new_entry.key not in seen_new_keys:
            seen_new_keys.add(tr.new_entry.key)
            new_entries.append(tr.new_entry)

    kept = [e for e in baseline_entries if e.key not in drop_keys]
    kept_keys = {e.key for e in kept}
    deduped_new = [e for e in new_entries if e.key not in kept_keys]
    updated = sorted(kept + deduped_new, key=lambda x: x.key)
    if len(updated) > len(baseline_entries):
        raise RatchetConfigError(
            f"Ratchet tightening invariant violated: updated count {len(updated)} > baseline count {len(baseline_entries)}"
        )
    return updated


def init_baseline_from_observations(
    observations: list[FailureObservation],
    evaluated_scopes: set[tuple[str, str, str, str]],
    existing_entries: list[LimitationEntry] | None = None,
) -> list[LimitationEntry]:
    """Generate initial known_limitations.json entries; REFUSES if any zero-tolerance violation exists."""
    zt = [
        o for o in observations
        if o.zero_tolerance or is_zero_tolerance_entry(o.category, mode=o.mode, case_id=o.case_id)
    ]
    if zt:
        keys = ", ".join(o.key_str for o in zt[:5])
        raise RatchetConfigError(
            f"Refusing --init-ratchet-baseline: run contains {len(zt)} zero-tolerance red-line violation(s): {keys}"
        )

    preserved: list[LimitationEntry] = []
    if existing_entries:
        for entry in existing_entries:
            if entry.scope_key not in evaluated_scopes:
                preserved.append(entry)

    new_entries: list[LimitationEntry] = []
    for obs in observations:
        new_entries.append(
            LimitationEntry(
                platform=obs.platform,
                browser=obs.browser,
                case_id=obs.case_id,
                mode=obs.mode,
                category=obs.category,
                max_metric_ceiling=compute_ceiling_for_metrics(obs.metrics),
                baseline_metrics=dict(obs.metrics),
                note=obs.detail[:160] if obs.detail else "Initialized via --init-ratchet-baseline",
            )
        )
    return sorted(preserved + new_entries, key=lambda x: x.key)


def apply_ratchet_workflow(
    observations: list[FailureObservation],
    evaluated_scopes: set[tuple[str, str, str, str]],
    baseline_path: Path,
    *,
    tighten: bool = False,
    init_baseline: bool = False,
    commit: str = "",
) -> RatchetEvaluation:
    """Execute init, or load+validate+evaluate(+optional one-way tighten) against baseline_path."""
    if init_baseline:
        existing: list[LimitationEntry] = []
        if baseline_path.is_file():
            existing = load_baseline(baseline_path)
        entries = init_baseline_from_observations(observations, evaluated_scopes, existing_entries=existing)
        save_baseline_atomic(baseline_path, entries, commit=commit)
        ev = evaluate_ratchet(observations, evaluated_scopes, entries, baseline_path=str(baseline_path))
        ev.initialized_count = len(entries)
        return ev

    entries = load_baseline(baseline_path) if baseline_path.is_file() else []
    ev = evaluate_ratchet(observations, evaluated_scopes, entries, baseline_path=str(baseline_path))
    if tighten and ev.passed and ev.tightenable_entries and baseline_path.is_file() or (
        tighten and ev.passed and ev.narrowed_transitions and baseline_path.is_file()
    ):
        updated = tighten_baseline_entries(
            entries,
            ev.tightenable_entries,
            replacements=ev.narrowed_transitions,
        )
        assert len(updated) <= len(entries), (
            f"Ratchet tightening must never grow baseline ({len(updated)} > {len(entries)})"
        )
        save_baseline_atomic(baseline_path, updated, commit=commit)
        ev.tightened_count = len(ev.tightenable_entries)
        ev.narrowed_count = len(ev.narrowed_transitions)
    return ev


def format_ratchet_summary_text(ev: RatchetEvaluation) -> str:
    lines: list[str] = []
    for notice in ev.tighten_notices:
        lines.append(notice)
    if ev.tightened_count > 0:
        lines.append(
            f"[RATCHET TIGHTENED] Removed {ev.tightened_count} newly-PASS entry(ies) from {ev.baseline_path} (one-way delete-only)."
        )
    if ev.narrowed_count > 0:
        lines.append(
            f"[RATCHET NARROWED] Narrowed {ev.narrowed_count} subsumed entry(ies) in {ev.baseline_path} (one-way monotonic)."
        )
    if ev.initialized_count > 0:
        lines.append(
            f"[RATCHET INIT] Generated baseline with {ev.initialized_count} limitation(s) at {ev.baseline_path}."
        )
    lines.append(ev.verdict)
    lines.append(
        f"  zeroToleranceViolations={len(ev.zero_tolerance_violations)} | "
        f"unlistedRegressions={len(ev.unlisted_regressions)} | "
        f"ceilingBreaches={len(ev.ceiling_breaches)} | "
        f"ratchetedKnown={len(ev.ratcheted_known)} | "
        f"tightenable={len(ev.tightenable_entries)} | "
        f"narrowable={len(ev.narrowed_transitions)}"
    )
    for o in ev.zero_tolerance_violations:
        lines.append(f"  [ZERO-TOLERANCE FAIL] {o.key_str}: {o.detail}")
    for o in ev.unlisted_regressions:
        lines.append(f"  [NEW REGRESSION]      {o.key_str}: metrics={o.metrics} ({o.detail})")
    for b in ev.ceiling_breaches:
        lines.append(f"  [CEILING BREACH]      {b['key']}: {'; '.join(b['reasons'])}")
    for r in ev.ratcheted_known:
        sub_note = f" (subsumed_from={r['subsumed_from']})" if "subsumed_from" in r else ""
        lines.append(
            f"  [RATCHETED KNOWN]     {r['key']}: observed={r['observed']['metrics']} <= ceiling={r['max_metric_ceiling']}{sub_note}"
        )
    return "\n".join(lines)


def build_cli_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Evaluate 5A real-bubble reports against a ratchet baseline.")
    p.add_argument("--web-report", action="append", default=[], help="Path to Web results.json (repeatable)")
    p.add_argument("--android-report", action="append", default=[], help="Path to Android summary JSON (repeatable)")
    p.add_argument(
        "--missing-stage",
        action="append",
        default=[],
        help="Stage label that exited non-zero without producing a report JSON (hard zero-tolerance fail)",
    )
    p.add_argument("--baseline", required=True, help="Path to known_limitations.json")
    p.add_argument("--tighten-ratchet", action="store_true", help="One-way delete newly-PASS entries from baseline")
    p.add_argument("--init-ratchet-baseline", action="store_true", help="Initialize baseline from clean zero-tolerance run")
    p.add_argument("--commit", default="", help="Commit SHA stamp when writing baseline")
    p.add_argument("--out-json", default="", help="Optional path to write ratchet evaluation summary JSON")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_cli_parser()
    args = parser.parse_args(argv)

    all_obs: list[FailureObservation] = []
    all_scopes: set[tuple[str, str, str, str]] = set()

    for stage in args.missing_stage:
        all_obs.append(
            FailureObservation(
                platform="suite",
                browser=stage,
                case_id="__stage__",
                mode="runtime",
                category="stage_missing_report",
                metrics={"failed": 1.0},
                zero_tolerance=True,
                detail=f"Stage {stage} failed without producing a valid report JSON",
            )
        )

    for wp in args.web_report:
        p = Path(wp)
        if not p.is_file():
            all_obs.append(
                FailureObservation(
                    platform="web",
                    browser="unknown",
                    case_id="__report__",
                    mode="runtime",
                    category="stage_missing_report",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=f"Missing Web report file: {p}",
                )
            )
            continue
        data = json.loads(p.read_text(encoding="utf-8"))
        obs, scopes = extract_web_observations(data)
        all_obs.extend(obs)
        all_scopes.update(scopes)

    for ap in args.android_report:
        p = Path(ap)
        if not p.is_file():
            all_obs.append(
                FailureObservation(
                    platform="android",
                    browser="kvm",
                    case_id="__report__",
                    mode="runtime",
                    category="stage_missing_report",
                    metrics={"failed": 1.0},
                    zero_tolerance=True,
                    detail=f"Missing Android report file: {p}",
                )
            )
            continue
        data = json.loads(p.read_text(encoding="utf-8"))
        obs, scopes = extract_android_observations(data)
        all_obs.extend(obs)
        all_scopes.update(scopes)

    baseline_path = Path(args.baseline).expanduser().resolve()
    try:
        ev = apply_ratchet_workflow(
            _dedupe_observations(all_obs),
            all_scopes,
            baseline_path,
            tighten=args.tighten_ratchet,
            init_baseline=args.init_ratchet_baseline,
            commit=args.commit,
        )
    except RatchetConfigError as exc:
        print(f"[RATCHET CONFIG ERROR] {exc}", file=sys.stderr)
        if args.out_json:
            out_p = Path(args.out_json)
            out_p.parent.mkdir(parents=True, exist_ok=True)
            out_p.write_text(
                json.dumps(
                    {
                        "verdict": "VERDICT: FAIL (CONFIG_ERROR)",
                        "passed": False,
                        "exitCode": 1,
                        "baselinePath": str(baseline_path),
                        "error": str(exc),
                    },
                    ensure_ascii=False,
                    indent=2,
                )
                + "\n",
                encoding="utf-8",
            )
        return 1

    if args.out_json:
        out_p = Path(args.out_json)
        out_p.parent.mkdir(parents=True, exist_ok=True)
        out_p.write_text(json.dumps(ev.to_dict(), ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    summary_text = format_ratchet_summary_text(ev)
    stream = sys.stdout if ev.passed else sys.stderr
    print(summary_text, file=stream)
    return ev.exit_code


if __name__ == "__main__":
    raise SystemExit(main())
