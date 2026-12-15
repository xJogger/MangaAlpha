#!/usr/bin/env python3
"""
MangaAlpha v4.4.3 — BubbleMicroUNet v3 (Dynamic Arch-3 Dual-Head Sticker+Rim + Resolution-Invariant
Ch4 8-Conn / R8-a Enclosed-Kanji Escape + MS92 Dual-Branch GT + Uniflash/Spiky-Burst Race Suite)
Trainer & Bit-Exact .mabm v2/arch3 Exporter.

Supported v4.4.3 Colab 3-Track GPU Race configurations (all pure-Go/C++17/TS compatible):
  - Track-A (default): S=256, channels=(24,32,64,112,160), n_bot=3 d=(2,4,6), cr=32, out_ch=2 -> 385,128 B exact
  - Track-B          : S=320, channels=(24,32,64,112,160), n_bot=3 d=(2,4,6), cr=32, out_ch=2 -> 385,128 B exact
  - Track-C          : S=320, channels=(24,40,96,192,256), n_bot=4 d=(1,2,4,6), cr=32, out_ch=2

Dynamic 64-byte .mabm header contract (version=2, archId=3):
  - bytes[0..3]  : b"MABM"
  - bytes[4..7]  : version = 2 (uint32 LE)
  - bytes[8..11] : archId = 3 (uint32 LE)
  - bytes[12..15]: inputSize = S in {256, 320} (uint32 LE)
  - bytes[16..19]: weightCount (uint32 LE)
  - bytes[20..23]: biasCount (uint32 LE)
  - bytes[24..27]: payloadCrc32 over bytes[64..EOF) (uint32 LE)
  - bytes[28..43]: struct.pack("<8H", c0, c1, c2, c3, cb, n_bot, cr, out_channels)
  - bytes[44..63]: 20 zero reserved bytes

Academic dataset attributions (zero dataset redistribution; only trained weights are distributed):
  - Manga109-s: Aizawa-Yamasaki-Matsui Lab, The University of Tokyo (commercial 87-book subset).
  - MS92/MangaSegmentation: "Copyrighted by Minshan Xie", CVPR 2025.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import copy
import functools
import json
import math
import os
import random
import shutil
import struct
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile
import zlib
from collections import OrderedDict
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

import cv2
import numpy as np
from PIL import Image, ImageDraw, ImageFont
import torch
import torch.nn as nn
import torch.nn.functional as F
from torch.utils.data import DataLoader, Dataset

# ------------------------------------------------------------------------------
# 0. Runtime Paths, Dynamic v3 Arch Contract & Bit-Exact Math Helpers
# ------------------------------------------------------------------------------

SEED = 42
random.seed(SEED)
np.random.seed(SEED)
torch.manual_seed(SEED)
if torch.cuda.is_available():
    torch.cuda.manual_seed_all(SEED)
torch.backends.cudnn.benchmark = True


def _default_work_and_tmp_dirs() -> Tuple[Path, Path]:
    if Path("/kaggle/working").exists():
        return Path("/kaggle/working"), Path("/tmp/mangaalpha_bubble_train_v3")
    if Path("/content").exists():
        return Path("/content/bubble_train_out"), Path("/content/tmp_ma_bubble_v3")
    return Path("./bubble_train_out"), Path("/tmp/mangaalpha_bubble_train_v3")


WORK_DIR, TMP_DIR = _default_work_and_tmp_dirs()

# .mabm v2/arch3 contract constants (filename kept identical for static asset allowlist parity)
MABM_FILENAME = "bubble_micro_unet_v2.mabm"
MABM_VERSION = 2
MABM_ARCH_ID = 3
ALLOWED_INPUT_SIZES = (256, 320)
ALLOWED_N_BOT = (3, 4)
ALLOWED_OUT_CHANNELS = (1, 2)

# Track-A locked defaults
DEFAULT_INPUT_SIZE = 256
DEFAULT_CHANNELS = (24, 32, 64, 112, 160)
DEFAULT_N_BOT = 3
DEFAULT_REFINE_CH = 32
DEFAULT_OUT_CHANNELS = 2
DEFAULT_EPOCHS = 36

# Base 256-scale Channel-4 Hybrid Cavity-Aware Tap Prior constants (scaled by sRatio = S / 256.0)
TAP_SIGMA_NEAR_BASE = 14.0
TAP_SIGMA_FAR_BASE = 56.0
TAP_WEIGHT_NEAR = 0.28
TAP_WEIGHT_FAR = 0.42
TAP_WEIGHT_CAV = 0.30
CAV_PULL_ALPHA = 0.45
CAV_WHITE_LUMA_MIN = 192

SAMPLES_PER_EPOCH = int(os.environ.get("MA_SAMPLES_PER_EPOCH", "26000"))
NEG_SAMPLE_RATIO = float(os.environ.get("MA_NEG_SAMPLE_RATIO", "0.18"))
OOD_EMBLEM_RATIO_OF_NEG = float(os.environ.get("MA_OOD_EMBLEM_RATIO_OF_NEG", "0.28"))
PROCEDURAL_RATIO_OF_POS = float(os.environ.get("MA_PROCEDURAL_RATIO_OF_POS", "0.24"))
DUAL_TAP_PAIR_RATIO = float(os.environ.get("MA_DUAL_TAP_PAIR_RATIO", "0.55"))
ZH_SCANLATION_RATIO = float(os.environ.get("MA_ZH_SCANLATION_RATIO", "0.42"))
ENCLOSED_CHAR_TAP_RATIO = 0.20
NEG_EXCLUSION_MARGIN_PX = 36
LR = float(os.environ.get("MA_LR", "2.4e-3"))


def round_half_up(val: float) -> int:
    """Bit-exact C++/Python parity half-up rounding: int(floor(val + 0.5))."""
    return int(math.floor(float(val) + 0.5))


def odd_kernel_size(base: int, s_ratio: float) -> int:
    k = max(3, round_half_up(float(base) * float(s_ratio)))
    if k % 2 == 0:
        k += 1
    return k


@functools.lru_cache(maxsize=64)
def ellipse_kernel(base: int, s_ratio_q: int) -> np.ndarray:
    sz = odd_kernel_size(base, s_ratio_q / 1000.0)
    return cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (sz, sz))


def get_ellipse_kernel(base: int, s_ratio: float) -> np.ndarray:
    return ellipse_kernel(base, round_half_up(s_ratio * 1000.0))


@functools.lru_cache(maxsize=16)
def get_grid_xy(size: int) -> Tuple[np.ndarray, np.ndarray]:
    yy, xx = np.meshgrid(
        np.arange(size, dtype=np.float32),
        np.arange(size, dtype=np.float32),
        indexing="ij",
    )
    return xx, yy


@functools.lru_cache(maxsize=16)
def get_square_ones_kernel(radius: int) -> np.ndarray:
    side = 2 * max(1, int(radius)) + 1
    return np.ones((side, side), dtype=np.uint8)


def bot_dilations_for_n_bot(n_bot: int) -> Tuple[int, ...]:
    if n_bot == 3:
        return (2, 4, 6)
    if n_bot == 4:
        return (1, 2, 4, 6)
    raise ValueError(f"Unsupported n_bot={n_bot}; allowed={ALLOWED_N_BOT}")


def validate_arch3_spec(
    input_size: int,
    c0: int,
    c1: int,
    c2: int,
    c3: int,
    cb: int,
    n_bot: int,
    cr: int,
    out_channels: int,
) -> None:
    if input_size not in ALLOWED_INPUT_SIZES:
        raise ValueError(f"Invalid input_size={input_size}; allowed={ALLOWED_INPUT_SIZES}")
    for name, val in (("c0", c0), ("c1", c1), ("c2", c2), ("c3", c3), ("cb", cb), ("cr", cr)):
        if not isinstance(val, int) or val <= 0 or (val % 2) != 0 or val > 1024:
            raise ValueError(f"Invalid channel {name}={val}; must be positive even int <= 1024")
    if n_bot not in ALLOWED_N_BOT:
        raise ValueError(f"Invalid n_bot={n_bot}; allowed={ALLOWED_N_BOT}")
    if out_channels not in ALLOWED_OUT_CHANNELS:
        raise ValueError(f"Invalid out_channels={out_channels}; allowed={ALLOWED_OUT_CHANNELS}")


def compute_arch3_param_counts(
    c0: int,
    c1: int,
    c2: int,
    c3: int,
    cb: int,
    n_bot: int,
    cr: int,
    out_channels: int,
) -> Tuple[int, int, int]:
    """
    Exact dynamic weightCount, biasCount, and total .mabm file bytes for BubbleMicroUNetV3 (archId=3).
    Track-A (24,32,64,112,160), n_bot=3, cr=32, out_channels=2 => (186608, 2962, 385128).
    """
    validate_arch3_spec(256, c0, c1, c2, c3, cb, n_bot, cr, out_channels)

    def ds_conv_wb(ic: int, oc: int) -> Tuple[int, int]:
        return ic * (9 + oc), ic + oc

    def ds_res_wb(ch: int) -> Tuple[int, int]:
        return ch * (9 + ch), 2 * ch

    w = 0
    b = 0

    # 1. enc0: Conv2d(4->c0, 3x3) + DSResBlock(c0, d=1)
    w += 4 * c0 * 9
    b += c0
    dw, db = ds_res_wb(c0)
    w += dw
    b += db

    # 2..4. enc1..enc3: DSConvBlock + DSResBlock
    for ic, oc in ((c0, c1), (c1, c2), (c2, c3)):
        dw, db = ds_conv_wb(ic, oc)
        w += dw
        b += db
        dw, db = ds_res_wb(oc)
        w += dw
        b += db

    # 5. bot: down4 + n_bot * DSResBlock(cb)
    dw, db = ds_conv_wb(c3, cb)
    w += dw
    b += db
    dw, db = ds_res_wb(cb)
    w += n_bot * dw
    b += n_bot * db

    # 6..8. decoder: dec3, dec2, dec1
    for ic, oc in ((cb + c3, c3), (c3 + c2, c2), (c2 + c1, c1)):
        dw, db = ds_conv_wb(ic, oc)
        w += dw
        b += db

    # 9. refine: Conv2d(c1+c0+4 -> cr, 1x1) + DSResBlock(cr, d=1) + DSResBlock(cr, d=2)
    w += (c1 + c0 + 4) * cr
    b += cr
    dw, db = ds_res_wb(cr)
    w += 2 * dw
    b += 2 * db

    # 10. head: Conv2d(cr -> out_channels, 1x1, bias=True)
    w += cr * out_channels
    b += out_channels

    size_bytes = 64 + w * 2 + b * 4
    return w, b, size_bytes


@dataclass(frozen=True)
class Arch3Spec:
    input_size: int = DEFAULT_INPUT_SIZE
    c0: int = DEFAULT_CHANNELS[0]
    c1: int = DEFAULT_CHANNELS[1]
    c2: int = DEFAULT_CHANNELS[2]
    c3: int = DEFAULT_CHANNELS[3]
    cb: int = DEFAULT_CHANNELS[4]
    n_bot: int = DEFAULT_N_BOT
    cr: int = DEFAULT_REFINE_CH
    out_channels: int = DEFAULT_OUT_CHANNELS

    def __post_init__(self) -> None:
        validate_arch3_spec(
            self.input_size, self.c0, self.c1, self.c2, self.c3, self.cb, self.n_bot, self.cr, self.out_channels
        )

    @property
    def channels(self) -> Tuple[int, int, int, int, int]:
        return (self.c0, self.c1, self.c2, self.c3, self.cb)

    @property
    def bot_dilations(self) -> Tuple[int, ...]:
        return bot_dilations_for_n_bot(self.n_bot)

    @property
    def s_ratio(self) -> float:
        return float(self.input_size) / 256.0

    def param_counts(self) -> Tuple[int, int, int]:
        return compute_arch3_param_counts(
            self.c0, self.c1, self.c2, self.c3, self.cb, self.n_bot, self.cr, self.out_channels
        )

    def to_header_dict(self) -> Dict[str, int]:
        return {
            "c0": int(self.c0),
            "c1": int(self.c1),
            "c2": int(self.c2),
            "c3": int(self.c3),
            "cb": int(self.cb),
            "nBot": int(self.n_bot),
            "cr": int(self.cr),
            "outChannels": int(self.out_channels),
        }


def parse_channels_csv(spec_str: str) -> Tuple[int, int, int, int, int]:
    parts = [p.strip() for p in spec_str.split(",") if p.strip()]
    if len(parts) != 5:
        raise ValueError(f"--channels must have 5 comma-separated even ints, got: {spec_str!r}")
    vals = tuple(int(p) for p in parts)
    for v in vals:
        if v <= 0 or (v % 2) != 0 or v > 1024:
            raise ValueError(f"Every channel in --channels must be a positive even int <= 1024, got: {vals}")
    return vals  # type: ignore[return-value]


# ------------------------------------------------------------------------------
# 0b. Channel-4 v3: Resolution-Invariant Hybrid Cavity Prior + 8-Conn + R8-a
# ------------------------------------------------------------------------------

def _is_panel_wide_cavity_leak(
    comp_mask: np.ndarray,
    area: int,
    min_x: int,
    max_x: int,
    min_y: int,
    max_y: int,
    S: int,
) -> bool:
    """
    Surgery A: Panel-wide broken-outline cavity leak circuit breaker.
    Bit-exact parity with C++17 `isPanelWideCavityLeak` in `bubbleBuildMicroUNetInputRgbaV4`.
    """
    cav_box_w = max_x - min_x + 1
    cav_box_h = max_y - min_y + 1
    cav_fill_ratio = float(np.float32(area) / np.float32(max(1, cav_box_w * cav_box_h)))

    sub = comp_mask[min_y : max_y + 1, min_x : max_x + 1] != 0
    left_zero = np.ones_like(sub, dtype=bool)
    if min_x > 0:
        left_zero[:, 0] = comp_mask[min_y : max_y + 1, min_x - 1] == 0
    if cav_box_w > 1:
        left_zero[:, 1:] = ~sub[:, :-1]

    right_zero = np.ones_like(sub, dtype=bool)
    if max_x + 1 < S:
        right_zero[:, -1] = comp_mask[min_y : max_y + 1, max_x + 1] == 0
    if cav_box_w > 1:
        right_zero[:, :-1] = ~sub[:, 1:]

    up_zero = np.ones_like(sub, dtype=bool)
    if min_y > 0:
        up_zero[0, :] = comp_mask[min_y - 1, min_x : max_x + 1] == 0
    if cav_box_h > 1:
        up_zero[1:, :] = ~sub[:-1, :]

    down_zero = np.ones_like(sub, dtype=bool)
    if max_y + 1 < S:
        down_zero[-1, :] = comp_mask[max_y + 1, min_x : max_x + 1] == 0
    if cav_box_h > 1:
        down_zero[:-1, :] = ~sub[1:, :]

    cav_perim = int((sub & (left_zero | right_zero | up_zero | down_zero)).sum())
    if cav_perim > 0:
        pi_f = np.float32(3.14159265358979323846)
        area_f = np.float32(area)
        perim_f = np.float32(cav_perim)
        cav_compactness = float((np.float32(4.0) * pi_f * area_f) / (perim_f * perim_f))
    else:
        cav_compactness = 0.0

    plane_n = S * S
    if cav_box_w * 100 >= S * 78 and cav_box_h * 100 >= S * 55 and cav_fill_ratio < float(np.float32(0.52)):
        return True
    if area * 100 >= plane_n * 38 and cav_compactness < float(np.float32(0.085)):
        return True
    if cav_compactness < float(np.float32(0.055)):
        return True
    return False


def compute_hybrid_cavity_tap_map(
    rgb: np.ndarray,
    tx: float,
    ty: float,
    grid_x: Optional[np.ndarray] = None,
    grid_y: Optional[np.ndarray] = None,
    invert_luma: bool = False,
    return_debug: bool = False,
) -> Any:
    """
    Bit-exact v3 Channel-4 Hybrid Cavity-Aware Tap Prior (resolution-invariant via sRatio = S / 256.0):
      1. Integer BT.709-like luma: (54*r + 183*g + 19*b + 128) >> 8, white = (luma >= 192).
      2. 1px 4-neighbor pre-erosion on interior [1..S-2] -> whiteCore (border ring preserves white[]).
         Seals 1-2px 45-deg antialiased black lines into a 3-diagonal barrier (0 px leak under 8-conn).
      3. Seed at floor(tap + 0.5) or strictly nearest whiteCore within seedR = floor(12 * sRatio + 0.5)
         (row-major tie-break).
      4. 8-connected component on whiteCore (preserves 3-4px 45-deg diagonal narrow white necks).
      5. R8-a enclosed-kanji parent-cavity escape:
         When 1 <= areaCore <= floor(1024*sRatio^2 + 0.5) and boxW, boxH <= floor(56*sRatio + 0.5),
         inspect all other 8-conn whiteCore labels inside expanded window pad = floor(5*sRatio + 0.5);
         pick largest parent with parentArea > 2*areaCore,
         floor(96*sRatio^2 + 0.5) <= parentArea <= floor(44000*sRatio^2 + 0.5),
         !parentSpansLR && !parentSpansTB, and >= 3 surrounding sides (pMinX<minX, pMaxX>maxX,
         pMinY<minY, pMaxY>maxY).
      6. Valid cavity guard: floor(48*sRatio^2 + 0.5) <= areaCore <= floor(44000*sRatio^2 + 0.5)
         and !spansLR && !spansTB (border check min<=1 && max>=S-2).
      7. Valid cavity: mean=(sum/area in f64 -> f32), eff=0.55*tap + 0.45*mean,
         cavHint = square dilation of radius dilR = floor(2*sRatio + 0.5) (256->5x5, 320->7x7).
      8. chT = 0.28*exp(-d2Tap/(2*(14*sRatio)^2)) + 0.42*exp(-d2Eff/(2*(56*sRatio)^2)) + (cavHint ? 0.30 : 0.0).
    """
    h, w = int(rgb.shape[0]), int(rgb.shape[1])
    if h != w:
        raise ValueError(f"Expected square RGB input, got {rgb.shape}")
    S = h
    s_ratio = float(S) / 256.0
    s_ratio2 = s_ratio * s_ratio

    if grid_x is None or grid_y is None:
        gx, gy = get_grid_xy(S)
    else:
        gx, gy = grid_x, grid_y

    r = rgb[:, :, 0].astype(np.int32)
    g = rgb[:, :, 1].astype(np.int32)
    b = rgb[:, :, 2].astype(np.int32)
    if invert_luma:
        r = 255 - r
        g = 255 - g
        b = 255 - b
    luma = (54 * r + 183 * g + 19 * b + 128) >> 8
    white = (luma >= CAV_WHITE_LUMA_MIN).astype(np.uint8)

    white_core = white.copy()
    white_core[1:S - 1, 1:S - 1] = (
        white[1:S - 1, 1:S - 1]
        & white[1:S - 1, 0:S - 2]
        & white[1:S - 1, 2:S]
        & white[0:S - 2, 1:S - 1]
        & white[2:S, 1:S - 1]
    )

    tx_f = np.float32(tx)
    ty_f = np.float32(ty)
    itx = max(0, min(S - 1, round_half_up(float(tx_f))))
    ity = max(0, min(S - 1, round_half_up(float(ty_f))))
    seed_r = round_half_up(12.0 * s_ratio)

    found = False
    sx, sy = itx, ity
    if white_core[ity, itx] == 1:
        found = True
    else:
        y0s, y1s = max(0, ity - seed_r), min(S - 1, ity + seed_r) + 1
        x0s, x1s = max(0, itx - seed_r), min(S - 1, itx + seed_r) + 1
        sub = white_core[y0s:y1s, x0s:x1s]
        pys, pxs = np.where(sub > 0)
        if len(pxs) > 0:
            dx_s = (pxs + x0s) - itx
            dy_s = (pys + y0s) - ity
            d2_s = dx_s * dx_s + dy_s * dy_s
            best_i = int(np.argmin(d2_s))
            sx = int(pxs[best_i] + x0s)
            sy = int(pys[best_i] + y0s)
            found = True

    valid_cavity = False
    escaped_parent = False
    cx_eff = tx_f
    cy_eff = ty_f
    cav_hint: Optional[np.ndarray] = None

    min_valid_area = round_half_up(48.0 * s_ratio2)
    max_valid_area = round_half_up(44000.0 * s_ratio2)
    max_enclosed_area = round_half_up(1024.0 * s_ratio2)
    max_enclosed_dim = round_half_up(56.0 * s_ratio)
    min_parent_area = round_half_up(96.0 * s_ratio2)
    escape_pad = round_half_up(5.0 * s_ratio)
    dil_r = round_half_up(2.0 * s_ratio)

    if found:
        num_labels, labels, stats, _centroids = cv2.connectedComponentsWithStats(white_core, connectivity=8)
        lbl = int(labels[sy, sx])
        if lbl > 0 and lbl < num_labels:
            area_core = int(stats[lbl, cv2.CC_STAT_AREA])
            min_x = int(stats[lbl, cv2.CC_STAT_LEFT])
            min_y = int(stats[lbl, cv2.CC_STAT_TOP])
            box_w = int(stats[lbl, cv2.CC_STAT_WIDTH])
            box_h = int(stats[lbl, cv2.CC_STAT_HEIGHT])
            max_x = min_x + box_w - 1
            max_y = min_y + box_h - 1

            # R8-a: Enclosed-kanji parent-cavity escape (e.g., 回/国/园/因/固/四/口/日/目)
            if 1 <= area_core <= max_enclosed_area and box_w <= max_enclosed_dim and box_h <= max_enclosed_dim:
                wx0 = max(0, min_x - escape_pad)
                wx1 = min(S - 1, max_x + escape_pad)
                wy0 = max(0, min_y - escape_pad)
                wy1 = min(S - 1, max_y + escape_pad)
                win = labels[wy0:wy1 + 1, wx0:wx1 + 1]
                cand_labels = np.unique(win)
                best_parent_lbl = 0
                best_parent_area = 0
                for cand_raw in cand_labels:
                    cand = int(cand_raw)
                    if cand <= 0 or cand == lbl:
                        continue
                    p_area = int(stats[cand, cv2.CC_STAT_AREA])
                    if p_area <= 2 * area_core:
                        continue
                    if p_area < min_parent_area or p_area > max_valid_area:
                        continue
                    p_min_x = int(stats[cand, cv2.CC_STAT_LEFT])
                    p_min_y = int(stats[cand, cv2.CC_STAT_TOP])
                    p_max_x = p_min_x + int(stats[cand, cv2.CC_STAT_WIDTH]) - 1
                    p_max_y = p_min_y + int(stats[cand, cv2.CC_STAT_HEIGHT]) - 1
                    p_spans_lr = (p_min_x <= 1 and p_max_x >= S - 2)
                    p_spans_tb = (p_min_y <= 1 and p_max_y >= S - 2)
                    if p_spans_lr or p_spans_tb:
                        continue
                    surround_sides = (
                        int(p_min_x < min_x)
                        + int(p_max_x > max_x)
                        + int(p_min_y < min_y)
                        + int(p_max_y > max_y)
                    )
                    if surround_sides >= 3 and p_area > best_parent_area:
                        cand_mask = (labels == cand).astype(np.uint8)
                        if _is_panel_wide_cavity_leak(cand_mask, p_area, p_min_x, p_max_x, p_min_y, p_max_y, S):
                            continue
                        best_parent_area = p_area
                        best_parent_lbl = cand

                if best_parent_lbl > 0:
                    lbl = best_parent_lbl
                    area_core = int(stats[lbl, cv2.CC_STAT_AREA])
                    min_x = int(stats[lbl, cv2.CC_STAT_LEFT])
                    min_y = int(stats[lbl, cv2.CC_STAT_TOP])
                    max_x = min_x + int(stats[lbl, cv2.CC_STAT_WIDTH]) - 1
                    max_y = min_y + int(stats[lbl, cv2.CC_STAT_HEIGHT]) - 1
                    escaped_parent = True

            if min_valid_area <= area_core <= max_valid_area:
                spans_lr = (min_x <= 1 and max_x >= S - 2)
                spans_tb = (min_y <= 1 and max_y >= S - 2)
                if not spans_lr and not spans_tb:
                    comp_core = (labels == lbl).astype(np.uint8)
                    if not _is_panel_wide_cavity_leak(comp_core, area_core, min_x, max_x, min_y, max_y, S):
                        ys, xs = np.where(comp_core > 0)
                        valid_cavity = True
                        sum_x = int(xs.sum())
                        sum_y = int(ys.sum())
                        mean_x = np.float32(float(sum_x) / float(area_core))
                        mean_y = np.float32(float(sum_y) / float(area_core))
                        cx_eff = np.float32(np.float32(1.0 - CAV_PULL_ALPHA) * tx_f + np.float32(CAV_PULL_ALPHA) * mean_x)
                        cy_eff = np.float32(np.float32(1.0 - CAV_PULL_ALPHA) * ty_f + np.float32(CAV_PULL_ALPHA) * mean_y)
                        cav_hint = cv2.dilate(
                            comp_core,
                            get_square_ones_kernel(dil_r),
                            borderType=cv2.BORDER_CONSTANT,
                            borderValue=0,
                        )

    dx_t = gx - tx_f
    dy_t = gy - ty_f
    d2_tap = dx_t * dx_t + dy_t * dy_t
    dx_e = gx - cx_eff
    dy_e = gy - cy_eff
    d2_eff = dx_e * dx_e + dy_e * dy_e

    sigma_near = np.float32(TAP_SIGMA_NEAR_BASE * s_ratio)
    sigma_far = np.float32(TAP_SIGMA_FAR_BASE * s_ratio)
    denom_near = np.float32(2.0) * sigma_near * sigma_near
    denom_far = np.float32(2.0) * sigma_far * sigma_far

    g_near = np.exp((-d2_tap) / denom_near).astype(np.float32)
    g_far = np.exp((-d2_eff) / denom_far).astype(np.float32)
    out = (np.float32(TAP_WEIGHT_NEAR) * g_near + np.float32(TAP_WEIGHT_FAR) * g_far).astype(np.float32)
    if cav_hint is not None:
        out = (out + np.where(cav_hint > 0, np.float32(TAP_WEIGHT_CAV), np.float32(0.0))).astype(np.float32)

    if return_debug:
        return (
            out,
            valid_cavity,
            (cav_hint if cav_hint is not None else np.zeros((S, S), dtype=np.uint8)),
            float(cx_eff),
            float(cy_eff),
            escaped_parent,
        )
    return out


def compute_hybrid_cavity_tap_map_256(
    rgb: np.ndarray,
    tx: float,
    ty: float,
    grid_x: Optional[np.ndarray] = None,
    grid_y: Optional[np.ndarray] = None,
    invert_luma: bool = False,
    return_debug: bool = False,
) -> Any:
    """Backward-compatible alias forwarding directly to resolution-invariant compute_hybrid_cavity_tap_map."""
    return compute_hybrid_cavity_tap_map(
        rgb, tx, ty, grid_x=grid_x, grid_y=grid_y, invert_luma=invert_luma, return_debug=return_debug
    )


@functools.lru_cache(maxsize=256)
def load_cached_font(font_path_str: str, font_px: int) -> ImageFont.FreeTypeFont:
    return ImageFont.truetype(font_path_str, font_px)


def load_hf_token() -> str:
    """Load HF token from ephemeral Colab file (read-and-unlink), Kaggle dataset mount, env var, or Kaggle Secrets. Never prints it."""
    colab_secret = Path("/content/.hf_token")
    if colab_secret.is_file():
        tok = colab_secret.read_text(encoding="utf-8").strip()
        colab_secret.unlink(missing_ok=True)
        if tok:
            print(f"[AUTH] Loaded & unlinked ephemeral Colab HF credential ({len(tok)} chars).", flush=True)
            return tok

    candidates = [
        Path("/kaggle/input/ma-ephemeral-hf-auth/hf_token.txt"),
    ]
    kaggle_input = Path("/kaggle/input")
    if kaggle_input.exists():
        for p in sorted(kaggle_input.rglob("hf_token.txt")):
            if p not in candidates:
                candidates.append(p)
    for path in candidates:
        if path.is_file():
            tok = path.read_text(encoding="utf-8").strip()
            if tok:
                print(f"[AUTH] Loaded HF credential from mounted dataset ({path.name}, {len(tok)} chars).", flush=True)
                return tok
    env_tok = os.environ.get("HF_TOKEN", "").strip()
    if env_tok:
        print(f"[AUTH] Loaded HF credential from HF_TOKEN env ({len(env_tok)} chars).", flush=True)
        return env_tok
    try:
        from kaggle_secrets import UserSecretsClient  # type: ignore
        sec = UserSecretsClient().get_secret("HF_TOKEN").strip()
        if sec:
            print(f"[AUTH] Loaded HF credential from Kaggle Secrets ({len(sec)} chars).", flush=True)
            return sec
    except Exception:
        pass
    raise RuntimeError("HF credential not found in /content/.hf_token, /kaggle/input/*/hf_token.txt, HF_TOKEN, or Kaggle Secrets")


# ------------------------------------------------------------------------------
# 1. Dynamic Parameterized BubbleMicroUNetV3 (version=2, arch=3, outChannels=1|2)
# ------------------------------------------------------------------------------

class DSConvBlock(nn.Module):
    """Depthwise 3x3 + BN + SiLU -> Pointwise 1x1 + BN + SiLU (BN folded at export)."""
    def __init__(self, in_ch: int, out_ch: int, stride: int = 1):
        super().__init__()
        self.dw = nn.Conv2d(in_ch, in_ch, 3, stride=stride, padding=1, groups=in_ch, bias=False)
        self.dw_bn = nn.BatchNorm2d(in_ch)
        self.pw = nn.Conv2d(in_ch, out_ch, 1, stride=1, padding=0, bias=False)
        self.pw_bn = nn.BatchNorm2d(out_ch)
        self.act = nn.SiLU(inplace=True)

    def forward(self, x: torch.Tensor) -> torch.Tensor:
        y = self.act(self.dw_bn(self.dw(x)))
        return self.act(self.pw_bn(self.pw(y)))


class DSResBlock(nn.Module):
    """
    Depthwise 3x3(dilation=d, padding=d) + BN + SiLU -> Pointwise 1x1 + BN (LINEAR) -> SiLU(x + h).
    Exact residual activation order locked across Python / C++17 / TypeScript.
    """
    def __init__(self, ch: int, dilation: int = 1):
        super().__init__()
        self.dilation = int(dilation)
        self.dw = nn.Conv2d(ch, ch, 3, stride=1, padding=self.dilation, dilation=self.dilation, groups=ch, bias=False)
        self.dw_bn = nn.BatchNorm2d(ch)
        self.pw = nn.Conv2d(ch, ch, 1, stride=1, padding=0, bias=False)
        self.pw_bn = nn.BatchNorm2d(ch)
        self.act = nn.SiLU(inplace=True)

    def forward(self, x: torch.Tensor) -> torch.Tensor:
        y = self.act(self.dw_bn(self.dw(x)))
        h = self.pw_bn(self.pw(y))
        return F.silu(x + h)


class BubbleMicroUNetV3(nn.Module):
    """
    Dynamic Parameterized BubbleMicroUNetV3 (version=2, arch=3):
      - Input : [B, 4, S, S] float32 in [0, 1] -> (R, G, B, HybridCavityTapMapV3), S in {256, 320}
      - Output: logits [B, out_channels, S, S] (ch0=logits_sticker, ch1=logits_rim when out_channels==2)
                plus training-only aux_boundary_logits [B, 1, S, S] when return_aux=True.
    """
    def __init__(self, spec: Optional[Arch3Spec] = None):
        super().__init__()
        self.spec = spec if spec is not None else Arch3Spec()
        c0, c1, c2, c3, cb = self.spec.channels
        cr = self.spec.cr
        out_ch = self.spec.out_channels
        self.act = nn.SiLU(inplace=True)

        # 1. enc0 (S x S): Conv3x3(4->c0, s=1) + BN + SiLU -> DSResBlock(c0, d=1)
        self.enc0_conv = nn.Conv2d(4, c0, 3, stride=1, padding=1, bias=False)
        self.enc0_bn = nn.BatchNorm2d(c0)
        self.enc0_res = DSResBlock(c0, dilation=1)

        # 2. enc1 (S/2): DSConv(c0->c1, s=2) -> DSResBlock(c1, d=1)
        self.down1 = DSConvBlock(c0, c1, stride=2)
        self.enc1_res = DSResBlock(c1, dilation=1)

        # 3. enc2 (S/4): DSConv(c1->c2, s=2) -> DSResBlock(c2, d=1)
        self.down2 = DSConvBlock(c1, c2, stride=2)
        self.enc2_res = DSResBlock(c2, dilation=1)

        # 4. enc3 (S/8): DSConv(c2->c3, s=2) -> DSResBlock(c3, d=1)
        self.down3 = DSConvBlock(c2, c3, stride=2)
        self.enc3_res = DSResBlock(c3, dilation=1)

        # 5. bot (S/16): DSConv(c3->cb, s=2) -> bot_blocks (d=(2,4,6) for n_bot=3, d=(1,2,4,6) for n_bot=4)
        self.down4 = DSConvBlock(c3, cb, stride=2)
        self.bot_blocks = nn.ModuleList([DSResBlock(cb, dilation=d) for d in self.spec.bot_dilations])

        # 6..8. Decoder stages
        self.dec3 = DSConvBlock(cb + c3, c3, stride=1)
        self.dec2 = DSConvBlock(c3 + c2, c2, stride=1)
        self.dec1 = DSConvBlock(c2 + c1, c1, stride=1)

        # 9. refine (S x S): PWConv1x1(c1+c0+4 -> cr) + BN + SiLU -> DSResBlock(cr, d=1) -> DSResBlock(cr, d=2)
        self.refine_proj = nn.Conv2d(c1 + c0 + 4, cr, 1, stride=1, padding=0, bias=False)
        self.refine_proj_bn = nn.BatchNorm2d(cr)
        self.refine_res1 = DSResBlock(cr, dilation=1)
        self.refine_res2 = DSResBlock(cr, dilation=2)

        # 10. head (S x S): Conv1x1(cr -> out_channels, bias=True)
        self.head = nn.Conv2d(cr, out_ch, 1, stride=1, padding=0, bias=True)

        # Training-only auxiliary boundary head (explicitly omitted from .mabm export)
        self.aux_boundary_head = nn.Conv2d(cr, 1, 1, stride=1, padding=0, bias=True)

    def forward(self, x: torch.Tensor, return_aux: bool = False) -> Any:
        s0 = self.enc0_res(self.act(self.enc0_bn(self.enc0_conv(x))))
        s1 = self.enc1_res(self.down1(s0))
        s2 = self.enc2_res(self.down2(s1))
        s3 = self.enc3_res(self.down3(s2))
        b = self.down4(s3)
        for blk in self.bot_blocks:
            b = blk(b)

        u3 = self.dec3(torch.cat([F.interpolate(b, scale_factor=2.0, mode="bilinear", align_corners=False), s3], dim=1))
        u2 = self.dec2(torch.cat([F.interpolate(u3, scale_factor=2.0, mode="bilinear", align_corners=False), s2], dim=1))
        u1 = self.dec1(torch.cat([F.interpolate(u2, scale_factor=2.0, mode="bilinear", align_corners=False), s1], dim=1))
        up0 = F.interpolate(u1, scale_factor=2.0, mode="bilinear", align_corners=False)

        r = self.act(self.refine_proj_bn(self.refine_proj(torch.cat([up0, s0, x], dim=1))))
        feat = self.refine_res2(self.refine_res1(r))
        logits = self.head(feat)
        if return_aux:
            return logits, self.aux_boundary_head(feat)
        return logits


# ------------------------------------------------------------------------------
# 2. Pure-Python + Optional pycocotools RLE Decoder & HF Resumable Downloader
# ------------------------------------------------------------------------------

_COCO_MASK_MOD: Any = None
_COCO_MASK_CHECKED = False


def _get_coco_mask(allow_pip_install: bool = False) -> Any:
    global _COCO_MASK_MOD, _COCO_MASK_CHECKED
    if _COCO_MASK_CHECKED:
        return _COCO_MASK_MOD
    _COCO_MASK_CHECKED = True
    try:
        from pycocotools import mask as cm  # type: ignore
        _COCO_MASK_MOD = cm
        return _COCO_MASK_MOD
    except Exception:
        if allow_pip_install:
            try:
                subprocess.run([sys.executable, "-m", "pip", "install", "-q", "pycocotools"], check=False, timeout=90)
                from pycocotools import mask as cm  # type: ignore
                _COCO_MASK_MOD = cm
                return _COCO_MASK_MOD
            except Exception:
                pass
    _COCO_MASK_MOD = None
    return None


def decode_coco_rle(seg: Any, height: int, width: int) -> np.ndarray:
    """Decode COCO compressed/uncompressed RLE or polygon into uint8 (H, W) in {0, 1}."""
    if isinstance(seg, list):
        mask = np.zeros((height, width), dtype=np.uint8)
        for poly in seg:
            if len(poly) >= 6:
                pts = np.array(poly, dtype=np.float32).reshape(-1, 2)
                cv2.fillPoly(mask, [np.round(pts).astype(np.int32)], 1)
        return mask
    if isinstance(seg, dict) and "counts" in seg and "size" in seg:
        h, w = int(seg["size"][0]), int(seg["size"][1])
        counts = seg["counts"]
        if isinstance(counts, list):
            flat = np.zeros(h * w, dtype=np.uint8)
            pos = 0
            val = 0
            for c in counts:
                if val == 1 and c > 0:
                    flat[pos:pos + c] = 1
                pos += c
                val ^= 1
            return flat.reshape((w, h)).T
        cm = _get_coco_mask(allow_pip_install=False)
        if cm is not None:
            rle = {"size": [h, w], "counts": counts.encode("ascii") if isinstance(counts, str) else counts}
            return cm.decode(rle).astype(np.uint8)
        s = counts.encode("ascii") if isinstance(counts, str) else counts
        cnts: List[int] = []
        p = 0
        n = len(s)
        while p < n:
            x = 0
            k = 0
            more = True
            while more and p < n:
                c = s[p] - 48
                x |= (c & 0x1F) << (5 * k)
                more = (c & 0x20) != 0
                p += 1
                k += 1
                if not more and (c & 0x10):
                    x |= -1 << (5 * k)
            if len(cnts) > 2:
                x += cnts[-2]
            cnts.append(x)
        flat = np.zeros(h * w, dtype=np.uint8)
        pos = 0
        val = 0
        for c in cnts:
            if val == 1 and c > 0:
                flat[pos:pos + c] = 1
            pos += c
            val ^= 1
        return flat.reshape((w, h)).T
    return np.zeros((height, width), dtype=np.uint8)


def download_url(url: str, dest: Path, headers: Optional[Dict[str, str]] = None, min_bytes: int = 1) -> Path:
    dest.parent.mkdir(parents=True, exist_ok=True)
    if dest.is_file() and dest.stat().st_size >= min_bytes:
        return dest
    part = dest.with_name(dest.name + ".part")
    for attempt in range(1, 9):
        existing = part.stat().st_size if part.is_file() else 0
        hdrs = dict(headers or {})
        hdrs.setdefault("User-Agent", "MangaAlpha-Trainer/3.0")
        if existing > 0:
            hdrs["Range"] = f"bytes={existing}-"
        req = urllib.request.Request(url, headers=hdrs)
        try:
            with urllib.request.urlopen(req, timeout=90) as resp:
                status = getattr(resp, "status", 200)
                mode = "ab" if (existing > 0 and status == 206) else "wb"
                with open(part, mode) as out:
                    while True:
                        chunk = resp.read(1024 * 1024)
                        if not chunk:
                            break
                        out.write(chunk)
            if part.stat().st_size < min_bytes:
                raise IOError(f"Downloaded size {part.stat().st_size} < {min_bytes}")
            part.replace(dest)
            return dest
        except Exception as exc:
            if attempt == 8:
                raise RuntimeError(f"Failed downloading {url}: {exc}") from exc
            time.sleep(min(2 ** attempt, 30))
    return dest


# ------------------------------------------------------------------------------
# 3. SIL OFL Chinese Fonts (SC + TC) + Anti-Tofu + R8-a Enclosed Box Characters
# ------------------------------------------------------------------------------

FONT_SOURCES = [
    ("NotoSansSC-Regular.ttf", [
        "https://github.com/google/fonts/raw/main/ofl/notosanssc/NotoSansSC%5Bwght%5D.ttf",
        "https://cdn.jsdelivr.net/gh/google/fonts@main/ofl/notosanssc/NotoSansSC%5Bwght%5D.ttf",
    ]),
    ("NotoSansCJKsc-Bold.otf", [
        "https://github.com/notofonts/noto-cjk/raw/main/Sans/OTF/SimplifiedChinese/NotoSansCJKsc-Bold.otf",
        "https://cdn.jsdelivr.net/gh/notofonts/noto-cjk@main/Sans/OTF/SimplifiedChinese/NotoSansCJKsc-Bold.otf",
    ]),
    ("NotoSansCJKtc-Regular.otf", [
        "https://github.com/notofonts/noto-cjk/raw/main/Sans/OTF/TraditionalChinese/NotoSansCJKtc-Regular.otf",
        "https://cdn.jsdelivr.net/gh/notofonts/noto-cjk@main/Sans/OTF/TraditionalChinese/NotoSansCJKtc-Regular.otf",
    ]),
    ("NotoSansCJKtc-Bold.otf", [
        "https://github.com/notofonts/noto-cjk/raw/main/Sans/OTF/TraditionalChinese/NotoSansCJKtc-Bold.otf",
        "https://cdn.jsdelivr.net/gh/notofonts/noto-cjk@main/Sans/OTF/TraditionalChinese/NotoSansCJKtc-Bold.otf",
    ]),
    ("LXGWWenKai-Regular.ttf", [
        "https://github.com/lxgw/LxgwWenKai/releases/download/v1.501/LXGWWenKai-Regular.ttf",
        "https://cdn.jsdelivr.net/gh/lxgw/LxgwWenKai@main/fonts/TTF/LXGWWenKai-Regular.ttf",
    ]),
    ("LXGWWenKai-Medium.ttf", [
        "https://github.com/lxgw/LxgwWenKai/releases/download/v1.501/LXGWWenKai-Medium.ttf",
    ]),
    ("ZCOOLQingKeHuangYou-Regular.ttf", [
        "https://github.com/google/fonts/raw/main/ofl/zcoolqingkehuangyou/ZCOOLQingKeHuangYou-Regular.ttf",
        "https://cdn.jsdelivr.net/gh/google/fonts@main/ofl/zcoolqingkehuangyou/ZCOOLQingKeHuangYou-Regular.ttf",
    ]),
    ("ZCOOLKuaiLe-Regular.ttf", [
        "https://github.com/google/fonts/raw/main/ofl/zcoolkuaile/ZCOOLKuaiLe-Regular.ttf",
        "https://cdn.jsdelivr.net/gh/google/fonts@main/ofl/zcoolkuaile/ZCOOLKuaiLe-Regular.ttf",
    ]),
]


def render_glyph_probe(font: ImageFont.FreeTypeFont, ch: str) -> np.ndarray:
    img = Image.new("L", (48, 48), 255)
    draw = ImageDraw.Draw(img)
    draw.text((8, 6), ch, fill=0, font=font)
    return np.array(img, dtype=np.float32)


def verify_font_no_tofu(font_path: Path, sample_chars: Sequence[str]) -> bool:
    try:
        font = ImageFont.truetype(str(font_path), 28)
    except Exception:
        return False
    tofu_ref = render_glyph_probe(font, "\uE001")
    passed = 0
    for ch in sample_chars:
        g = render_glyph_probe(font, ch)
        ink_ratio = float((g < 220).mean())
        diff_tofu = float(np.abs(g - tofu_ref).mean())
        if ink_ratio > 0.012 and diff_tofu > 4.5:
            passed += 1
    return passed == len(sample_chars)


def discover_local_system_cjk_fonts() -> Tuple[List[Path], List[Path]]:
    """Zero-network discovery of local CJK fonts (used by --selftest and as fallback)."""
    found: List[Path] = []
    for root in (Path("/usr/share/fonts"), Path("/usr/local/share/fonts")):
        if root.exists():
            for ext in ("*.otf", "*.ttf", "*.ttc"):
                for p in root.rglob(ext):
                    low = p.name.lower()
                    if any(k in low for k in ("noto", "cjk", "wqy", "wenquan", "han", "sc", "tc", "kai", "hei", "song")):
                        found.append(p)
    sc_probe = ["这", "国", "说", "龙", "觉", "马", "！", "？"]
    tc_probe = ["這", "國", "說", "龍", "覺", "馬", "「", "」"]
    seen = set()
    sc_ok, tc_ok = [], []
    for p in found:
        rp = str(p.resolve())
        if rp in seen:
            continue
        seen.add(rp)
        if verify_font_no_tofu(p, sc_probe):
            sc_ok.append(p)
        if verify_font_no_tofu(p, tc_probe):
            tc_ok.append(p)
    return sc_ok, tc_ok


def prepare_verified_chinese_fonts() -> Tuple[List[Path], List[Path]]:
    """Download/discover SIL OFL Chinese fonts and enforce strict anti-tofu self-test."""
    font_dir = TMP_DIR / "fonts"
    font_dir.mkdir(parents=True, exist_ok=True)
    candidates: List[Path] = []

    for fname, urls in FONT_SOURCES:
        dest = font_dir / fname
        if dest.is_file() and dest.stat().st_size > 100_000:
            candidates.append(dest)
            continue
        for url in urls:
            try:
                download_url(url, dest, min_bytes=100_000)
                candidates.append(dest)
                break
            except Exception:
                dest.unlink(missing_ok=True)

    def scan_system_fonts() -> List[Path]:
        found: List[Path] = []
        for root in (Path("/usr/share/fonts"), Path("/usr/local/share/fonts")):
            if root.exists():
                for ext in ("*.otf", "*.ttf", "*.ttc"):
                    for p in root.rglob(ext):
                        low = p.name.lower()
                        if any(k in low for k in ("noto", "cjk", "wqy", "wenquan", "han", "sc", "tc", "kai", "hei", "song")):
                            found.append(p)
        return found

    candidates.extend(scan_system_fonts())

    sc_probe = ["这", "国", "说", "龙", "觉", "马", "！", "？"]
    tc_probe = ["這", "國", "說", "龍", "覺", "馬", "「", "」"]

    def filter_fonts(paths: List[Path]) -> Tuple[List[Path], List[Path]]:
        seen = set()
        sc_ok, tc_ok = [], []
        for p in paths:
            rp = str(p.resolve())
            if rp in seen:
                continue
            seen.add(rp)
            if verify_font_no_tofu(p, sc_probe):
                sc_ok.append(p)
            if verify_font_no_tofu(p, tc_probe):
                tc_ok.append(p)
        return sc_ok, tc_ok

    sc_fonts, tc_fonts = filter_fonts(candidates)
    if len(sc_fonts) < 2 or len(tc_fonts) < 2:
        print("[FONTS] Installing fonts-noto-cjk fallback via apt-get...", flush=True)
        subprocess.run(
            ["bash", "-lc", "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq fonts-noto-cjk fonts-wqy-zenhei"],
            check=False,
            timeout=180,
        )
        candidates.extend(scan_system_fonts())
        sc_fonts, tc_fonts = filter_fonts(candidates)

    print(
        f"[FONTS] Anti-tofu verified: {len(sc_fonts)} SC fonts ({[p.name for p in sc_fonts]}), "
        f"{len(tc_fonts)} TC fonts ({[p.name for p in tc_fonts]})",
        flush=True,
    )
    if len(sc_fonts) < 1 or len(tc_fonts) < 1:
        raise RuntimeError(f"Anti-tofu font check failed: sc={len(sc_fonts)}, tc={len(tc_fonts)}")
    return sc_fonts, tc_fonts


ENCLOSED_BOX_CHARS = set("回国园因固四口日目國園")

SC_ENCLOSED_DIALOGUES = [
    "回到那个国家！", "因为固执才困在园口！", "四面日光刺目！", "闭口！快回头看！",
    "王国四日后覆灭！", "原因就在入口处！", "目光锁死固守阵地！", "回园里去！别开口！",
    "四目相对的那一日……", "回国之后再说因果！", "门口的结界十分牢固！", "快回宫！目标在园中！",
]

TC_ENCLOSED_DIALOGUES = [
    "回到那個國家！", "因為固執才困在園口！", "四面日光刺目！", "閉口！快回頭看！",
    "王國四日後覆滅！", "原因就在入口處！", "目光鎖死固守陣地！", "回園裡去！別開口！",
    "四目相對的那一日……", "回國之後再說因果！", "門口的結界十分牢固！", "快回宮！目標在園中！",
]

SC_DIALOGUES = [
    "你在说什么啊！？", "快停下来！！", "等等……这不可能！", "怎么会变成这样？",
    "我早就知道会有这一天。", "别小看我啊混蛋！", "拜托了，再相信我一次！",
    "那个家伙居然真的来了……", "小心后面！快躲开！！", "什么？！竟然是他！",
    "没关系，交给我吧。", "从今天开始一切都结束了。", "喂，你没事吧？",
    "开什么玩笑！！", "太慢了，完全跟不上！", "原来如此，这就是真相吗……",
    "不许动！把东西交出来！", "哈啊……哈啊……终于追上了。",
    "可是那样做的话，大家都会受伤的！", "别废话了，直接上吧！！",
    "唔……头好痛……这里是哪里？", "笨蛋！我才没有担心你呢！",
    "记住这个名字，下次绝不会手下留情。", "咦？居然还有这种机关？！",
    "糟糕，时间已经来不及了！", "好厉害……这就是传说中的力量吗！",
    "够了！我受够了你的借口！", "安静一点，外面好像有人经过。",
    "没错，从一开始这就是个陷阱。", "哈哈哈哈！真是太有趣了！！",
    "如果现在放弃，之前的一切就全白费了。", "嘘——小声点，别被发现了。",
    "嗯？你说刚才那个人是……", "绝对不能让他逃掉！", "加油啊！就差最后一步了！",
    "就在那个下雪的夜晚，一切悄然改变。", "三天后的黎明，列车准时驶离站台。",
] + SC_ENCLOSED_DIALOGUES

TC_DIALOGUES = [
    "你在說什麼啊！？", "快停下來！！", "等等……這不可能！", "怎麼會變成這樣？",
    "我早就知道會有這一天。", "別小看我啊混蛋！", "拜託了，再相信我一次！",
    "那個傢伙居然真的來了……", "小心後面！快躲開！！", "什麼？！竟然是他！",
    "沒關係，交給我吧。", "從今天開始一切都結束了。", "喂，你沒事吧？",
    "開什麼玩笑！！", "太慢了，完全跟不上！", "原來如此，這就是真相嗎……",
    "不許動！把東西交出來！", "可是那樣做的話，大家都會受傷的！",
    "別廢話了，直接上吧！！", "唔……頭好痛……這裡是哪裡？",
    "笨蛋！我才沒有擔心你呢！", "糟糕，時間已經來不及了！",
    "好厲害……這就是傳說中的力量嗎！", "夠了！我受夠了你的藉口！",
    "沒錯，從一開始這就是個陷阱。", "如果現在放棄，之前的一切就全白費了。",
    "絕對不能讓他逃掉！", "加油啊！就差最後一步了！",
    "就在那個下雪的夜晚，一切悄然改變。", "三天後的黎明，列車準時駛離月台。",
] + TC_ENCLOSED_DIALOGUES

VERT_PUNCT_MAP = str.maketrans({"—": "｜", "…": "︙", "「": "﹁", "」": "﹂", "（": "︵", "）": "︶"})

SHORT_EXCLAMATIONS = [
    "！？", "？！", "……", "？", "！", "えっ", "え？",
    "啊？", "咦！", "嗯？", "〇〇", "♡", "！！",
]
SHORT_EXCLAMATIONS_SAFE_FALLBACK = ["！？", "？！", "……", "？", "！", "啊？", "咦！", "嗯？", "！！"]


@functools.lru_cache(maxsize=512)
def font_covers_phrase(font_path_str: str, phrase: str) -> bool:
    """Verify every character in a short exclamation renders non-tofu with this font."""
    uniq = sorted({ch for ch in phrase if not ch.isspace()})
    if not uniq:
        return False
    return verify_font_no_tofu(Path(font_path_str), uniq)


def render_short_exclamation_in_crop(
    crop_rgb: np.ndarray,
    crop_balloon_bin: np.ndarray,
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    rng: random.Random,
) -> Tuple[np.ndarray, np.ndarray]:
    """Center-render 1..3 char manga short exclamation/punctuation inside a round bubble."""
    h, w = crop_balloon_bin.shape
    s_ratio = float(min(h, w)) / 256.0
    eroded_inner = cv2.erode(crop_balloon_bin, get_ellipse_kernel(9, s_ratio))
    ys, xs = np.where(eroded_inner > 0)
    if len(xs) < round_half_up(64.0 * s_ratio * s_ratio):
        eroded_inner = cv2.erode(crop_balloon_bin, get_ellipse_kernel(5, s_ratio))
        ys, xs = np.where(eroded_inner > 0)
    if len(xs) < round_half_up(32.0 * s_ratio * s_ratio):
        return crop_rgb, np.zeros((h, w), dtype=np.uint8)

    ix0, ix1 = int(xs.min()), int(xs.max()) + 1
    iy0, iy1 = int(ys.min()), int(ys.max()) + 1
    inner_w, inner_h = max(12, ix1 - ix0), max(12, iy1 - iy0)
    cx_mid, cy_mid = (ix0 + ix1) * 0.5, (iy0 + iy1) * 0.5

    font_pool = (tc_fonts if rng.random() < 0.30 else sc_fonts) or sc_fonts or tc_fonts
    if not font_pool:
        return crop_rgb, np.zeros((h, w), dtype=np.uint8)
    font_path = rng.choice(font_pool)
    phrase = rng.choice(SHORT_EXCLAMATIONS)
    if not font_covers_phrase(str(font_path), phrase):
        found_alt = False
        for alt in (sc_fonts + tc_fonts):
            if font_covers_phrase(str(alt), phrase):
                font_path = alt
                found_alt = True
                break
        if not found_alt:
            phrase = rng.choice(SHORT_EXCLAMATIONS_SAFE_FALLBACK)

    vertical = rng.random() < 0.58
    n_ch = max(1, len(phrase))
    min_dim = min(inner_w, inner_h)
    scale_frac = rng.uniform(0.30, 0.52) if n_ch == 1 else (rng.uniform(0.24, 0.42) if n_ch == 2 else rng.uniform(0.20, 0.34))
    max_px = round_half_up(42.0 * s_ratio)
    min_px = round_half_up(14.0 * s_ratio)
    raw_px = int(max(min_px, min(max_px, min_dim * scale_frac)))
    font_px = max(min_px, min(max_px, (raw_px // 2) * 2))
    try:
        font = load_cached_font(str(font_path), font_px)
    except Exception:
        return crop_rgb, np.zeros((h, w), dtype=np.uint8)

    out = crop_rgb.copy()
    text_color = (rng.randint(4, 30),) * 3
    pil_img = Image.fromarray(out)
    text_mask_img = Image.new("L", (w, h), 0)
    draw_rgb = ImageDraw.Draw(pil_img)
    draw_msk = ImageDraw.Draw(text_mask_img)

    disp = phrase.translate(VERT_PUNCT_MAP) if vertical else phrase
    drawn = 0
    if vertical:
        step_y = max(int(font_px * 1.05), 12)
        total_h = n_ch * step_y
        y0 = round_half_up(cy_mid - total_h * 0.5)
        x0 = round_half_up(cx_mid - font_px * 0.5)
        for idx_c, ch in enumerate(disp):
            cy_c = y0 + idx_c * step_y
            gx = min(max(x0 + font_px // 2, 0), w - 1)
            gy = min(max(cy_c + font_px // 2, 0), h - 1)
            if eroded_inner[gy, gx] > 0:
                draw_rgb.text((x0, cy_c), ch, fill=text_color, font=font)
                draw_msk.text((x0, cy_c), ch, fill=255, font=font)
                drawn += 1
    else:
        step_x = max(int(font_px * 1.02), 12)
        total_w = n_ch * step_x
        x0 = round_half_up(cx_mid - total_w * 0.5)
        y0 = round_half_up(cy_mid - font_px * 0.52)
        for idx_c, ch in enumerate(disp):
            cx_c = x0 + idx_c * step_x
            gx = min(max(cx_c + font_px // 2, 0), w - 1)
            gy = min(max(y0 + font_px // 2, 0), h - 1)
            if eroded_inner[gy, gx] > 0:
                draw_rgb.text((cx_c, y0), ch, fill=text_color, font=font)
                draw_msk.text((cx_c, y0), ch, fill=255, font=font)
                drawn += 1

    if drawn == 0:
        return crop_rgb, np.zeros((h, w), dtype=np.uint8)
    rendered = np.array(pil_img, dtype=np.uint8)
    mask_u8 = (np.array(text_mask_img, dtype=np.uint8) > 64).astype(np.uint8) & eroded_inner
    out = np.where(eroded_inner[:, :, None] > 0, rendered, out)
    return out, mask_u8


def render_chinese_scanlation_in_crop(
    crop_rgb: np.ndarray,
    crop_balloon_bin: np.ndarray,
    crop_orig_text_bin: np.ndarray,
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    rng: random.Random,
    force_enclosed: bool = False,
    return_enclosed_mask: bool = False,
) -> Any:
    """
    White-out original Japanese text inside balloon and embed vertical/horizontal SC/TC text.
    When `force_enclosed=True` (20% of ZH scanlation renders), guarantees enclosed square kanji
    (回/国/园/因/固/四/口/日/目) and returns their stroke mask when `return_enclosed_mask=True`
    so click sampling exercises R8-a enclosed-kanji parent-cavity escape.
    """
    h, w = crop_balloon_bin.shape
    s_ratio = float(min(h, w)) / 256.0
    zero_m = np.zeros((h, w), dtype=np.uint8)
    eroded_inner = cv2.erode(crop_balloon_bin, get_ellipse_kernel(5, s_ratio))
    if eroded_inner.sum() < round_half_up(120.0 * s_ratio * s_ratio):
        eroded_inner = crop_balloon_bin

    erase_mask = crop_orig_text_bin
    if erase_mask.sum() < 16:
        gray = cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2GRAY)
        erase_mask = ((gray < 155) & (eroded_inner > 0)).astype(np.uint8)
    erase_dil = cv2.dilate(erase_mask, get_ellipse_kernel(7, s_ratio))
    erase_dil = (erase_dil & eroded_inner).astype(np.uint8)

    bg_pixels = crop_rgb[(eroded_inner > 0) & (erase_dil == 0)]
    if rng.random() < 0.30 or len(bg_pixels) < 32:
        fill_col = np.array([255, 255, 255], dtype=np.uint8)
    else:
        med = np.median(bg_pixels, axis=0)
        fill_col = np.clip(med, 0, 255).astype(np.uint8)

    out = crop_rgb.copy()
    if erase_dil.any():
        out[erase_dil > 0] = fill_col

    ys, xs = np.where(eroded_inner > 0)
    if len(xs) < round_half_up(60.0 * s_ratio * s_ratio):
        return (out, zero_m, zero_m) if return_enclosed_mask else (out, zero_m)
    x0, x1 = int(xs.min()), int(xs.max())
    y0, y1 = int(ys.min()), int(ys.max())
    bw, bh = max(12, x1 - x0), max(12, y1 - y0)
    ix0 = x0 + int(bw * 0.10)
    ix1 = x1 - int(bw * 0.10)
    iy0 = y0 + int(bh * 0.08)
    iy1 = y1 - int(bh * 0.08)
    if ix1 - ix0 < 14 or iy1 - iy0 < 14:
        ix0, ix1, iy0, iy1 = x0, x1, y0, y1

    use_tc = (rng.random() < 0.30) and bool(tc_fonts)
    font_pool = (tc_fonts if use_tc else sc_fonts) or sc_fonts or tc_fonts
    if not font_pool:
        return (out, zero_m, zero_m) if return_enclosed_mask else (out, zero_m)
    font_path = rng.choice(font_pool)
    if force_enclosed:
        text_pool = TC_ENCLOSED_DIALOGUES if use_tc else SC_ENCLOSED_DIALOGUES
    else:
        text_pool = TC_DIALOGUES if use_tc else SC_DIALOGUES
    phrase = rng.choice(text_pool)
    if rng.random() < 0.35:
        phrase = phrase + rng.choice(text_pool)[: rng.randint(4, 10)]

    vertical = rng.random() < 0.50
    min_dim = min(ix1 - ix0, iy1 - iy0)
    min_px = round_half_up(12.0 * s_ratio)
    max_px = round_half_up(34.0 * s_ratio)
    raw_px = int(max(min_px, min(max_px, min_dim * rng.uniform(0.20, 0.36))))
    font_px = max(min_px, min(max_px, (raw_px // 2) * 2))
    try:
        font = load_cached_font(str(font_path), font_px)
    except Exception:
        return (out, zero_m, zero_m) if return_enclosed_mask else (out, zero_m)

    interior_luma = float(np.mean(fill_col))
    is_dark_bg = interior_luma < 110.0
    text_color = (248, 248, 248) if is_dark_bg else (rng.randint(5, 32),) * 3
    use_stroke = (not is_dark_bg) and (interior_luma < 235.0 or rng.random() < 0.30)
    stroke_w = rng.choice([1, 2]) if use_stroke else 0
    stroke_col = (255, 255, 255) if not is_dark_bg else (10, 10, 10)

    pil_img = Image.fromarray(out)
    text_mask_img = Image.new("L", (w, h), 0)
    enclosed_mask_img = Image.new("L", (w, h), 0)
    draw_rgb = ImageDraw.Draw(pil_img)
    draw_msk = ImageDraw.Draw(text_mask_img)
    draw_enc = ImageDraw.Draw(enclosed_mask_img)

    step_y = max(font_px + rng.randint(1, 3), 10)
    step_x = max(font_px + rng.randint(2, 5), 11)
    drawn_chars = 0

    def _draw_one(ch: str, px_x: int, px_y: int) -> None:
        nonlocal drawn_chars
        gx = min(max(px_x + font_px // 2, 0), w - 1)
        gy = min(max(px_y + font_px // 2, 0), h - 1)
        if eroded_inner[gy, gx] > 0:
            draw_rgb.text((px_x, px_y), ch, fill=text_color, font=font, stroke_width=stroke_w, stroke_fill=stroke_col)
            draw_msk.text((px_x, px_y), ch, fill=255, font=font)
            if ch in ENCLOSED_BOX_CHARS:
                draw_enc.text((px_x, px_y), ch, fill=255, font=font)
            drawn_chars += 1

    if vertical:
        phrase_v = phrase.translate(VERT_PUNCT_MAP)
        cols: List[str] = []
        max_rows = max(2, (iy1 - iy0) // step_y)
        idx = 0
        max_cols = max(1, (ix1 - ix0) // step_x)
        while idx < len(phrase_v) and len(cols) < max_cols:
            cols.append(phrase_v[idx:idx + max_rows])
            idx += max_rows
        total_w = len(cols) * step_x
        start_right = (ix0 + ix1) // 2 + total_w // 2 - step_x
        for c_idx, col_str in enumerate(cols):
            cx = start_right - c_idx * step_x
            col_h = len(col_str) * step_y
            cy_start = (iy0 + iy1) // 2 - col_h // 2
            for r_idx, ch in enumerate(col_str):
                _draw_one(ch, cx, cy_start + r_idx * step_y)
    else:
        max_chars_line = max(2, (ix1 - ix0) // max(font_px, 10))
        lines: List[str] = []
        idx = 0
        max_lines = max(1, (iy1 - iy0) // step_y)
        while idx < len(phrase) and len(lines) < max_lines:
            lines.append(phrase[idx:idx + max_chars_line])
            idx += max_chars_line
        total_h = len(lines) * step_y
        start_y = (iy0 + iy1) // 2 - total_h // 2
        for r_idx, line_str in enumerate(lines):
            cy = start_y + r_idx * step_y
            line_w = len(line_str) * font_px
            cx_start = (ix0 + ix1) // 2 - line_w // 2
            for c_idx, ch in enumerate(line_str):
                _draw_one(ch, cx_start + c_idx * font_px, cy)

    if drawn_chars == 0:
        return (out, zero_m, zero_m) if return_enclosed_mask else (out, zero_m)

    rendered = np.array(pil_img, dtype=np.uint8)
    mask_u8 = (np.array(text_mask_img, dtype=np.uint8) > 64).astype(np.uint8) & eroded_inner
    enc_u8 = (np.array(enclosed_mask_img, dtype=np.uint8) > 64).astype(np.uint8) & eroded_inner
    out = np.where(eroded_inner[:, :, None] > 0, rendered, out)
    if return_enclosed_mask:
        return out, mask_u8, enc_u8
    return out, mask_u8


# ------------------------------------------------------------------------------
# 4. Data Prep (87 Commercial Books + Polluted Filter + Character Masks)
#    & MS92 Dual-Branch GT Builder (Black-Bg Uniflash vs White/Halftone Spikes)
# ------------------------------------------------------------------------------

def build_ms92_dual_branch_gt(
    sub_gray: np.ndarray,
    sub_inst: np.ndarray,
    sub_other: np.ndarray,
    sub_char: Optional[np.ndarray] = None,
    s_ratio: float = 1.0,
) -> Tuple[np.ndarray, np.ndarray, np.ndarray, bool]:
    """
    MS92 Dual-Branch Ground Truth Construction (scaled to input size S via s_ratio = S / 256.0):
      - Absorbs thin bright hairs/needles within 14*sRatio (`bright_135 & ~erode(bright_135, k5)`)
        and applies k9 closing (guarded by `other_guard = dilate(sub_other, k11)`) -> `sub_inst_hull`.
      - Branch A (Black-Bg Surrounding):
          When `ring_outer = dilate(hull, k29) & ~dilate(hull, k9) & ~other_guard` has
          >= floor(64*sRatio^2 + 0.5) px and deep-black (`gray < 65`) ratio >= 0.55:
          `own_rim = dilate(hull, k9) & dark_ink & ~other_guard & ~inner_text_zone`
          `sub_sticker_gt = hull | own_rim`
          `sub_barrier` marks immediate outer k9 ring and neighbor k5 contact zone.
      - Branch B (White/Halftone Bg):
          Constructs `thick_foreign_dark` from MS92 character masks (`char_cats={3,4}`) plus
          k15 large dark masses outside 14*sRatio (NEVER kills explosion bubble's own thick black spikes!).
          Filters `cand_rim` via distance to external non-dark pixels `non_dark_dt <= 7.5*sRatio`
          to preserve tapered solid black explosion spikes as `own_rim`.
          `sub_sticker_gt = hull | own_rim`
          `sub_barrier = ((dil_own & dil_other) | (dil_own & thick_foreign_dark)) & ~sub_sticker_gt`.
    Returns: (sub_sticker_gt, own_rim, sub_barrier, is_black_bg).
    """
    h, w = sub_gray.shape
    inst = (sub_inst > 0).astype(np.uint8)
    other = ((sub_other > 0) & (inst == 0)).astype(np.uint8)

    k3 = get_ellipse_kernel(3, s_ratio)
    k5 = get_ellipse_kernel(5, s_ratio)
    k9 = get_ellipse_kernel(9, s_ratio)
    k11 = get_ellipse_kernel(11, s_ratio)
    k15 = get_ellipse_kernel(15, s_ratio)
    k29 = get_ellipse_kernel(29, s_ratio)

    other_guard = (cv2.dilate(other, k11) & (1 - inst)).astype(np.uint8) if other.any() else np.zeros((h, w), dtype=np.uint8)
    inner_text_zone = cv2.erode(inst, k5)

    # 1. Absorb fine bright needles/spikes within 14*sRatio and close with k9 -> sub_inst_hull
    dist_to_inst = cv2.distanceTransform((1 - inst).astype(np.uint8), cv2.DIST_L2, 5)
    bright_135 = (sub_gray >= 135).astype(np.uint8)
    bright_core = cv2.erode(bright_135, k5)
    thin_bright = (bright_135 & (1 - bright_core)).astype(np.uint8)
    near_thin_bright = (thin_bright & (dist_to_inst <= 14.0 * s_ratio).astype(np.uint8) & (1 - other_guard)).astype(np.uint8)

    hull_seed = (inst | near_thin_bright).astype(np.uint8)
    hull_closed = cv2.morphologyEx(hull_seed, cv2.MORPH_CLOSE, k9)
    hull_closed = (hull_closed & (1 - other_guard)).astype(np.uint8)

    # Keep only 8-connected components attached to inst (plus inst itself)
    if hull_closed.any():
        num_hl, hl_labels = cv2.connectedComponents(hull_closed, connectivity=8)
        touch_lbls = np.unique(hl_labels[inst > 0])
        keep = np.zeros((h, w), dtype=np.uint8)
        for tl in touch_lbls:
            if int(tl) > 0:
                keep[hl_labels == int(tl)] = 1
        sub_inst_hull = (keep | inst).astype(np.uint8)
    else:
        sub_inst_hull = inst.copy()

    # 2. Branch check: Black-background surrounding vs White/Halftone background
    dil_hull_9 = cv2.dilate(sub_inst_hull, k9)
    dil_hull_29 = cv2.dilate(sub_inst_hull, k29)
    ring_outer = (dil_hull_29 & (1 - dil_hull_9) & (1 - other_guard)).astype(np.uint8)
    ring_outer_px = int(ring_outer.sum())
    min_ring_px = round_half_up(64.0 * s_ratio * s_ratio)
    is_black_bg = False
    if ring_outer_px >= min_ring_px:
        deep_black_ratio = float((sub_gray[ring_outer > 0] < 65).mean())
        is_black_bg = (deep_black_ratio >= 0.55)

    dark_ink = (sub_gray < 148).astype(np.uint8)

    if is_black_bg:
        # Black-bg branch: k9 protective dark cushion & uniflash dark needle gaps = own_rim
        own_rim = (dil_hull_9 & dark_ink & (1 - other_guard) & (1 - inner_text_zone)).astype(np.uint8)
        sub_sticker_gt = (sub_inst_hull | own_rim).astype(np.uint8)
        dil_own_9 = cv2.dilate(sub_sticker_gt, k9)
        dil_own_5 = cv2.dilate(sub_sticker_gt, k5)
        dil_other_5 = cv2.dilate(other, k5) if other.any() else np.zeros((h, w), dtype=np.uint8)
        outer_k9_ring = (dil_own_9 & (1 - sub_sticker_gt)).astype(np.uint8)
        other_touch = ((dil_own_5 & dil_other_5) & (1 - sub_sticker_gt)).astype(np.uint8)
        sub_barrier = (outer_k9_ring | other_touch).astype(np.uint8)
        return sub_sticker_gt, own_rim, sub_barrier, True

    # White / Halftone branch
    dist_to_hull = cv2.distanceTransform((1 - sub_inst_hull).astype(np.uint8), cv2.DIST_L2, 5)
    ext_dark = ((sub_gray < 145) & (sub_inst_hull == 0)).astype(np.uint8)
    far_dark = (ext_dark & (dist_to_hull > 14.0 * s_ratio).astype(np.uint8)).astype(np.uint8)
    far_dark_core = cv2.erode(far_dark, k15)
    far_dark_mass = (cv2.dilate(far_dark_core, k15) & ext_dark).astype(np.uint8)

    if sub_char is not None and sub_char.any():
        char_dark = ((sub_char > 0) & (ext_dark > 0)).astype(np.uint8)
    else:
        char_dark = np.zeros((h, w), dtype=np.uint8)
    thick_foreign_dark = ((far_dark_mass > 0) | (char_dark > 0)).astype(np.uint8)

    # Candidate own rim within 16*sRatio connected to hull, excluding foreign dark mass & neighbors
    near_rim_zone = (dist_to_hull <= 16.0 * s_ratio).astype(np.uint8)
    cand_rim_raw = (
        near_rim_zone
        & dark_ink
        & (1 - other_guard)
        & (1 - thick_foreign_dark)
        & (1 - inner_text_zone)
    ).astype(np.uint8)

    dil_hull_3 = cv2.dilate(sub_inst_hull, k3)
    if cand_rim_raw.any():
        _, cr_labels = cv2.connectedComponents(cand_rim_raw, connectivity=8)
        cr_touch = np.unique(cr_labels[dil_hull_3 > 0])
        cand_rim = np.zeros((h, w), dtype=np.uint8)
        for tl in cr_touch:
            if int(tl) > 0:
                cand_rim[cr_labels == int(tl)] = 1
    else:
        cand_rim = np.zeros((h, w), dtype=np.uint8)

    # Tapered thick black explosion spikes: distance to nearest non-dark pixel <= 7.5 * sRatio
    non_dark_dt = cv2.distanceTransform(dark_ink, cv2.DIST_L2, 5)
    tapered_spike_rim = (cand_rim & (non_dark_dt <= 7.5 * s_ratio).astype(np.uint8)).astype(np.uint8)
    thin_edge_rim = (dil_hull_3 & dark_ink & (1 - other_guard) & (1 - inner_text_zone)).astype(np.uint8)
    own_rim = (tapered_spike_rim | thin_edge_rim).astype(np.uint8)

    sub_sticker_gt = (sub_inst_hull | own_rim).astype(np.uint8)
    # Fallback rim check for clean thin-bordered bubbles
    if not own_rim.any():
        own_rim = (cv2.dilate(sub_sticker_gt, k5) & dark_ink & (1 - other_guard) & (1 - inner_text_zone)).astype(np.uint8)
        sub_sticker_gt = (sub_sticker_gt | own_rim).astype(np.uint8)

    dil_own = cv2.dilate(sub_sticker_gt, k5)
    dil_other = cv2.dilate(other, k5) if other.any() else np.zeros((h, w), dtype=np.uint8)
    sub_barrier = (((dil_own & dil_other) | (dil_own & thick_foreign_dark)) & (1 - sub_sticker_gt)).astype(np.uint8)
    return sub_sticker_gt, own_rim, sub_barrier, False


def prepare_manga109_and_ms92(
    hf_token: str,
) -> Tuple[List[dict], List[dict], List[dict], List[dict], Dict[str, Any]]:
    _get_coco_mask(allow_pip_install=True)
    data_root = TMP_DIR / "data"
    img_root = data_root / "images"
    json_root = data_root / "ms92_jsons"
    zip_path = data_root / "Manga109s_released_2023_12_07.zip"
    hf_hdr = {"Authorization": f"Bearer {hf_token}"}

    print("==> [DATA] Downloading Manga109-s-v2023 zip from HF...", flush=True)
    t0 = time.time()
    m109_url = "https://huggingface.co/datasets/hal-utokyo/Manga109-s-v2023/resolve/main/Manga109s_released_2023_12_07.zip"
    download_url(m109_url, zip_path, headers=hf_hdr, min_bytes=3_000_000_000)
    print(f"    Downloaded zip in {time.time() - t0:.1f}s ({zip_path.stat().st_size:,} B)", flush=True)

    allowed_books: set[str] = set()
    extracted_images = 0
    with zipfile.ZipFile(zip_path, "r") as zf:
        for name in zf.namelist():
            parts = name.split("/")
            if len(parts) == 4 and parts[1] == "images" and parts[3].lower().endswith((".jpg", ".jpeg", ".png")):
                book = parts[2]
                allowed_books.add(book)
                out_file = img_root / book / parts[3]
                if not out_file.is_file():
                    out_file.parent.mkdir(parents=True, exist_ok=True)
                    with zf.open(name) as src, open(out_file, "wb") as dst:
                        shutil.copyfileobj(src, dst, length=1024 * 1024)
                extracted_images += 1
    zip_path.unlink(missing_ok=True)
    sorted_books = sorted(allowed_books)
    print(f"    Extracted {extracted_images} pages across {len(sorted_books)} commercial books (zip removed).", flush=True)

    print(f"==> [DATA] Downloading {len(sorted_books)} matching MS92/MangaSegmentation JSONs...", flush=True)
    t1 = time.time()

    def fetch_book_json(book: str) -> Tuple[str, Optional[Path]]:
        enc = urllib.parse.quote(f"jsons/{book}.json", safe="/")
        url = f"https://huggingface.co/datasets/MS92/MangaSegmentation/resolve/main/{enc}"
        dest = json_root / f"{book}.json"
        try:
            download_url(url, dest, headers=hf_hdr, min_bytes=64)
            return book, dest
        except Exception as e:
            print(f"    [WARN] Missing MS92 json for {book}: {e}", flush=True)
            return book, None

    json_paths: Dict[str, Path] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as ex:
        for book, p in ex.map(fetch_book_json, sorted_books):
            if p is not None:
                json_paths[book] = p
    print(f"    Downloaded {len(json_paths)} JSONs in {time.time() - t1:.1f}s.", flush=True)

    rng = random.Random(SEED)
    book_list = sorted(json_paths.keys())
    rng.shuffle(book_list)
    val_books = set(book_list[:7])
    train_books = set(book_list[7:])

    train_samples: List[dict] = []
    val_samples: List[dict] = []
    train_pages: List[dict] = []
    val_pages: List[dict] = []
    stats = {
        "allowed_books_count": len(sorted_books),
        "ms92_matched_books": len(json_paths),
        "train_books": sorted(train_books),
        "val_books": sorted(val_books),
        "total_json_images_raw": 0,
        "filtered_out_polluted_images": 0,
        "kept_pages": 0,
        "train_balloons": 0,
        "val_balloons": 0,
        "train_pages_for_neg": 0,
        "val_pages_for_neg": 0,
        "resolved_ms92_categories": {},
    }

    for book in sorted(json_paths.keys()):
        raw = json.loads(json_paths[book].read_text(encoding="utf-8"))
        cat_by_name = {str(c.get("name", "")).lower(): int(c["id"]) for c in raw.get("categories", [])}
        balloon_cat = cat_by_name.get("balloon", 5)
        text_cat = cat_by_name.get("text", 2)
        face_cat = cat_by_name.get("face", 3)
        body_cat = cat_by_name.get("body", 4)
        char_cats = {
            int(c["id"])
            for c in raw.get("categories", [])
            if str(c.get("supercategory", "")).lower() == "character"
            or str(c.get("name", "")).lower() in ("character", "face", "body")
        }
        if not char_cats:
            char_cats = {face_cat, body_cat}
        assert balloon_cat == 5 and text_cat == 2, f"Unexpected MS92 categories in {book}: {cat_by_name}"
        if not stats["resolved_ms92_categories"]:
            stats["resolved_ms92_categories"] = {
                "cat_by_name": cat_by_name,
                "char_cats": sorted(char_cats),
            }

        valid_images: Dict[int, dict] = {}
        for img in raw.get("images", []):
            stats["total_json_images_raw"] += 1
            fname = str(img.get("file_name", ""))
            if not fname.startswith(f"{book}/"):
                stats["filtered_out_polluted_images"] += 1
                continue
            img_path = img_root / fname
            if not img_path.is_file():
                continue
            valid_images[int(img["id"])] = {
                "path": str(img_path),
                "width": int(img["width"]),
                "height": int(img["height"]),
                "book": book,
                "file_name": fname,
            }

        balloons_by_img: Dict[int, List[dict]] = {}
        texts_by_img: Dict[int, List[dict]] = {}
        chars_by_img: Dict[int, List[dict]] = {}
        for ann in raw.get("annotations", []):
            img_id = int(ann.get("image_id", -1))
            if img_id not in valid_images:
                continue
            cid = int(ann.get("category_id", -1))
            bbox = ann.get("bbox") or [0, 0, 0, 0]
            if cid == balloon_cat:
                if bbox[2] >= 16 and bbox[3] >= 16 and float(ann.get("area", bbox[2] * bbox[3])) >= 280:
                    balloons_by_img.setdefault(img_id, []).append({
                        "bbox": [float(v) for v in bbox],
                        "segmentation": ann["segmentation"],
                    })
            elif cid == text_cat:
                if bbox[2] >= 4 and bbox[3] >= 4:
                    texts_by_img.setdefault(img_id, []).append({
                        "bbox": [float(v) for v in bbox],
                        "segmentation": ann["segmentation"],
                    })
            elif cid in char_cats:
                if bbox[2] >= 20 and bbox[3] >= 20 and float(ann.get("area", bbox[2] * bbox[3])) >= 400:
                    chars_by_img.setdefault(img_id, []).append({
                        "bbox": [float(v) for v in bbox],
                        "segmentation": ann["segmentation"],
                    })

        target_list = val_samples if book in val_books else train_samples
        target_pages = val_pages if book in val_books else train_pages

        for img_id, meta in valid_images.items():
            b_list = balloons_by_img.get(img_id, [])
            t_list = texts_by_img.get(img_id, [])
            c_list = chars_by_img.get(img_id, [])

            if b_list or c_list:
                target_pages.append({
                    "image_path": meta["path"],
                    "book": book,
                    "file_name": meta["file_name"],
                    "width": meta["width"],
                    "height": meta["height"],
                    "balloon_bboxes": [b["bbox"] for b in b_list],
                    "text_bboxes": [t["bbox"] for t in t_list],
                    "char_bboxes": [c["bbox"] for c in c_list],
                })

            if not b_list:
                continue
            stats["kept_pages"] += 1

            for bi_idx, b in enumerate(b_list):
                bx, by, bw, bh = b["bbox"]
                bx2, by2 = bx + bw, by + bh
                pad_nb = 28.0
                nx0, ny0, nx1, ny1 = bx - pad_nb, by - pad_nb, bx2 + pad_nb, by2 + pad_nb
                pad_ch = 48.0
                cx0, cy0, cx1, cy1 = bx - pad_ch, by - pad_ch, bx2 + pad_ch, by2 + pad_ch
                rel_texts = [
                    t["segmentation"]
                    for t in t_list
                    if t["bbox"][0] < bx2 and (t["bbox"][0] + t["bbox"][2]) > bx
                    and t["bbox"][1] < by2 and (t["bbox"][1] + t["bbox"][3]) > by
                ]
                other_balloons = [
                    ob["segmentation"]
                    for oj, ob in enumerate(b_list)
                    if oj != bi_idx
                    and ob["bbox"][0] < nx1 and (ob["bbox"][0] + ob["bbox"][2]) > nx0
                    and ob["bbox"][1] < ny1 and (ob["bbox"][1] + ob["bbox"][3]) > ny0
                ]
                rel_chars = [
                    ch["segmentation"]
                    for ch in c_list
                    if ch["bbox"][0] < cx1 and (ch["bbox"][0] + ch["bbox"][2]) > cx0
                    and ch["bbox"][1] < cy1 and (ch["bbox"][1] + ch["bbox"][3]) > cy0
                ]
                target_list.append({
                    "image_path": meta["path"],
                    "book": book,
                    "file_name": meta["file_name"],
                    "width": meta["width"],
                    "height": meta["height"],
                    "bbox": b["bbox"],
                    "balloon_seg": b["segmentation"],
                    "text_segs": rel_texts,
                    "other_balloon_segs": other_balloons,
                    "char_segs": rel_chars,
                    "balloon_idx": bi_idx,
                    "page_balloons": b_list,
                    "page_texts": t_list,
                    "page_chars": c_list,
                })

    stats["train_balloons"] = len(train_samples)
    stats["val_balloons"] = len(val_samples)
    stats["train_pages_for_neg"] = len(train_pages)
    stats["val_pages_for_neg"] = len(val_pages)

    t_neg = time.time()
    all_pages = train_pages + val_pages
    pad2 = max(8, NEG_EXCLUSION_MARGIN_PX // 2)

    def _precompute_one_page_neg(page: dict) -> None:
        h_img, w_img = int(page["height"]), int(page["width"])
        h2, w2 = max(2, h_img // 2), max(2, w_img // 2)
        forb2 = np.zeros((h2, w2), dtype=np.uint8)
        for bb in page.get("balloon_bboxes", []):
            x0 = max(0, int(bb[0] * 0.5) - pad2)
            y0 = max(0, int(bb[1] * 0.5) - pad2)
            x1 = min(w2, int(math.ceil((bb[0] + bb[2]) * 0.5)) + pad2)
            y1 = min(h2, int(math.ceil((bb[1] + bb[3]) * 0.5)) + pad2)
            if x1 > x0 and y1 > y0:
                forb2[y0:y1, x0:x1] = 1
        for bb in page.get("text_bboxes", []):
            x0 = max(0, int(bb[0] * 0.5) - pad2)
            y0 = max(0, int(bb[1] * 0.5) - pad2)
            x1 = min(w2, int(math.ceil((bb[0] + bb[2]) * 0.5)) + pad2)
            y1 = min(h2, int(math.ceil((bb[1] + bb[3]) * 0.5)) + pad2)
            if x1 > x0 and y1 > y0:
                forb2[y0:y1, x0:x1] = 1

        char_pts = np.empty((0, 2), dtype=np.int16)
        char_bboxes = page.get("char_bboxes", [])
        if char_bboxes:
            char2 = np.zeros((h2, w2), dtype=np.uint8)
            for bb in char_bboxes:
                ix = bb[2] * 0.12
                iy = bb[3] * 0.12
                x0 = max(0, int((bb[0] + ix) * 0.5))
                y0 = max(0, int((bb[1] + iy) * 0.5))
                x1 = min(w2, int(math.ceil((bb[0] + bb[2] - ix) * 0.5)))
                y1 = min(h2, int(math.ceil((bb[1] + bb[3] - iy) * 0.5)))
                if x1 > x0 and y1 > y0:
                    char2[y0:y1, x0:x1] = 1
            ys, xs = np.where((char2 > 0) & (forb2 == 0))
            if len(xs) >= 16:
                step = max(1, len(xs) // 1024)
                char_pts = np.stack([xs[::step] * 2, ys[::step] * 2], axis=1).astype(np.int16)

        safe_bg = (forb2 == 0)
        m2 = min(12, h2 // 4, w2 // 4)
        if m2 > 0:
            safe_bg[:m2, :] = False
            safe_bg[-m2:, :] = False
            safe_bg[:, :m2] = False
            safe_bg[:, -m2:] = False
        bys, bxs = np.where(safe_bg)
        if len(bxs) >= 16:
            step = max(1, len(bxs) // 1024)
            bg_pts = np.stack([bxs[::step] * 2, bys[::step] * 2], axis=1).astype(np.int16)
        else:
            bg_pts = np.array([[w_img // 2, h_img // 2]], dtype=np.int16)

        page["char_pts"] = char_pts
        page["bg_pts"] = bg_pts
        page.pop("balloon_bboxes", None)
        page.pop("text_bboxes", None)
        page.pop("char_bboxes", None)

    for page in all_pages:
        _precompute_one_page_neg(page)
    print(
        f"==> [DATA] Ready! train_balloons={len(train_samples):,}, val_balloons={len(val_samples):,}, "
        f"train_pages={len(train_pages):,}, val_pages={len(val_pages):,}, "
        f"neg_precompute={time.time() - t_neg:.2f}s (margin={NEG_EXCLUSION_MARGIN_PX}px), "
        f"char_cats={stats['resolved_ms92_categories'].get('char_cats')}, "
        f"polluted_images_filtered={stats['filtered_out_polluted_images']:,}",
        flush=True,
    )
    return train_samples, val_samples, train_pages, val_pages, stats


def merge_ms92_open_neck_siblings(
    rgb: np.ndarray,
    inst_mask: np.ndarray,
    item: dict,
    h_img: int,
    w_img: int,
    max_hops: int = 3,
    min_contact_px: int = 12,
    min_white_ratio: float = 0.68,
    white_luma_min: int = CAV_WHITE_LUMA_MIN,
) -> Tuple[np.ndarray, set[int], List[Any], List[Any], List[Any]]:
    """
    Merge MS92 sister balloon chambers connected by an open white neck (up to 3 hops; black-wall-safe).
    Returns: (merged_mask, merged_indices, rel_text_segs, non_merged_other_segs, rel_char_segs).
    """
    page_balloons = item.get("page_balloons")
    page_texts = item.get("page_texts")
    page_chars = item.get("page_chars")
    bi_idx = item.get("balloon_idx")
    if not page_balloons or bi_idx is None or len(page_balloons) <= 1:
        return (
            inst_mask,
            ({int(bi_idx)} if bi_idx is not None else set()),
            list(item.get("text_segs", [])),
            list(item.get("other_balloon_segs", [])),
            list(item.get("char_segs", [])),
        )

    merged_indices: set[int] = {int(bi_idx)}
    cur_mask = inst_mask.copy()
    cur_bbox = list(page_balloons[bi_idx]["bbox"])
    cx0, cy0, cw, ch = cur_bbox
    cx1, cy1 = cx0 + cw, cy0 + ch
    max_span_lim = 0.85 * float(max(w_img, h_img))
    max_area_lim = 0.35 * float(w_img * h_img)
    cur_area = int(cur_mask.sum())

    k3 = np.ones((3, 3), dtype=np.uint8)
    k5 = np.ones((5, 5), dtype=np.uint8)
    decoded_cache: Dict[int, np.ndarray] = {}
    frontier_bboxes: List[Tuple[float, float, float, float]] = [(cx0, cy0, cx1, cy1)]

    for _hop in range(max_hops):
        next_frontier: List[Tuple[float, float, float, float]] = []
        for oj, ob in enumerate(page_balloons):
            if oj in merged_indices:
                continue
            obx, oby, obw, obh = ob["bbox"]
            obx1, oby1 = obx + obw, oby + obh
            near = False
            for fx0, fy0, fx1, fy1 in frontier_bboxes:
                if obx <= fx1 + 10.0 and obx1 >= fx0 - 10.0 and oby <= fy1 + 10.0 and oby1 >= fy0 - 10.0:
                    near = True
                    break
            if not near:
                continue

            nx0, ny0 = min(cx0, obx), min(cy0, oby)
            nx1, ny1 = max(cx1, obx1), max(cy1, oby1)
            if (nx1 - nx0) > max_span_lim or (ny1 - ny0) > max_span_lim:
                continue

            rx0 = max(0, int(math.floor(max(cx0, obx))) - 6)
            ry0 = max(0, int(math.floor(max(cy0, oby))) - 6)
            rx1 = min(w_img, int(math.ceil(min(cx1, obx1))) + 6)
            ry1 = min(h_img, int(math.ceil(min(cy1, oby1))) + 6)
            if rx1 <= rx0 or ry1 <= ry0:
                continue

            om = decoded_cache.get(oj)
            if om is None:
                om = decode_coco_rle(ob["segmentation"], h_img, w_img)
                if om.shape != (h_img, w_img):
                    om = cv2.resize(om, (w_img, h_img), interpolation=cv2.INTER_NEAREST)
                decoded_cache[oj] = om

            cur_sub = cur_mask[ry0:ry1, rx0:rx1]
            om_sub = om[ry0:ry1, rx0:rx1]
            if not cur_sub.any() or not om_sub.any():
                continue

            d_cur3 = cv2.dilate(cur_sub, k3)
            d_om3 = cv2.dilate(om_sub, k3)
            d_cur5 = cv2.dilate(cur_sub, k5)
            d_om5 = cv2.dilate(om_sub, k5)
            between = (d_cur5 & d_om5) & (1 - (cur_sub | om_sub))
            direct_touch = (d_cur3 & om_sub) | (d_om3 & cur_sub)
            contact = (between | direct_touch).astype(np.uint8)
            contact_px = int(contact.sum())
            if contact_px < min_contact_px:
                continue

            sub_rgb = rgb[ry0:ry1, rx0:rx1]
            sub_gray = (
                (54 * sub_rgb[:, :, 0].astype(np.int32)
                 + 183 * sub_rgb[:, :, 1].astype(np.int32)
                 + 19 * sub_rgb[:, :, 2].astype(np.int32) + 128) >> 8
            )
            white_contact_ratio = float((sub_gray[contact > 0] >= white_luma_min).mean())
            if white_contact_ratio < min_white_ratio:
                continue

            between_px = int(between.sum())
            if between_px >= 4:
                between_white_ratio = float((sub_gray[between > 0] >= white_luma_min).mean())
                if between_white_ratio < min_white_ratio:
                    continue

            om_area = int(om.sum())
            if cur_area + om_area > max_area_lim:
                continue

            merged_indices.add(oj)
            cur_mask |= om
            if between_px > 0:
                white_bridge = ((between > 0) & (sub_gray >= white_luma_min)).astype(np.uint8)
                cur_mask[ry0:ry1, rx0:rx1] |= white_bridge
            cur_area = int(cur_mask.sum())
            cx0, cy0, cx1, cy1 = nx0, ny0, nx1, ny1
            next_frontier.append((obx, oby, obx1, oby1))

        if not next_frontier:
            break
        frontier_bboxes = next_frontier

    if len(merged_indices) == 1:
        return (
            cur_mask,
            merged_indices,
            list(item.get("text_segs", [])),
            list(item.get("other_balloon_segs", [])),
            list(item.get("char_segs", [])),
        )

    pad_nb = 28.0
    nx0, ny0, nx1, ny1 = cx0 - pad_nb, cy0 - pad_nb, cx1 + pad_nb, cy1 + pad_nb
    pad_ch = 48.0
    chx0, chy0, chx1, chy1 = cx0 - pad_ch, cy0 - pad_ch, cx1 + pad_ch, cy1 + pad_ch
    rel_texts = [
        t["segmentation"]
        for t in (page_texts or [])
        if t["bbox"][0] < cx1 and (t["bbox"][0] + t["bbox"][2]) > cx0
        and t["bbox"][1] < cy1 and (t["bbox"][1] + t["bbox"][3]) > cy0
    ]
    non_merged_others = [
        ob["segmentation"]
        for oj, ob in enumerate(page_balloons)
        if oj not in merged_indices
        and ob["bbox"][0] < nx1 and (ob["bbox"][0] + ob["bbox"][2]) > nx0
        and ob["bbox"][1] < ny1 and (ob["bbox"][1] + ob["bbox"][3]) > ny0
    ]
    rel_chars = [
        ch["segmentation"]
        for ch in (page_chars or [])
        if ch["bbox"][0] < chx1 and (ch["bbox"][0] + ch["bbox"][2]) > chx0
        and ch["bbox"][1] < chy1 and (ch["bbox"][1] + ch["bbox"][3]) > chy0
    ]
    return cur_mask, merged_indices, rel_texts, non_merged_others, rel_chars


# ------------------------------------------------------------------------------
# 5. Procedural Extreme Synthesizer v3 (256/320 Scaled + Dual-Head own_rim GT)
#    Mix: 22% conjoined_chain, 16% spiky_burst, 12% uniflash_black_bg,
#         18% short_round_exclamation, 12% rect_narration, 10% touching_pair,
#         10% wedge_corner/thin_tail/open_cloud
# ------------------------------------------------------------------------------

def _draw_thick_spiky_burst_layer(
    canvas_white: np.ndarray,
    canvas_rim: np.ndarray,
    cx: float,
    cy: float,
    rx: float,
    ry: float,
    n_spikes: int,
    s_ratio: float,
    rng: random.Random,
) -> None:
    """Draw a manga solid tapered thick-black-spike explosion bubble onto white-cavity & rim masks."""
    out_size = canvas_white.shape[0]
    # Outer solid black tapered spike polygon (thick base 5..16*sRatio tapering to crisp point)
    outer_pts = []
    inner_pts = []
    for i in range(n_spikes * 2):
        ang = (i / float(n_spikes * 2)) * 2.0 * math.pi + rng.uniform(-0.04, 0.04)
        if i % 2 == 0:
            # Spike tip
            tip_ext = rng.uniform(1.26, 1.56)
            spike_rim_t = rng.uniform(5.0, 16.0) * s_ratio
            ox = cx + math.cos(ang) * (rx * tip_ext)
            oy = cy + math.sin(ang) * (ry * tip_ext)
            # Inner white cavity reaches partway into the spike leaving a thick tapered black tip & walls
            in_rx = max(10.0 * s_ratio, rx * tip_ext - spike_rim_t)
            in_ry = max(10.0 * s_ratio, ry * tip_ext - spike_rim_t)
            ix = cx + math.cos(ang) * in_rx
            iy = cy + math.sin(ang) * in_ry
        else:
            # Valley between spikes
            val_ext = rng.uniform(0.76, 0.92)
            val_rim_t = rng.uniform(3.5, 9.0) * s_ratio
            ox = cx + math.cos(ang) * (rx * val_ext + val_rim_t * 0.5)
            oy = cy + math.sin(ang) * (ry * val_ext + val_rim_t * 0.5)
            ix = cx + math.cos(ang) * max(8.0 * s_ratio, rx * val_ext - val_rim_t * 0.5)
            iy = cy + math.sin(ang) * max(8.0 * s_ratio, ry * val_ext - val_rim_t * 0.5)
        outer_pts.append([int(np.clip(round_half_up(ox), 2, out_size - 3)), int(np.clip(round_half_up(oy), 2, out_size - 3))])
        inner_pts.append([int(np.clip(round_half_up(ix), 3, out_size - 4)), int(np.clip(round_half_up(iy), 3, out_size - 4))])

    outer_arr = np.array(outer_pts, dtype=np.int32)
    inner_arr = np.array(inner_pts, dtype=np.int32)
    tmp_outer = np.zeros((out_size, out_size), dtype=np.uint8)
    tmp_inner = np.zeros((out_size, out_size), dtype=np.uint8)
    cv2.fillPoly(tmp_outer, [outer_arr], 1)
    cv2.fillPoly(tmp_inner, [inner_arr], 1)
    # Guarantee clean solid central white oval inside burst
    cv2.ellipse(
        tmp_inner,
        (round_half_up(cx), round_half_up(cy)),
        (max(8, round_half_up(rx * 0.62)), max(8, round_half_up(ry * 0.62))),
        0, 0, 360, 1, -1,
    )
    tmp_outer |= tmp_inner
    canvas_rim |= tmp_outer
    canvas_white |= tmp_inner


def synthesize_procedural_extreme_sample(
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    rng: random.Random,
    out_size: int = 256,
    force_style: Optional[str] = None,
    force_bg: Optional[str] = None,
    force_submode: Optional[str] = None,
    force_hard_barrier: Optional[bool] = None,
    force_enclosed_text: bool = False,
    return_enclosed_mask: bool = False,
) -> Any:
    """
    v3 Procedural Extreme Bubble Synthesizer (scales cleanly for S in {256, 320}):
      Returns (rgb, gt_sticker, own_rim, text_mask, inter_barrier)
      [or 6-tuple with enclosed_mask when return_enclosed_mask=True].
    """
    s_ratio = float(out_size) / 256.0
    k3 = get_ellipse_kernel(3, s_ratio)
    k5 = get_ellipse_kernel(5, s_ratio)
    k9 = get_ellipse_kernel(9, s_ratio)

    if force_style is not None:
        style = force_style
    else:
        r_st = rng.random()
        if r_st < 0.22:
            style = "conjoined_chain"
        elif r_st < 0.38:
            style = "spiky_burst"
        elif r_st < 0.50:
            style = "uniflash_black_bg"
        elif r_st < 0.68:
            style = "short_round_exclamation"
        elif r_st < 0.80:
            style = "rect_narration"
        elif r_st < 0.90:
            style = "touching_pair"
        elif r_st < 0.935:
            style = "wedge_corner"
        elif r_st < 0.97:
            style = "thin_tail"
        else:
            style = "open_cloud"

    # Background generation
    if force_bg is not None:
        bg_type = force_bg
    elif style == "uniflash_black_bg":
        bg_type = "pure_black" if rng.random() < 0.75 else "half_black_gutter"
    elif style == "spiky_burst":
        r_bg = rng.random()
        if r_bg < 0.45:
            bg_type = "white"
        elif r_bg < 0.72:
            bg_type = "halftone"
        elif r_bg < 0.90:
            bg_type = "speedlines"
        else:
            bg_type = "color_panel"
    else:
        r_bg = rng.random()
        if r_bg < 0.16:
            bg_type = "pure_black"
        elif r_bg < 0.42:
            bg_type = "halftone"
        elif r_bg < 0.66:
            bg_type = "speedlines"
        elif r_bg < 0.84:
            bg_type = "color_panel"
        else:
            bg_type = "white"

    external_dark_mass = np.zeros((out_size, out_size), dtype=np.uint8)
    if bg_type == "pure_black":
        rgb = np.full((out_size, out_size, 3), rng.randint(4, 24), dtype=np.uint8)
        external_dark_mass[:] = 1
    elif bg_type == "half_black_gutter":
        # 25% of uniflash_black_bg: half black panel crossing a white panel gutter / adjacent bright panel
        dark_val = rng.randint(4, 22)
        white_val = rng.randint(238, 255)
        rgb = np.full((out_size, out_size, 3), dark_val, dtype=np.uint8)
        external_dark_mass[:] = 1
        vertical_split = rng.random() < 0.60
        gutter_w = round_half_up(rng.uniform(12.0, 28.0) * s_ratio)
        if vertical_split:
            split_x = round_half_up(out_size * rng.uniform(0.62, 0.80))
            if rng.random() < 0.5:
                rgb[:, split_x:min(out_size, split_x + gutter_w)] = white_val
                external_dark_mass[:, split_x:min(out_size, split_x + gutter_w)] = 0
                if split_x + gutter_w < out_size:
                    rgb[:, split_x + gutter_w:] = rng.randint(218, 252)
                    external_dark_mass[:, split_x + gutter_w:] = 0
                    cv2.line(rgb, (split_x, 0), (split_x, out_size - 1), (dark_val,) * 3, max(2, round_half_up(3.0 * s_ratio)))
            else:
                lx = out_size - split_x
                rgb[:, max(0, lx - gutter_w):lx] = white_val
                external_dark_mass[:, max(0, lx - gutter_w):lx] = 0
                if lx - gutter_w > 0:
                    rgb[:, :lx - gutter_w] = rng.randint(218, 252)
                    external_dark_mass[:, :lx - gutter_w] = 0
        else:
            split_y = round_half_up(out_size * rng.uniform(0.64, 0.82))
            rgb[split_y:min(out_size, split_y + gutter_w), :] = white_val
            external_dark_mass[split_y:min(out_size, split_y + gutter_w), :] = 0
            if split_y + gutter_w < out_size:
                rgb[split_y + gutter_w:, :] = rng.randint(218, 252)
                external_dark_mass[split_y + gutter_w:, :] = 0
    else:
        rgb = np.full((out_size, out_size, 3), rng.randint(220, 255), dtype=np.uint8)
        if bg_type == "halftone":
            yy, xx = np.mgrid[0:out_size, 0:out_size]
            step = rng.choice([4, 5, 6])
            dots = ((xx % step < 2) & (yy % step < 2)).astype(np.uint8)
            rgb[dots > 0] = rng.randint(65, 145)
        elif bg_type == "speedlines":
            for _ in range(rng.randint(22, 55)):
                x0, y0 = rng.randint(-40, out_size + 40), rng.randint(-40, out_size + 40)
                ang = rng.uniform(0, 2 * math.pi)
                ln = 320.0 * s_ratio
                x1, y1 = int(x0 + math.cos(ang) * ln), int(y0 + math.sin(ang) * ln)
                cv2.line(rgb, (x0, y0), (x1, y1), (rng.randint(20, 95),) * 3, rng.randint(1, 3))
        elif bg_type == "color_panel":
            c1 = np.array([rng.randint(120, 240), rng.randint(120, 240), rng.randint(120, 240)], dtype=np.float32)
            c2 = np.array([rng.randint(95, 232), rng.randint(95, 232), rng.randint(95, 232)], dtype=np.float32)
            t = np.linspace(0, 1, out_size, dtype=np.float32)[:, None, None]
            grad = np.clip(c1 * (1 - t) + c2 * t, 0, 255).astype(np.uint8)
            rgb = np.repeat(grad, out_size, axis=1).copy()

    gt = np.zeros((out_size, out_size), dtype=np.uint8)
    own_rim = np.zeros((out_size, out_size), dtype=np.uint8)
    other_mask = np.zeros((out_size, out_size), dtype=np.uint8)
    text_mask = np.zeros((out_size, out_size), dtype=np.uint8)
    enclosed_mask = np.zeros((out_size, out_size), dtype=np.uint8)
    custom_barrier: Optional[np.ndarray] = None

    cx = out_size * 0.5 + rng.uniform(-20.0, 20.0) * s_ratio
    cy = out_size * 0.5 + rng.uniform(-20.0, 20.0) * s_ratio
    rx = rng.uniform(44.0, 82.0) * s_ratio
    ry = rng.uniform(50.0, 88.0) * s_ratio
    border_col = (rng.randint(0, 26),) * 3
    fill_col = (rng.randint(242, 255),) * 3
    thick = max(2, round_half_up(rng.uniform(2.0, 3.8) * s_ratio))

    if style == "conjoined_chain":
        # 40% 3..7px 45-deg narrow diagonal neck, 30% Y-shape 3-chamber branch, 15% broken-line multi-chamber, 15% L/H/V chain
        if force_submode is not None:
            submode = force_submode
        else:
            r_sm = rng.random()
            if r_sm < 0.40:
                submode = "diag45_narrow"
            elif r_sm < 0.70:
                submode = "y_branch"
            elif r_sm < 0.85:
                submode = "broken_multi"
            else:
                submode = "classic_chain"

        chambers: List[Tuple[int, int, int, int]] = []
        edges: List[Tuple[int, int, int]] = []  # (idx_a, idx_b, neck_thickness)
        if submode == "diag45_narrow":
            n_ch = rng.choice([2, 2, 3])
            sx_dir = rng.choice([-1.0, 1.0])
            sy_dir = rng.choice([-1.0, 1.0])
            pts_raw: List[Tuple[float, float, float, float]] = []
            px_c, py_c = 0.0, 0.0
            cur_r = rng.uniform(34.0, 48.0) * s_ratio if n_ch == 2 else rng.uniform(26.0, 36.0) * s_ratio
            pts_raw.append((px_c, py_c, cur_r, cur_r * rng.uniform(0.92, 1.15)))
            for ci in range(1, n_ch):
                nr = rng.uniform(30.0, 46.0) * s_ratio if n_ch == 2 else rng.uniform(24.0, 36.0) * s_ratio
                gap = (cur_r + nr) * rng.uniform(0.76, 0.92)  # distinct narrow diagonal neck
                px_c += sx_dir * gap * 0.7071
                py_c += sy_dir * gap * 0.7071
                pts_raw.append((px_c, py_c, nr, nr * rng.uniform(0.92, 1.15)))
                cur_r = nr
            min_x = min(p[0] - p[2] for p in pts_raw)
            max_x = max(p[0] + p[2] for p in pts_raw)
            min_y = min(p[1] - p[3] for p in pts_raw)
            max_y = max(p[1] + p[3] for p in pts_raw)
            sc = min(1.0, (rng.uniform(176.0, 212.0) * s_ratio) / max(1.0, max_x - min_x, max_y - min_y))
            mid_x, mid_y = 0.5 * (min_x + max_x), 0.5 * (min_y + max_y)
            off_x = out_size * 0.5 + rng.uniform(-10.0, 10.0) * s_ratio
            off_y = out_size * 0.5 + rng.uniform(-10.0, 10.0) * s_ratio
            for p0x, p0y, prx, pry in pts_raw:
                icx = round_half_up(np.clip((p0x - mid_x) * sc + off_x, 24.0 * s_ratio, out_size - 25.0 * s_ratio))
                icy = round_half_up(np.clip((p0y - mid_y) * sc + off_y, 24.0 * s_ratio, out_size - 25.0 * s_ratio))
                chambers.append((icx, icy, max(16, round_half_up(prx * sc)), max(16, round_half_up(pry * sc))))
            for ci in range(len(chambers) - 1):
                neck_t = max(3, round_half_up(rng.uniform(3.0, 7.0) * s_ratio))
                edges.append((ci, ci + 1, neck_t))
        elif submode == "y_branch":
            # Y-shaped 3-chamber branching bubble: center hub + 3 branches (or stem + 2 upper arms)
            base_ang = rng.uniform(0, 2.0 * math.pi)
            hub_rx = round_half_up(rng.uniform(26.0, 34.0) * s_ratio)
            hub_ry = round_half_up(rng.uniform(28.0, 36.0) * s_ratio)
            hcx = round_half_up(out_size * 0.5 + rng.uniform(-10.0, 10.0) * s_ratio)
            hcy = round_half_up(out_size * 0.5 + rng.uniform(-10.0, 10.0) * s_ratio)
            chambers.append((hcx, hcy, hub_rx, hub_ry))
            for bi_arm in range(3):
                ang = base_ang + bi_arm * (2.0 * math.pi / 3.0) + rng.uniform(-0.22, 0.22)
                arx = round_half_up(rng.uniform(24.0, 34.0) * s_ratio)
                ary = round_half_up(rng.uniform(26.0, 36.0) * s_ratio)
                dist = rng.uniform(46.0, 62.0) * s_ratio
                acx = round_half_up(np.clip(hcx + math.cos(ang) * dist, arx + 12, out_size - arx - 12))
                acy = round_half_up(np.clip(hcy + math.sin(ang) * dist, ary + 12, out_size - ary - 12))
                chambers.append((acx, acy, arx, ary))
                neck_t = max(5, round_half_up(rng.uniform(7.0, 15.0) * s_ratio))
                edges.append((0, bi_arm + 1, neck_t))
        else:
            n_chambers = rng.randint(2, 4) if submode == "classic_chain" else rng.randint(2, 3)
            layout = rng.choice(["l_shape", "stair_diag", "horiz", "vert"])
            cur_rx = rng.uniform(28.0, 44.0) * s_ratio if n_chambers >= 3 else rng.uniform(36.0, 52.0) * s_ratio
            cur_ry = rng.uniform(32.0, 48.0) * s_ratio if n_chambers >= 3 else rng.uniform(40.0, 58.0) * s_ratio
            pts_raw = [(0.0, 0.0, cur_rx, cur_ry)]
            px_c, py_c = 0.0, 0.0
            dir_x, dir_y = rng.choice([-1.0, 1.0]), rng.choice([-1.0, 1.0])
            for ci in range(1, n_chambers):
                nrx = rng.uniform(24.0, 42.0) * s_ratio if n_chambers >= 3 else rng.uniform(32.0, 50.0) * s_ratio
                nry = rng.uniform(28.0, 46.0) * s_ratio if n_chambers >= 3 else rng.uniform(36.0, 54.0) * s_ratio
                if layout == "horiz":
                    step_x, step_y = dir_x * (cur_rx + nrx) * rng.uniform(0.58, 0.76), rng.uniform(-14.0, 14.0) * s_ratio
                elif layout == "vert":
                    step_x, step_y = rng.uniform(-14.0, 14.0) * s_ratio, dir_y * (cur_ry + nry) * rng.uniform(0.58, 0.76)
                elif layout == "l_shape":
                    if ci % 2 == 1:
                        step_x, step_y = dir_x * (cur_rx + nrx) * rng.uniform(0.56, 0.74), rng.uniform(-10.0, 10.0) * s_ratio
                    else:
                        step_x, step_y = rng.uniform(-10.0, 10.0) * s_ratio, dir_y * (cur_ry + nry) * rng.uniform(0.56, 0.74)
                else:
                    step_x = dir_x * (cur_rx + nrx) * rng.uniform(0.48, 0.66)
                    step_y = dir_y * (cur_ry + nry) * rng.uniform(0.48, 0.66)
                px_c += step_x
                py_c += step_y
                pts_raw.append((px_c, py_c, nrx, nry))
                cur_rx, cur_ry = nrx, nry

            min_x = min(p[0] - p[2] for p in pts_raw)
            max_x = max(p[0] + p[2] for p in pts_raw)
            min_y = min(p[1] - p[3] for p in pts_raw)
            max_y = max(p[1] + p[3] for p in pts_raw)
            sc = min(1.0, (rng.uniform(168.0, 212.0) * s_ratio) / max(1.0, max_x - min_x, max_y - min_y))
            mid_x, mid_y = 0.5 * (min_x + max_x), 0.5 * (min_y + max_y)
            off_x = out_size * 0.5 + rng.uniform(-12.0, 12.0) * s_ratio
            off_y = out_size * 0.5 + rng.uniform(-12.0, 12.0) * s_ratio
            for p0x, p0y, prx, pry in pts_raw:
                icx = round_half_up(np.clip((p0x - mid_x) * sc + off_x, 22.0 * s_ratio, out_size - 23.0 * s_ratio))
                icy = round_half_up(np.clip((p0y - mid_y) * sc + off_y, 22.0 * s_ratio, out_size - 23.0 * s_ratio))
                chambers.append((icx, icy, max(16, round_half_up(prx * sc)), max(16, round_half_up(pry * sc))))
            for ci in range(len(chambers) - 1):
                c1x, c1y, c1rx, c1ry = chambers[ci]
                c2x, c2y, c2rx, c2ry = chambers[ci + 1]
                neck_t = max(8, round_half_up(min(c1rx, c1ry, c2rx, c2ry) * rng.uniform(0.38, 0.68)))
                edges.append((ci, ci + 1, neck_t))

        body_white = np.zeros((out_size, out_size), dtype=np.uint8)
        for icx, icy, irx, iry in chambers:
            cv2.ellipse(body_white, (icx, icy), (irx, iry), 0, 0, 360, 1, -1)
        for ia, ib, neck_t in edges:
            cv2.line(body_white, (chambers[ia][0], chambers[ia][1]), (chambers[ib][0], chambers[ib][1]), 1, neck_t)

        if rng.random() < 0.40:
            tcx, tcy, trx, try_ = rng.choice([chambers[0], chambers[-1]])
            ang = rng.uniform(0, 2 * math.pi)
            b1 = (int(tcx + math.cos(ang - 0.16) * trx * 0.80), int(tcy + math.sin(ang - 0.16) * try_ * 0.80))
            b2 = (int(tcx + math.cos(ang + 0.16) * trx * 0.80), int(tcy + math.sin(ang + 0.16) * try_ * 0.80))
            tip = (
                int(np.clip(tcx + math.cos(ang) * (trx + rng.uniform(14.0, 26.0) * s_ratio), 4, out_size - 5)),
                int(np.clip(tcy + math.sin(ang) * (try_ + rng.uniform(14.0, 26.0) * s_ratio), 4, out_size - 5)),
            )
            cv2.fillPoly(body_white, [np.array([b1, b2, tip], dtype=np.int32)], 1)

        # 55% adjacent independent distractor bubble separated by crisp 1-2px antialiased black wall
        neighbor_chamber: Optional[Tuple[int, int, int, int]] = None
        if rng.random() < 0.55:
            anchor = rng.choice(chambers)
            acx, acy, arx, ary = anchor
            nb_ang = rng.choice([math.pi * 0.25, math.pi * 0.75, -math.pi * 0.25, -math.pi * 0.75, 0.0, math.pi, math.pi * 0.5, -math.pi * 0.5]) + rng.uniform(-0.14, 0.14)
            nb_rx = max(20, round_half_up(arx * rng.uniform(0.85, 1.15)))
            nb_ry = max(22, round_half_up(ary * rng.uniform(0.85, 1.15)))
            nb_cx = round_half_up(acx + math.cos(nb_ang) * (arx + nb_rx) * rng.uniform(0.84, 0.96))
            nb_cy = round_half_up(acy + math.sin(nb_ang) * (ary + nb_ry) * rng.uniform(0.84, 0.96))
            nb_mask_tmp = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(nb_mask_tmp, (nb_cx, nb_cy), (nb_rx, nb_ry), 0, 0, 360, 1, -1)
            if int((nb_mask_tmp & (1 - body_white)).sum()) >= round_half_up(500.0 * s_ratio * s_ratio):
                nb_thick = rng.choice([1, 2])
                rgb[nb_mask_tmp > 0] = fill_col
                cv2.ellipse(rgb, (nb_cx, nb_cy), (nb_rx, nb_ry), 0, 0, 360, border_col, nb_thick, cv2.LINE_AA)
                other_mask = (nb_mask_tmp & (1 - body_white)).astype(np.uint8)
                neighbor_chamber = (nb_cx, nb_cy, nb_rx, nb_ry)

        chain_thick = rng.choice([1, 2, 2, 3]) if submode == "diag45_narrow" else rng.choice([2, 2, 3])
        rgb[body_white > 0] = fill_col
        cnts, _ = cv2.findContours(body_white, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        rim_draw = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.drawContours(rgb, cnts, -1, border_col, chain_thick, cv2.LINE_AA)
        cv2.drawContours(rim_draw, cnts, -1, 1, max(2, chain_thick))
        if submode == "broken_multi" and cnts:
            cnt_main = max(cnts, key=len)
            if len(cnt_main) > 20:
                for _ in range(rng.randint(2, 4)):
                    idx_p = rng.randint(0, len(cnt_main) - 1)
                    gx_e, gy_e = int(cnt_main[idx_p][0][0]), int(cnt_main[idx_p][0][1])
                    rad_e = round_half_up(rng.uniform(4.0, 11.0) * s_ratio)
                    cv2.circle(rgb, (gx_e, gy_e), rad_e, fill_col, -1)
                    cv2.circle(rim_draw, (gx_e, gy_e), rad_e, 0, -1)

        own_rim = (rim_draw & (1 - other_mask)).astype(np.uint8)
        gt = (body_white | own_rim).astype(np.uint8)
        other_mask &= (1 - gt)

        if neighbor_chamber is not None and other_mask.sum() >= round_half_up(500.0 * s_ratio * s_ratio):
            rgb, _ = render_chinese_scanlation_in_crop(rgb, other_mask, np.zeros_like(other_mask), sc_fonts, tc_fonts, rng)

        for idx_ch, (icx, icy, irx, iry) in enumerate(chambers):
            lobe_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(lobe_mask, (icx, icy), (max(10, irx - 2), max(10, iry - 2)), 0, 0, 360, 1, -1)
            lobe_mask &= body_white
            if lobe_mask.sum() >= round_half_up(280.0 * s_ratio * s_ratio):
                rgb, lobe_txt, lobe_enc = render_chinese_scanlation_in_crop(
                    rgb, lobe_mask, np.zeros_like(lobe_mask), sc_fonts, tc_fonts, rng,
                    force_enclosed=(force_enclosed_text and idx_ch == 0),
                    return_enclosed_mask=True,
                )
                text_mask |= lobe_txt
                enclosed_mask |= lobe_enc

    elif style == "spiky_burst":
        # White/light-gray bg solid tapered thick-black-spike explosion (5..16*sRatio),
        # 35% double conjoined burst, 50% spike tips touching thick panel frame or character black hair barrier!
        burst_white = np.zeros((out_size, out_size), dtype=np.uint8)
        burst_outer = np.zeros((out_size, out_size), dtype=np.uint8)
        is_double = (force_submode == "double_burst") or (force_submode is None and rng.random() < 0.35)

        if is_double:
            ang_d = rng.uniform(0, 2.0 * math.pi)
            r1x = rng.uniform(34.0, 48.0) * s_ratio
            r1y = rng.uniform(36.0, 52.0) * s_ratio
            r2x = rng.uniform(28.0, 42.0) * s_ratio
            r2y = rng.uniform(30.0, 44.0) * s_ratio
            sep = (r1x + r2x) * rng.uniform(0.68, 0.85)
            c1x = out_size * 0.5 - math.cos(ang_d) * sep * 0.45
            c1y = out_size * 0.5 - math.sin(ang_d) * sep * 0.45
            c2x = out_size * 0.5 + math.cos(ang_d) * sep * 0.55
            c2y = out_size * 0.5 + math.sin(ang_d) * sep * 0.55
            _draw_thick_spiky_burst_layer(burst_white, burst_outer, c1x, c1y, r1x, r1y, rng.randint(12, 18), s_ratio, rng)
            _draw_thick_spiky_burst_layer(burst_white, burst_outer, c2x, c2y, r2x, r2y, rng.randint(10, 16), s_ratio, rng)
            cv2.line(burst_white, (round_half_up(c1x), round_half_up(c1y)), (round_half_up(c2x), round_half_up(c2y)), 1, max(8, round_half_up(14.0 * s_ratio)))
            burst_outer |= burst_white
        else:
            brx = rng.uniform(44.0, 66.0) * s_ratio
            bry = rng.uniform(48.0, 72.0) * s_ratio
            bcx = out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio
            bcy = out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio
            _draw_thick_spiky_burst_layer(burst_white, burst_outer, bcx, bcy, brx, bry, rng.randint(14, 24), s_ratio, rng)

        # Optional 50% hard barrier: character black hair mass or thick panel frame touching spike tips!
        want_barrier = force_hard_barrier if force_hard_barrier is not None else (rng.random() < 0.50)
        hard_barrier_region = np.zeros((out_size, out_size), dtype=np.uint8)
        if want_barrier:
            side = rng.choice(["left", "right", "top", "bottom"])
            ys_b, xs_b = np.where(burst_outer > 0)
            bx0, bx1 = int(xs_b.min()), int(xs_b.max())
            by0, by1 = int(ys_b.min()), int(ys_b.max())
            hair_col = (rng.randint(2, 22),) * 3
            if rng.random() < 0.65:
                # Large solid black character hair mass hugging and touching outer spike tips
                if side == "left":
                    hx1 = max(8, bx0 + round_half_up(rng.uniform(2.0, 10.0) * s_ratio))
                    pts = [[0, 0], [hx1, 0]]
                    for k_i in range(1, 9):
                        py_h = int(round(k_i * out_size / 9.0))
                        px_h = hx1 + round_half_up(rng.uniform(-12.0, 14.0) * s_ratio)
                        pts.append([int(np.clip(px_h, 4, out_size - 4)), py_h])
                    pts.extend([[hx1, out_size - 1], [0, out_size - 1]])
                elif side == "right":
                    hx0 = min(out_size - 9, bx1 - round_half_up(rng.uniform(2.0, 10.0) * s_ratio))
                    pts = [[out_size - 1, 0], [hx0, 0]]
                    for k_i in range(1, 9):
                        py_h = int(round(k_i * out_size / 9.0))
                        px_h = hx0 + round_half_up(rng.uniform(-14.0, 12.0) * s_ratio)
                        pts.append([int(np.clip(px_h, 4, out_size - 4)), py_h])
                    pts.extend([[hx0, out_size - 1], [out_size - 1, out_size - 1]])
                elif side == "top":
                    hy1 = max(8, by0 + round_half_up(rng.uniform(2.0, 10.0) * s_ratio))
                    pts = [[0, 0], [out_size - 1, 0], [out_size - 1, hy1]]
                    for k_i in range(8, 0, -1):
                        px_h = int(round(k_i * out_size / 9.0))
                        py_h = hy1 + round_half_up(rng.uniform(-12.0, 14.0) * s_ratio)
                        pts.append([px_h, int(np.clip(py_h, 4, out_size - 4))])
                    pts.append([0, hy1])
                else:
                    hy0 = min(out_size - 9, by1 - round_half_up(rng.uniform(2.0, 10.0) * s_ratio))
                    pts = [[0, out_size - 1], [out_size - 1, out_size - 1], [out_size - 1, hy0]]
                    for k_i in range(8, 0, -1):
                        px_h = int(round(k_i * out_size / 9.0))
                        py_h = hy0 + round_half_up(rng.uniform(-14.0, 12.0) * s_ratio)
                        pts.append([px_h, int(np.clip(py_h, 4, out_size - 4))])
                    pts.append([0, hy0])
                cv2.fillPoly(hard_barrier_region, [np.array(pts, dtype=np.int32)], 1)
            else:
                # Thick solid black panel border touching spike tips
                ft = max(4, round_half_up(rng.uniform(5.0, 11.0) * s_ratio))
                if side == "left":
                    x_f = max(4, bx0 + round_half_up(2.0 * s_ratio))
                    cv2.line(hard_barrier_region, (x_f, 0), (x_f, out_size - 1), 1, ft)
                elif side == "right":
                    x_f = min(out_size - 5, bx1 - round_half_up(2.0 * s_ratio))
                    cv2.line(hard_barrier_region, (x_f, 0), (x_f, out_size - 1), 1, ft)
                elif side == "top":
                    y_f = max(4, by0 + round_half_up(2.0 * s_ratio))
                    cv2.line(hard_barrier_region, (0, y_f), (out_size - 1, y_f), 1, ft)
                else:
                    y_f = min(out_size - 5, by1 - round_half_up(2.0 * s_ratio))
                    cv2.line(hard_barrier_region, (0, y_f), (out_size - 1, y_f), 1, ft)

            # Never overwrite the white bubble interior with external hair
            hard_barrier_region &= (1 - cv2.dilate(burst_white, k3))
            rgb[hard_barrier_region > 0] = hair_col
            external_dark_mass |= hard_barrier_region

        # Draw explosion spikes on top; external hair remains strictly outside own_rim & gt!
        own_rim = ((burst_outer > 0) & (burst_white == 0)).astype(np.uint8)
        rgb[own_rim > 0] = border_col
        rgb[burst_white > 0] = fill_col
        gt = (burst_white | own_rim).astype(np.uint8)
        # Hard barrier strictly outside gt
        ext_hair_only = (hard_barrier_region & (1 - gt)).astype(np.uint8)
        if ext_hair_only.any():
            custom_barrier = (cv2.dilate(gt, get_ellipse_kernel(15, s_ratio)) & ext_hair_only).astype(np.uint8)
            if not custom_barrier.any():
                custom_barrier = ext_hair_only

    elif style == "uniflash_black_bg":
        # 75% pure black bg / 25% half black bg crossing white panel gutter;
        # 75% 140..240 radiating B/W urchin needles (uniflash) + 25% jagged white burst on black panel;
        # 35% double conjoined, 45% tight distractor bubble on same black panel;
        # gt includes k5 protective black cushion; own_rim marks outer needle ring dark pixels + k5 cushion;
        # inter_barrier sits immediately outside k5 cushion (k9 outer ring + neighbor contact)!
        if force_submode == "urchin":
            is_urchin = True
        elif force_submode == "jagged_white":
            is_urchin = False
        else:
            is_urchin = rng.random() < 0.75

        is_double = rng.random() < 0.35
        has_distractor = rng.random() < 0.45

        centers: List[Tuple[float, float, float, float]] = []
        if is_double:
            ang_d = rng.uniform(0, 2.0 * math.pi)
            r1x = rng.uniform(32.0, 44.0) * s_ratio
            r1y = rng.uniform(36.0, 48.0) * s_ratio
            r2x = rng.uniform(26.0, 38.0) * s_ratio
            r2y = rng.uniform(30.0, 42.0) * s_ratio
            sep = (r1x + r2x) * rng.uniform(0.70, 0.88)
            centers.append((out_size * 0.5 - math.cos(ang_d) * sep * 0.45, out_size * 0.5 - math.sin(ang_d) * sep * 0.45, r1x, r1y))
            centers.append((out_size * 0.5 + math.cos(ang_d) * sep * 0.55, out_size * 0.5 + math.sin(ang_d) * sep * 0.55, r2x, r2y))
        else:
            urx = rng.uniform(42.0, 64.0) * s_ratio
            ury = rng.uniform(48.0, 72.0) * s_ratio
            ucx = out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio
            ucy = out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio
            centers.append((ucx, ucy, urx, ury))

        white_body = np.zeros((out_size, out_size), dtype=np.uint8)
        needle_layer = np.zeros((out_size, out_size), dtype=np.uint8)
        dark_needle_ink = (rng.randint(4, 24),) * 3

        if is_urchin:
            # Draw 140..240 radiating alternating B/W needles around the cavity
            n_rays = rng.randint(140, 240)
            for ucx, ucy, urx, ury in centers:
                cv2.ellipse(white_body, (round_half_up(ucx), round_half_up(ucy)), (round_half_up(urx * 0.88), round_half_up(ury * 0.88)), 0, 0, 360, 1, -1)
                for ri in range(n_rays):
                    ang = (ri / float(n_rays)) * 2.0 * math.pi + rng.uniform(-0.008, 0.008)
                    ray_len = rng.uniform(1.12, 1.38)
                    p0 = (round_half_up(ucx + math.cos(ang) * urx * 0.72), round_half_up(ucy + math.sin(ang) * ury * 0.72))
                    p1 = (
                        int(np.clip(round_half_up(ucx + math.cos(ang) * urx * ray_len), 3, out_size - 4)),
                        int(np.clip(round_half_up(ucy + math.sin(ang) * ury * ray_len), 3, out_size - 4)),
                    )
                    if ri % 2 == 0:
                        cv2.line(needle_layer, p0, p1, 1, max(1, round_half_up(1.2 * s_ratio)), cv2.LINE_AA)
            if len(centers) == 2:
                cv2.line(
                    white_body,
                    (round_half_up(centers[0][0]), round_half_up(centers[0][1])),
                    (round_half_up(centers[1][0]), round_half_up(centers[1][1])),
                    1,
                    max(10, round_half_up(16.0 * s_ratio)),
                )
            # Optional distractor bubble on the same black panel
            if has_distractor:
                a0x, a0y, a0rx, a0ry = centers[0]
                d_ang = rng.uniform(0, 2.0 * math.pi)
                drx = round_half_up(rng.uniform(22.0, 34.0) * s_ratio)
                dry = round_half_up(rng.uniform(24.0, 38.0) * s_ratio)
                dcx = round_half_up(a0x + math.cos(d_ang) * (a0rx * 1.45 + drx * 1.15))
                dcy = round_half_up(a0y + math.sin(d_ang) * (a0ry * 1.45 + dry * 1.15))
                tmp_nb = np.zeros((out_size, out_size), dtype=np.uint8)
                cv2.ellipse(tmp_nb, (dcx, dcy), (drx, dry), 0, 0, 360, 1, -1)
                hull_tmp = cv2.morphologyEx((white_body | needle_layer).astype(np.uint8), cv2.MORPH_CLOSE, k9)
                if int((tmp_nb & (1 - cv2.dilate(hull_tmp, k5))).sum()) >= round_half_up(360.0 * s_ratio * s_ratio):
                    other_mask = (tmp_nb & (1 - cv2.dilate(hull_tmp, k5))).astype(np.uint8)
                    rgb[other_mask > 0] = fill_col
                    rgb, _ = render_chinese_scanlation_in_crop(rgb, other_mask, np.zeros_like(other_mask), sc_fonts, tc_fonts, rng)

            # Render bright needles and white inner core on black panel
            rgb[needle_layer > 0] = fill_col
            rgb[white_body > 0] = fill_col
            # Add alternating dark inner strokes cutting into outer needle ring for crisp urchin look
            for ucx, ucy, urx, ury in centers:
                for ri in range(0, n_rays, 2):
                    ang = (ri / float(n_rays)) * 2.0 * math.pi
                    p_in = (round_half_up(ucx + math.cos(ang) * urx * 0.80), round_half_up(ucy + math.sin(ang) * ury * 0.80))
                    p_out = (
                        int(np.clip(round_half_up(ucx + math.cos(ang) * urx * 1.32), 2, out_size - 3)),
                        int(np.clip(round_half_up(ucy + math.sin(ang) * ury * 1.32), 2, out_size - 3)),
                    )
                    cv2.line(rgb, p_in, p_out, dark_needle_ink, 1)
            rgb[cv2.erode(white_body, k5) > 0] = fill_col

            hull = cv2.morphologyEx((white_body | needle_layer).astype(np.uint8), cv2.MORPH_CLOSE, k9)
            if other_mask.any():
                hull &= (1 - cv2.dilate(other_mask, k5))
            cushion = cv2.dilate(hull, k5)
            if other_mask.any():
                cushion &= (1 - cv2.dilate(other_mask, k3))
            gray_now = cv2.cvtColor(rgb, cv2.COLOR_RGB2GRAY)
            inner_clean = cv2.erode(white_body, k5)
            # own_rim = outer urchin dark needles + k5 protective dark cushion
            own_rim = ((cushion > 0) & (gray_now < 148) & (inner_clean == 0)).astype(np.uint8)
            gt = (hull | cushion | own_rim).astype(np.uint8)
        else:
            # 25% jagged white burst directly on pure/half black panel
            for ucx, ucy, urx, ury in centers:
                n_sp = rng.randint(16, 26)
                pts = []
                for i in range(n_sp * 2):
                    ang = (i / float(n_sp * 2)) * 2.0 * math.pi + rng.uniform(-0.04, 0.04)
                    mul = rng.uniform(1.18, 1.44) if (i % 2 == 0) else rng.uniform(0.72, 0.88)
                    pts.append([
                        int(np.clip(round_half_up(ucx + math.cos(ang) * urx * mul), 4, out_size - 5)),
                        int(np.clip(round_half_up(ucy + math.sin(ang) * ury * mul), 4, out_size - 5)),
                    ])
                cv2.fillPoly(white_body, [np.array(pts, dtype=np.int32)], 1)
            if len(centers) == 2:
                cv2.line(
                    white_body,
                    (round_half_up(centers[0][0]), round_half_up(centers[0][1])),
                    (round_half_up(centers[1][0]), round_half_up(centers[1][1])),
                    1,
                    max(10, round_half_up(16.0 * s_ratio)),
                )
            if has_distractor:
                a0x, a0y, a0rx, a0ry = centers[0]
                d_ang = rng.uniform(0, 2.0 * math.pi)
                drx = round_half_up(rng.uniform(22.0, 34.0) * s_ratio)
                dry = round_half_up(rng.uniform(24.0, 38.0) * s_ratio)
                dcx = round_half_up(a0x + math.cos(d_ang) * (a0rx * 1.45 + drx * 1.15))
                dcy = round_half_up(a0y + math.sin(d_ang) * (a0ry * 1.45 + dry * 1.15))
                tmp_nb = np.zeros((out_size, out_size), dtype=np.uint8)
                cv2.ellipse(tmp_nb, (dcx, dcy), (drx, dry), 0, 0, 360, 1, -1)
                if int((tmp_nb & (1 - cv2.dilate(white_body, k5))).sum()) >= round_half_up(360.0 * s_ratio * s_ratio):
                    other_mask = (tmp_nb & (1 - cv2.dilate(white_body, k5))).astype(np.uint8)
                    rgb[other_mask > 0] = fill_col
                    rgb, _ = render_chinese_scanlation_in_crop(rgb, other_mask, np.zeros_like(other_mask), sc_fonts, tc_fonts, rng)

            rgb[white_body > 0] = fill_col
            cushion = cv2.dilate(white_body, k5)
            if other_mask.any():
                cushion &= (1 - cv2.dilate(other_mask, k3))
            gray_now = cv2.cvtColor(rgb, cv2.COLOR_RGB2GRAY)
            own_rim = ((cushion > 0) & (white_body == 0) & (gray_now < 148)).astype(np.uint8)
            gt = (white_body | own_rim).astype(np.uint8)

        # Barrier sits strictly on k9 ring immediately outside protective cushion + neighbor k5 touch
        dil_gt_9 = cv2.dilate(gt, k9)
        dil_gt_5 = cv2.dilate(gt, k5)
        dil_oth_5 = cv2.dilate(other_mask, k5) if other_mask.any() else np.zeros_like(gt)
        custom_barrier = (((dil_gt_9 & (1 - gt)) | ((dil_gt_5 & dil_oth_5) & (1 - gt)))).astype(np.uint8)

    elif style == "short_round_exclamation":
        base_r = rng.uniform(36.0, 76.0) * s_ratio
        aspect = rng.uniform(0.85, 1.15)
        rx_s = round_half_up(max(26.0 * s_ratio, min(86.0 * s_ratio, base_r * math.sqrt(aspect))))
        ry_s = round_half_up(max(26.0 * s_ratio, min(86.0 * s_ratio, base_r / math.sqrt(aspect))))
        margin_s = round_half_up(14.0 * s_ratio)
        cx_s = round_half_up(np.clip(cx, rx_s + margin_s, out_size - rx_s - margin_s))
        cy_s = round_half_up(np.clip(cy, ry_s + margin_s, out_size - ry_s - margin_s))
        body_white = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(body_white, (cx_s, cy_s), (rx_s, ry_s), 0, 0, 360, 1, -1)
        if rng.random() < 0.60:
            ang = rng.uniform(0, 2 * math.pi)
            b1 = (int(cx_s + math.cos(ang - 0.16) * rx_s * 0.86), int(cy_s + math.sin(ang - 0.16) * ry_s * 0.86))
            b2 = (int(cx_s + math.cos(ang + 0.16) * rx_s * 0.86), int(cy_s + math.sin(ang + 0.16) * ry_s * 0.86))
            tail_len = rng.uniform(14.0, 30.0) * s_ratio
            tip = (
                int(np.clip(cx_s + math.cos(ang) * (rx_s + tail_len), 4, out_size - 5)),
                int(np.clip(cy_s + math.sin(ang) * (ry_s + tail_len), 4, out_size - 5)),
            )
            cv2.fillPoly(body_white, [np.array([b1, b2, tip], dtype=np.int32)], 1)
        rgb[body_white > 0] = fill_col
        cnts, _ = cv2.findContours(body_white, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick, cv2.LINE_AA)
        cv2.drawContours(own_rim, cnts, -1, 1, max(2, thick))
        gt = (body_white | own_rim).astype(np.uint8)

    elif style == "rect_narration":
        w_box = round_half_up(rng.uniform(76.0, 166.0) * s_ratio)
        h_box = round_half_up(rng.uniform(86.0, 180.0) * s_ratio)
        pad_edge = round_half_up(14.0 * s_ratio)
        x0 = max(pad_edge, min(out_size - w_box - pad_edge, int(cx - w_box * 0.5)))
        y0 = max(pad_edge, min(out_size - h_box - pad_edge, int(cy - h_box * 0.5)))
        x1, y1 = x0 + w_box, y0 + h_box
        cv2.rectangle(rgb, (x0, y0), (x1, y1), fill_col, -1)
        cv2.rectangle(rgb, (x0, y0), (x1, y1), border_col, thick)
        cv2.rectangle(own_rim, (x0, y0), (x1, y1), 1, max(2, thick))
        if rng.random() < 0.45:
            inset = thick + round_half_up(rng.uniform(3.0, 5.0) * s_ratio)
            if x1 - x0 > inset * 2 + 24 and y1 - y0 > inset * 2 + 24:
                cv2.rectangle(rgb, (x0 + inset, y0 + inset), (x1 - inset, y1 - inset), border_col, max(1, thick - 1))
                cv2.rectangle(own_rim, (x0 + inset, y0 + inset), (x1 - inset, y1 - inset), 1, max(1, thick - 1))
        pad_b = max(1, thick // 2)
        cv2.rectangle(gt, (max(0, x0 - pad_b), max(0, y0 - pad_b)), (min(out_size - 1, x1 + pad_b), min(out_size - 1, y1 + pad_b)), 1, -1)

    elif style == "wedge_corner":
        corner = rng.choice(["tl", "tr", "bl", "br"])
        fx0 = round_half_up(rng.uniform(26.0, 48.0) * s_ratio)
        fy0 = round_half_up(rng.uniform(26.0, 48.0) * s_ratio)
        fx1 = out_size - round_half_up(rng.uniform(26.0, 48.0) * s_ratio)
        fy1 = out_size - round_half_up(rng.uniform(26.0, 48.0) * s_ratio)
        panel_inner = np.zeros((out_size, out_size), dtype=np.uint8)
        panel_inner[fy0:fy1, fx0:fx1] = 1
        rgb[panel_inner == 0] = rng.randint(242, 255)
        frame_t = max(3, round_half_up(rng.uniform(3.0, 6.0) * s_ratio))
        cv2.rectangle(rgb, (fx0, fy0), (fx1, fy1), (rng.randint(0, 22),) * 3, frame_t)
        bx = fx0 + int(rx * 0.72) if "l" in corner else fx1 - int(rx * 0.72)
        by = fy0 + int(ry * 0.72) if "t" in corner else fy1 - int(ry * 0.72)
        raw_b = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(raw_b, (bx, by), (int(rx * 0.95), int(ry * 0.95)), 0, 0, 360, 1, -1)
        body_white = (raw_b & panel_inner).astype(np.uint8)
        rgb[body_white > 0] = fill_col
        cnts, _ = cv2.findContours(body_white, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick, cv2.LINE_AA)
        cv2.drawContours(own_rim, cnts, -1, 1, max(2, thick))
        gt = (body_white | own_rim).astype(np.uint8)
        cv2.rectangle(external_dark_mass, (fx0, fy0), (fx1, fy1), 1, frame_t + 2)

    elif style == "touching_pair":
        # Two adjacent bubbles separated by crisp 1-2px shared black border (including 45-deg diagonal)
        if rng.random() < 0.55:
            ang = rng.choice([math.pi * 0.25, math.pi * 0.75, -math.pi * 0.25, -math.pi * 0.75])
            rx2, ry2 = round_half_up(rx * 0.86), round_half_up(ry * 0.86)
            cx2 = cx + math.cos(ang) * (rx + rx2) * rng.uniform(0.76, 0.88)
            cy2 = cy + math.sin(ang) * (ry + ry2) * rng.uniform(0.76, 0.88)
        else:
            off = rng.choice([-1, 1]) * (rx * rng.uniform(1.32, 1.55))
            cx2 = cx + off
            cy2 = cy + rng.uniform(-16.0, 16.0) * s_ratio
            rx2, ry2 = round_half_up(rx * 0.85), round_half_up(ry * 0.85)
        t_pair = rng.choice([1, 2])
        cv2.ellipse(rgb, (round_half_up(cx2), round_half_up(cy2)), (rx2, ry2), 0, 0, 360, fill_col, -1)
        cv2.ellipse(rgb, (round_half_up(cx2), round_half_up(cy2)), (rx2, ry2), 0, 0, 360, border_col, t_pair, cv2.LINE_AA)
        cv2.ellipse(other_mask, (round_half_up(cx2), round_half_up(cy2)), (rx2, ry2), 0, 0, 360, 1, -1)

        body_white = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(body_white, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, 0, 360, 1, -1)
        rgb[body_white > 0] = fill_col
        cv2.ellipse(rgb, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, 0, 360, border_col, t_pair, cv2.LINE_AA)
        cv2.ellipse(own_rim, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, 0, 360, 1, max(2, t_pair))
        gt = (body_white | own_rim).astype(np.uint8)
        other_mask &= (1 - gt)
        if other_mask.sum() >= round_half_up(400.0 * s_ratio * s_ratio):
            rgb, _ = render_chinese_scanlation_in_crop(rgb, other_mask, np.zeros_like(other_mask), sc_fonts, tc_fonts, rng)

    elif style == "thin_tail":
        body_white = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(body_white, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, 0, 360, 1, -1)
        ang = rng.uniform(0, 2 * math.pi)
        base1 = (int(cx + math.cos(ang - 0.14) * rx * 0.85), int(cy + math.sin(ang - 0.14) * ry * 0.85))
        base2 = (int(cx + math.cos(ang + 0.14) * rx * 0.85), int(cy + math.sin(ang + 0.14) * ry * 0.85))
        tip = (
            int(np.clip(cx + math.cos(ang) * (max(rx, ry) + rng.uniform(22.0, 44.0) * s_ratio), 4, out_size - 5)),
            int(np.clip(cy + math.sin(ang) * (max(rx, ry) + rng.uniform(22.0, 44.0) * s_ratio), 4, out_size - 5)),
        )
        cv2.fillPoly(body_white, [np.array([base1, base2, tip], dtype=np.int32)], 1)
        rgb[body_white > 0] = fill_col
        cnts, _ = cv2.findContours(body_white, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick, cv2.LINE_AA)
        cv2.drawContours(own_rim, cnts, -1, 1, max(2, thick))
        gt = (body_white | own_rim).astype(np.uint8)

    else:  # open_cloud
        body_white = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(body_white, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, 0, 360, 1, -1)
        rgb[body_white > 0] = fill_col
        for seg_start in range(0, 360, 90):
            if rng.random() < 0.72:
                cv2.ellipse(rgb, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, seg_start, seg_start + 62, border_col, thick, cv2.LINE_AA)
                cv2.ellipse(own_rim, (round_half_up(cx), round_half_up(cy)), (round_half_up(rx), round_half_up(ry)), 0, seg_start, seg_start + 62, 1, max(2, thick))
        gt = (body_white | own_rim).astype(np.uint8)

    # Render dialogue text inside bubble (excluding conjoined_chain which already rendered per chamber)
    if style == "conjoined_chain":
        pass
    elif style == "short_round_exclamation":
        rgb, text_mask = render_short_exclamation_in_crop(rgb, gt, sc_fonts, tc_fonts, rng)
        if not text_mask.any():
            rgb, text_mask, enclosed_mask = render_chinese_scanlation_in_crop(
                rgb, gt, np.zeros_like(gt), sc_fonts, tc_fonts, rng,
                force_enclosed=force_enclosed_text, return_enclosed_mask=True,
            )
    else:
        text_region = (gt & (1 - own_rim)).astype(np.uint8)
        if int(text_region.sum()) < round_half_up(256.0 * s_ratio * s_ratio):
            text_region = gt
        rgb, text_mask, enclosed_mask = render_chinese_scanlation_in_crop(
            rgb, text_region, np.zeros_like(text_region), sc_fonts, tc_fonts, rng,
            force_enclosed=force_enclosed_text, return_enclosed_mask=True,
        )

    if custom_barrier is not None:
        inter_barrier = (custom_barrier & (1 - gt)).astype(np.uint8)
    else:
        dil_own = cv2.dilate(gt, k5)
        dil_other = cv2.dilate(other_mask, k5) if other_mask.any() else other_mask
        ext_mass = (external_dark_mass & (1 - gt)).astype(np.uint8)
        inter_barrier = (((dil_own & dil_other) | (dil_own & ext_mass)) & (1 - gt)).astype(np.uint8)

    # Ensure own_rim is strictly a subset of gt
    own_rim = (own_rim & gt).astype(np.uint8)

    if return_enclosed_mask:
        return rgb, gt, own_rim, text_mask, inter_barrier, enclosed_mask
    return rgb, gt, own_rim, text_mask, inter_barrier


def synthesize_45deg_touching_pair_sample(
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    rng: random.Random,
    out_size: int = 256,
    line_thickness: Optional[int] = None,
) -> Tuple[np.ndarray, np.ndarray, np.ndarray, float, float]:
    """
    Deterministic 45-degree diagonal 1-2px antialiased black-line tight pair benchmark generator.
    Returns (rgb, gt_primary, other_inner_mask, tx, ty).
    """
    s_ratio = float(out_size) / 256.0
    rgb = np.full((out_size, out_size, 3), rng.randint(222, 248), dtype=np.uint8)
    if rng.random() < 0.50:
        yy, xx = np.mgrid[0:out_size, 0:out_size]
        step = rng.choice([4, 5])
        rgb[((xx % step < 2) & (yy % step < 2))] = rng.randint(80, 150)

    r1 = round_half_up(rng.uniform(44.0, 56.0) * s_ratio)
    r2 = round_half_up(rng.uniform(44.0, 56.0) * s_ratio)
    d_off = round_half_up(rng.uniform(28.0, 36.0) * s_ratio)
    sx = rng.choice([-1, 1])
    sy = rng.choice([-1, 1])
    c1 = (out_size // 2 + sx * d_off, out_size // 2 - sy * d_off)
    c2 = (out_size // 2 - sx * d_off, out_size // 2 + sy * d_off)
    fill_col = (rng.randint(246, 255),) * 3
    border_col = (rng.randint(4, 24),) * 3
    thick = line_thickness if line_thickness is not None else rng.choice([1, 2])

    b1 = np.zeros((out_size, out_size), dtype=np.uint8)
    b2 = np.zeros((out_size, out_size), dtype=np.uint8)
    cv2.ellipse(b1, c1, (r1, round_half_up(r1 * rng.uniform(0.92, 1.08))), 0, 0, 360, 1, -1)
    cv2.ellipse(b2, c2, (r2, round_half_up(r2 * rng.uniform(0.92, 1.08))), 0, 0, 360, 1, -1)

    rgb[b2 > 0] = fill_col
    cv2.ellipse(rgb, c2, (r2, round_half_up(r2 * 1.0)), 0, 0, 360, border_col, thick, cv2.LINE_AA)
    rgb[b1 > 0] = fill_col
    cnts1, _ = cv2.findContours(b1, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
    cv2.drawContours(rgb, cnts1, -1, border_col, thick, cv2.LINE_AA)

    gt = b1.copy()
    cv2.drawContours(gt, cnts1, -1, 1, max(2, thick))
    other_only = (b2 & (1 - gt)).astype(np.uint8)
    other_inner = cv2.erode(other_only, get_ellipse_kernel(9, s_ratio))

    if sc_fonts or tc_fonts:
        rgb, txt1 = render_chinese_scanlation_in_crop(rgb, b1, np.zeros_like(b1), sc_fonts, tc_fonts, rng)
        if other_only.sum() >= round_half_up(300.0 * s_ratio * s_ratio):
            rgb, _ = render_chinese_scanlation_in_crop(rgb, other_only, np.zeros_like(other_only), sc_fonts, tc_fonts, rng)
    else:
        txt1 = np.zeros_like(b1)

    ys, xs = np.where((txt1 > 0) & (b1 > 0))
    if len(xs) > 0:
        pick = rng.randint(0, len(xs) - 1)
        tx, ty = float(xs[pick]), float(ys[pick])
    else:
        tx, ty = float(c1[0]), float(c1[1])
    return rgb, gt, other_inner, tx, ty


def synthesize_ood_emblem_negative(
    rng: random.Random,
    out_size: int = 256,
    force_family: Optional[str] = None,
    apply_domain_aug: bool = True,
) -> Tuple[np.ndarray, float, float]:
    """
    Synthesize 3 families of closed white-interior non-bubble geometric OOD hard negatives (GT = all zeros):
      - N1 (45%, "typhoon_smiley"): typhoon forecast ring / map emblem chibi round smiley face
      - N2 (30%, "clock_gauge"): clock face / instrument gauge / compass scale ring
      - N3 (25%, "eye_or_collar"): enclosed anime big sclera eye close-up or white V-neck collar with buttons
    Scaled cleanly to S in {256, 320}. Returns (rgb, tx, ty).
    """
    s_ratio = float(out_size) / 256.0
    r_bg = rng.random()
    if r_bg < 0.28:
        rgb = np.full((out_size, out_size, 3), rng.randint(236, 255), dtype=np.uint8)
    elif r_bg < 0.56:
        base_col = rng.choice([
            (rng.randint(185, 232), rng.randint(212, 245), rng.randint(228, 252)),
            (rng.randint(222, 246), rng.randint(228, 244), rng.randint(196, 224)),
            (rng.randint(212, 238), rng.randint(212, 238), rng.randint(216, 242)),
        ])
        rgb = np.full((out_size, out_size, 3), base_col, dtype=np.uint8)
        if rng.random() < 0.70:
            poly = np.array(
                [[rng.randint(-20, out_size + 20), rng.randint(-20, out_size + 20)] for _ in range(rng.randint(4, 7))],
                dtype=np.int32,
            )
            land_col = (rng.randint(175, 235), rng.randint(195, 240), rng.randint(170, 225))
            cv2.fillPoly(rgb, [poly], land_col)
            cv2.polylines(rgb, [poly], True, (rng.randint(40, 110),) * 3, 1, cv2.LINE_AA)
        grid_step = round_half_up(rng.choice([32, 48, 64]) * s_ratio)
        gcol = (rng.randint(120, 175),) * 3
        for pos in range(grid_step // 2, out_size, grid_step):
            cv2.line(rgb, (pos, 0), (pos, out_size - 1), gcol, 1)
            cv2.line(rgb, (0, pos), (out_size - 1, pos), gcol, 1)
    elif r_bg < 0.80:
        rgb = np.full((out_size, out_size, 3), rng.randint(220, 252), dtype=np.uint8)
        yy, xx = np.mgrid[0:out_size, 0:out_size]
        step = rng.choice([4, 5, 6])
        dots = ((xx % step < 2) & (yy % step < 2)).astype(np.uint8)
        rgb[dots > 0] = rng.randint(70, 145)
    else:
        rgb = np.full((out_size, out_size, 3), rng.randint(228, 252), dtype=np.uint8)
        for _ in range(rng.randint(12, 30)):
            x0, y0 = rng.randint(0, out_size - 1), rng.randint(0, out_size - 1)
            ang = rng.uniform(0, 2 * math.pi)
            ln = rng.uniform(60.0, 220.0) * s_ratio
            cv2.line(
                rgb,
                (x0, y0),
                (int(x0 + math.cos(ang) * ln), int(y0 + math.sin(ang) * ln)),
                (rng.randint(35, 115),) * 3,
                rng.randint(1, 2),
                cv2.LINE_AA,
            )

    if force_family is not None:
        family = force_family
    else:
        r_fam = rng.random()
        if r_fam < 0.45:
            family = "typhoon_smiley"
        elif r_fam < 0.75:
            family = "clock_gauge"
        else:
            family = "eye_or_collar"

    border_col = (rng.randint(4, 34),) * 3
    fill_col = (rng.randint(238, 255),) * 3
    thick = max(1, round_half_up(rng.uniform(1.0, 3.8) * s_ratio))
    cx = out_size * 0.5 + rng.uniform(-28.0, 28.0) * s_ratio
    cy = out_size * 0.5 + rng.uniform(-28.0, 28.0) * s_ratio
    tx, ty = cx, cy

    if family == "typhoon_smiley":
        base_r = rng.uniform(32.0, 74.0) * s_ratio
        aspect = rng.uniform(0.86, 1.15)
        rx = round_half_up(max(24.0 * s_ratio, min(84.0 * s_ratio, base_r * math.sqrt(aspect))))
        ry = round_half_up(max(24.0 * s_ratio, min(84.0 * s_ratio, base_r / math.sqrt(aspect))))
        icx = round_half_up(np.clip(cx, rx + 10, out_size - rx - 10))
        icy = round_half_up(np.clip(cy, ry + 10, out_size - ry - 10))

        if rng.random() < 0.55:
            n_rings = rng.choice([1, 2])
            for ri in range(1, n_rings + 1):
                rrx = int(rx * (1.28 + 0.32 * ri))
                rry = int(ry * (1.28 + 0.32 * ri))
                rcol = (rng.randint(20, 75),) * 3
                if rng.random() < 0.55:
                    for a0 in range(0, 360, 18):
                        cv2.ellipse(rgb, (icx, icy), (rrx, rry), 0, a0, a0 + 10, rcol, rng.randint(1, 2), cv2.LINE_AA)
                else:
                    cv2.ellipse(rgb, (icx, icy), (rrx, rry), 0, 0, 360, rcol, rng.randint(1, 2), cv2.LINE_AA)
            track_ang = rng.uniform(-math.pi, math.pi)
            p_start = (int(icx + math.cos(track_ang) * rx * 0.9), int(icy + math.sin(track_ang) * ry * 0.9))
            p_end = (int(icx + math.cos(track_ang) * rx * 2.8), int(icy + math.sin(track_ang) * ry * 2.8))
            cv2.line(rgb, p_start, p_end, (rng.randint(15, 65),) * 3, rng.randint(1, 2), cv2.LINE_AA)

        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, fill_col, -1, cv2.LINE_AA)

        if rng.random() < 0.75:
            bang_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(bang_mask, (icx, icy), (rx, ry), 0, 0, 360, 1, -1)
            n_teeth = rng.randint(4, 8)
            poly_pts = [[icx - rx - 4, icy - ry - 4], [icx + rx + 4, icy - ry - 4]]
            for ti in range(n_teeth, -1, -1):
                frac = ti / float(n_teeth)
                px_b = round_half_up(icx - rx + frac * (2.0 * rx))
                depth = rng.uniform(0.32, 0.56) if (ti % 2 == 1) else rng.uniform(0.14, 0.28)
                py_b = round_half_up(icy - ry + depth * ry)
                poly_pts.append([px_b, py_b])
            hair_poly = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.fillPoly(hair_poly, [np.array(poly_pts, dtype=np.int32)], 1)
            rgb[(bang_mask > 0) & (hair_poly > 0)] = (rng.randint(6, 36),) * 3

        eye_dx = max(6, round_half_up(rx * rng.uniform(0.30, 0.44)))
        eye_y = round_half_up(icy + ry * rng.uniform(-0.08, 0.08))
        eye_r = max(3, round_half_up(min(rx, ry) * rng.uniform(0.11, 0.20)))
        eye_style = rng.choice(["concentric", "glossy_pupil", "happy_arc"])
        for side in (-1, 1):
            ex = icx + side * eye_dx
            if eye_style == "concentric":
                cv2.circle(rgb, (ex, eye_y), eye_r, border_col, max(1, thick - 1), cv2.LINE_AA)
                cv2.circle(rgb, (ex, eye_y), max(2, eye_r // 2), border_col, -1, cv2.LINE_AA)
            elif eye_style == "glossy_pupil":
                cv2.circle(rgb, (ex, eye_y), eye_r, border_col, -1, cv2.LINE_AA)
                cv2.circle(rgb, (ex - max(1, eye_r // 3), eye_y - max(1, eye_r // 3)), max(1, eye_r // 3), (255, 255, 255), -1, cv2.LINE_AA)
            else:
                if rng.random() < 0.5:
                    cv2.ellipse(rgb, (ex, eye_y + eye_r // 2), (eye_r, max(2, int(eye_r * 0.75))), 0, 200, 340, border_col, max(1, thick), cv2.LINE_AA)
                else:
                    cv2.ellipse(rgb, (ex, eye_y - eye_r // 3), (eye_r, max(2, int(eye_r * 0.75))), 0, 20, 160, border_col, max(1, thick), cv2.LINE_AA)

        mouth_y = round_half_up(icy + ry * rng.uniform(0.28, 0.44))
        mw = max(4, round_half_up(rx * rng.uniform(0.16, 0.34)))
        mh = max(3, round_half_up(ry * rng.uniform(0.10, 0.22)))
        if rng.random() < 0.65:
            cv2.ellipse(rgb, (icx, mouth_y - mh // 2), (mw, mh), 0, 15, 165, border_col, max(1, thick), cv2.LINE_AA)
        else:
            cv2.ellipse(rgb, (icx, mouth_y), (max(3, mw // 2), mh), 0, 0, 360, border_col, max(1, thick - 1), cv2.LINE_AA)

        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, border_col, thick, cv2.LINE_AA)
        tx = float(icx + rng.uniform(-0.45, 0.45) * rx)
        ty = float(icy + rng.uniform(-0.35, 0.45) * ry)

    elif family == "clock_gauge":
        base_r = rng.uniform(34.0, 80.0) * s_ratio
        aspect = rng.uniform(0.90, 1.10)
        rx = round_half_up(max(26.0 * s_ratio, min(88.0 * s_ratio, base_r * math.sqrt(aspect))))
        ry = round_half_up(max(26.0 * s_ratio, min(88.0 * s_ratio, base_r / math.sqrt(aspect))))
        icx = round_half_up(np.clip(cx, rx + 10, out_size - rx - 10))
        icy = round_half_up(np.clip(cy, ry + 10, out_size - ry - 10))

        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, fill_col, -1, cv2.LINE_AA)
        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, border_col, thick, cv2.LINE_AA)
        for ti in range(12):
            ang = (ti / 12.0) * 2.0 * math.pi
            is_major = (ti % 3 == 0)
            in_frac = 0.74 if is_major else 0.84
            p0 = (round_half_up(icx + math.cos(ang) * rx * in_frac), round_half_up(icy + math.sin(ang) * ry * in_frac))
            p1 = (round_half_up(icx + math.cos(ang) * rx * 0.94), round_half_up(icy + math.sin(ang) * ry * 0.94))
            cv2.line(rgb, p0, p1, border_col, 2 if is_major else 1, cv2.LINE_AA)
        a_hr = rng.uniform(0, 2 * math.pi)
        a_min = a_hr + rng.uniform(0.55, 2.55)
        cv2.line(rgb, (icx, icy), (round_half_up(icx + math.cos(a_hr) * rx * 0.50), round_half_up(icy + math.sin(a_hr) * ry * 0.50)), border_col, max(2, thick), cv2.LINE_AA)
        cv2.line(rgb, (icx, icy), (round_half_up(icx + math.cos(a_min) * rx * 0.74), round_half_up(icy + math.sin(a_min) * ry * 0.74)), border_col, max(1, thick - 1), cv2.LINE_AA)
        cv2.circle(rgb, (icx, icy), max(2, thick + 1), border_col, -1, cv2.LINE_AA)
        tx = float(icx + rng.uniform(-0.45, 0.45) * rx)
        ty = float(icy + rng.uniform(-0.45, 0.45) * ry)

    else:
        if rng.random() < 0.50:
            ew = round_half_up(rng.uniform(44.0, 84.0) * s_ratio)
            eh = round_half_up(rng.uniform(28.0, 56.0) * s_ratio)
            icx = round_half_up(np.clip(cx, ew + 10, out_size - ew - 10))
            icy = round_half_up(np.clip(cy, eh + 10, out_size - eh - 10))
            eye_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(eye_mask, (icx, icy), (ew, eh), 0, 0, 360, 1, -1)
            rgb[eye_mask > 0] = fill_col
            ir = max(10, round_half_up(min(ew, eh) * rng.uniform(0.55, 0.82)))
            ix_off = round_half_up(rng.uniform(-0.18, 0.18) * ew)
            iris_layer = rgb.copy()
            cv2.circle(iris_layer, (icx + ix_off, icy), ir, (rng.randint(35, 125),) * 3, -1, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off, icy), ir, border_col, 2, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off, icy), max(4, ir // 2), (rng.randint(4, 24),) * 3, -1, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off - ir // 3, icy - ir // 3), max(2, ir // 4), (255, 255, 255), -1, cv2.LINE_AA)
            rgb[eye_mask > 0] = iris_layer[eye_mask > 0]
            cv2.ellipse(rgb, (icx, icy), (ew, eh), 0, 185, 355, border_col, max(3, thick + 2), cv2.LINE_AA)
            cv2.ellipse(rgb, (icx, icy), (ew, eh), 0, 5, 175, border_col, max(1, thick), cv2.LINE_AA)
            tx = float(icx + rng.uniform(-0.42, 0.42) * ew)
            ty = float(icy + rng.uniform(-0.35, 0.35) * eh)
        else:
            jacket_col = (rng.randint(20, 95),) * 3
            cw = round_half_up(rng.uniform(46.0, 80.0) * s_ratio)
            ch = round_half_up(rng.uniform(68.0, 114.0) * s_ratio)
            icx = round_half_up(np.clip(cx, cw + 14, out_size - cw - 14))
            top_y = round_half_up(np.clip(cy - ch * 0.45, 14, out_size - ch - 14))
            bot_y = min(out_size - 12, top_y + ch)
            cv2.rectangle(rgb, (max(0, icx - cw - 36), top_y - 6), (min(out_size - 1, icx + cw + 36), min(out_size - 1, bot_y + 30)), jacket_col, -1)
            v_poly = np.array([[icx - cw, top_y], [icx + cw, top_y], [icx, bot_y]], dtype=np.int32)
            cv2.fillPoly(rgb, [v_poly], fill_col)
            cv2.polylines(rgb, [v_poly], True, border_col, max(2, thick), cv2.LINE_AA)
            cv2.line(rgb, (icx, top_y + 4), (icx, bot_y - 4), (rng.randint(45, 105),) * 3, 1, cv2.LINE_AA)
            n_btn = rng.randint(2, 4)
            for bi in range(n_btn):
                by = round_half_up(top_y + (bi + 1) * (ch / float(n_btn + 1.4)))
                br = round_half_up(rng.uniform(3.0, 6.0) * s_ratio)
                cv2.circle(rgb, (icx, by), br, border_col, 1, cv2.LINE_AA)
            tx = float(icx + rng.uniform(-0.28, 0.28) * cw)
            ty = float(top_y + rng.uniform(0.18, 0.58) * (bot_y - top_y))

    tx = float(np.clip(tx, 8.0 * s_ratio, out_size - 9.0 * s_ratio))
    ty = float(np.clip(ty, 8.0 * s_ratio, out_size - 9.0 * s_ratio))

    if apply_domain_aug:
        if rng.random() < 0.35:
            tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(195, 250)], dtype=np.float32)
            rgb = np.clip(rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
        if rng.random() < 0.40:
            q = rng.randint(40, 78)
            ok, enc = cv2.imencode(".jpg", cv2.cvtColor(rgb, cv2.COLOR_RGB2BGR), [int(cv2.IMWRITE_JPEG_QUALITY), q])
            if ok:
                dec = cv2.imdecode(enc, cv2.IMREAD_COLOR)
                if dec is not None:
                    rgb = cv2.cvtColor(dec, cv2.COLOR_BGR2RGB)
        if rng.random() < 0.30:
            rgb = np.fliplr(rgb).copy()
            tx = float(out_size - 1) - tx

    return rgb, tx, ty


def synthesize_ood_emblem_negative_256(
    rng: random.Random,
    out_size: int = 256,
    force_family: Optional[str] = None,
    apply_domain_aug: bool = True,
) -> Tuple[np.ndarray, float, float]:
    return synthesize_ood_emblem_negative(rng, out_size=out_size, force_family=force_family, apply_domain_aug=apply_domain_aug)


# ------------------------------------------------------------------------------
# 6. Training, Validation & Race-Specialized Datasets (Dual-Head Sticker + Rim)
# ------------------------------------------------------------------------------

def sample_two_extreme_taps(
    crop_gt: np.ndarray,
    tap_text_mask: np.ndarray,
    rng: random.Random,
    out_size: int = 256,
) -> Tuple[Tuple[float, float], Tuple[float, float]]:
    """Sample two opposite extreme tap coordinates inside `crop_gt` via 2-pass farthest-point sampling."""
    s_ratio = float(out_size) / 256.0
    eroded_fg = cv2.erode(crop_gt, get_ellipse_kernel(5, s_ratio))
    fg_mask = eroded_fg if int(eroded_fg.sum()) >= round_half_up(32.0 * s_ratio * s_ratio) else crop_gt
    ys, xs = np.where(fg_mask > 0)
    if len(xs) < 2:
        c = out_size * 0.5
        return (c, c), (c, c)

    step = max(1, len(xs) // 256)
    pts_x = xs[::step].astype(np.float32)
    pts_y = ys[::step].astype(np.float32)
    n_pts = len(pts_x)
    if n_pts < 2:
        return (float(xs[0]), float(ys[0])), (float(xs[-1]), float(ys[-1]))

    anc = rng.randint(0, n_pts - 1)
    d2_0 = (pts_x - pts_x[anc]) ** 2 + (pts_y - pts_y[anc]) ** 2
    k_top = max(1, int(n_pts * 0.14))
    top_a = np.argpartition(d2_0, -k_top)[-k_top:]
    idx_a = int(top_a[rng.randint(0, len(top_a) - 1)])
    ax, ay = float(pts_x[idx_a]), float(pts_y[idx_a])

    d2_a = (pts_x - ax) ** 2 + (pts_y - ay) ** 2
    top_b = np.argpartition(d2_a, -k_top)[-k_top:]
    idx_b = int(top_b[rng.randint(0, len(top_b) - 1)])
    bx, by = float(pts_x[idx_b]), float(pts_y[idx_b])

    snap_r2 = (22.0 * s_ratio) ** 2
    if tap_text_mask.any() and rng.random() < 0.60:
        tys, txs = np.where((tap_text_mask > 0) & (fg_mask > 0))
        if len(txs) > 0:
            t_step = max(1, len(txs) // 128)
            txs_f = txs[::t_step].astype(np.float32)
            tys_f = tys[::t_step].astype(np.float32)
            da = (txs_f - ax) ** 2 + (tys_f - ay) ** 2
            ia = int(np.argmin(da))
            if float(da[ia]) <= snap_r2:
                ax, ay = float(txs_f[ia]), float(tys_f[ia])
            db = (txs_f - bx) ** 2 + (tys_f - by) ** 2
            ib = int(np.argmin(db))
            if float(db[ib]) <= snap_r2:
                bx, by = float(txs_f[ib]), float(tys_f[ib])

    pad_c = 4.0 * s_ratio
    ax = float(np.clip(ax, pad_c, out_size - 1.0 - pad_c))
    ay = float(np.clip(ay, pad_c, out_size - 1.0 - pad_c))
    bx = float(np.clip(bx, pad_c, out_size - 1.0 - pad_c))
    by = float(np.clip(by, pad_c, out_size - 1.0 - pad_c))
    return (ax, ay), (bx, by)


class MangaBubbleV2Dataset(Dataset):
    def __init__(
        self,
        samples: List[dict],
        pages: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        is_train: bool = True,
        epoch_length: Optional[int] = None,
        force_zh_prob: Optional[float] = None,
        force_hard_prob: Optional[float] = None,
        neg_ratio: float = NEG_SAMPLE_RATIO,
        only_neg: bool = False,
        only_ood_neg: bool = False,
        dual_tap_pair_ratio: float = 0.0,
        return_tap_xy: bool = False,
        out_size: int = DEFAULT_INPUT_SIZE,
    ):
        self.samples = samples
        self.pages = pages
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.is_train = is_train
        self.only_neg = only_neg or only_ood_neg
        self.only_ood_neg = only_ood_neg
        self.neg_ratio = 1.0 if self.only_neg else (neg_ratio if is_train else 0.0)
        self.dual_tap_pair_ratio = 0.0 if self.only_neg else float(dual_tap_pair_ratio)
        self.return_tap_xy = bool(return_tap_xy)
        self.epoch_length = epoch_length if epoch_length is not None else (
            300 if only_ood_neg else (len(pages) if self.only_neg else len(samples))
        )
        self.force_zh_prob = force_zh_prob
        self.force_hard_prob = force_hard_prob
        self.out_size = int(out_size)
        self.s_ratio = float(self.out_size) / 256.0
        self.grid_x, self.grid_y = get_grid_xy(self.out_size)
        self._page_cache: "OrderedDict[str, np.ndarray]" = OrderedDict()
        self._page_cache_max = 128

    def _read_page_rgb(self, path: str) -> np.ndarray:
        cached = self._page_cache.get(path)
        if cached is not None:
            self._page_cache.move_to_end(path)
            return cached
        bgr = cv2.imread(path, cv2.IMREAD_COLOR)
        if bgr is None:
            raise RuntimeError(f"Failed to read {path}")
        rgb = cv2.cvtColor(bgr, cv2.COLOR_BGR2RGB)
        self._page_cache[path] = rgb
        if len(self._page_cache) > self._page_cache_max:
            self._page_cache.popitem(last=False)
        return rgb

    def __len__(self) -> int:
        return self.epoch_length

    def _build_hard_negative_crop(self, idx: int, rng: random.Random) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, float, float]:
        zero = np.zeros((self.out_size, self.out_size), dtype=np.uint8)
        if self.only_ood_neg or (self.is_train and rng.random() < OOD_EMBLEM_RATIO_OF_NEG):
            crop_rgb, tx, ty = synthesize_ood_emblem_negative(rng, self.out_size, apply_domain_aug=True)
            return crop_rgb, zero, zero, zero, tx, ty

        page = self.pages[rng.randint(0, len(self.pages) - 1)] if self.is_train else self.pages[idx % len(self.pages)]
        rgb = self._read_page_rgb(page["image_path"])
        h_img, w_img = rgb.shape[:2]

        char_pts = page["char_pts"]
        bg_pts = page["bg_pts"]
        char_prob = 52.0 / 72.0 if self.is_train else 0.70
        if len(char_pts) > 0 and rng.random() < char_prob:
            pick = rng.randint(0, len(char_pts) - 1)
            px, py = int(char_pts[pick, 0]), int(char_pts[pick, 1])
        else:
            pick = rng.randint(0, len(bg_pts) - 1)
            px, py = int(bg_pts[pick, 0]), int(bg_pts[pick, 1])
        min_side = float(min(w_img, h_img))
        span = max(64, round_half_up(rng.uniform(min_side / 6.0, min_side * 0.55)))
        cx = px + rng.uniform(-0.24, 0.24) * span
        cy = py + rng.uniform(-0.24, 0.24) * span
        rx0 = round_half_up(cx - span * 0.5)
        ry0 = round_half_up(cy - span * 0.5)
        rx1, ry1 = rx0 + span, ry0 + span

        crop_rgb = np.full((span, span, 3), 255, dtype=np.uint8)
        sx0, sy0 = max(0, rx0), max(0, ry0)
        sx1, sy1 = min(w_img, rx1), min(h_img, ry1)
        if sx1 > sx0 and sy1 > sy0:
            crop_rgb[sy0 - ry0:sy1 - ry0, sx0 - rx0:sx1 - rx0] = rgb[sy0:sy1, sx0:sx1]

        crop_rgb = cv2.resize(crop_rgb, (self.out_size, self.out_size), interpolation=cv2.INTER_AREA)
        pad_c = 8.0 * self.s_ratio
        tx = float(np.clip((px - rx0) * (self.out_size / float(span)), pad_c, self.out_size - 1.0 - pad_c))
        ty = float(np.clip((py - ry0) * (self.out_size / float(span)), pad_c, self.out_size - 1.0 - pad_c))

        if self.is_train:
            if rng.random() < 0.18:
                itx, ity = round_half_up(tx), round_half_up(ty)
                if rng.random() < 0.5:
                    bw_d = round_half_up(rng.uniform(50.0, 140.0) * self.s_ratio)
                    bh_d = round_half_up(rng.uniform(50.0, 140.0) * self.s_ratio)
                    x0d = max(0, itx - bw_d // 2)
                    y0d = max(0, ity - bh_d // 2)
                    x1d = min(self.out_size, x0d + bw_d)
                    y1d = min(self.out_size, y0d + bh_d)
                    crop_rgb[y0d:y1d, x0d:x1d] = rng.randint(245, 255)
                    for _ in range(rng.randint(3, 8)):
                        lx0 = rng.randint(x0d, max(x0d, x1d - 1))
                        ly0 = rng.randint(y0d, max(y0d, y1d - 1))
                        lx1 = rng.randint(0, self.out_size - 1)
                        ly1 = rng.randint(0, self.out_size - 1)
                        cv2.line(crop_rgb, (lx0, ly0), (lx1, ly1), (rng.randint(30, 110),) * 3, rng.randint(1, 2))
                else:
                    crop_rgb = np.clip((crop_rgb.astype(np.float32) - 10.0) * 1.08 + 14.0, 0, 255).astype(np.uint8)
            if rng.random() < 0.35:
                tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(195, 250)], dtype=np.float32)
                crop_rgb = np.clip(crop_rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
            if rng.random() < 0.40:
                q = rng.randint(40, 78)
                ok, enc = cv2.imencode(".jpg", cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2BGR), [int(cv2.IMWRITE_JPEG_QUALITY), q])
                if ok:
                    dec = cv2.imdecode(enc, cv2.IMREAD_COLOR)
                    if dec is not None:
                        crop_rgb = cv2.cvtColor(dec, cv2.COLOR_BGR2RGB)
            if rng.random() < 0.30:
                crop_rgb = np.fliplr(crop_rgb).copy()
                tx = float(self.out_size - 1) - tx

        return crop_rgb, zero, zero, zero, tx, ty

    def _build_real_crop(
        self, item: dict, rng: random.Random
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, float]:
        """Returns (crop_rgb, crop_gt, crop_own_rim, tap_text_mask, crop_bar, enclosed_tap_mask, own_rim_valid)."""
        rgb = self._read_page_rgb(item["image_path"])
        h_img, w_img = rgb.shape[:2]

        inst_mask = decode_coco_rle(item["balloon_seg"], h_img, w_img)
        if inst_mask.shape != (h_img, w_img):
            inst_mask = cv2.resize(inst_mask, (w_img, h_img), interpolation=cv2.INTER_NEAREST)

        inst_mask, merged_indices, rel_text_segs, non_merged_other_segs, rel_char_segs = merge_ms92_open_neck_siblings(
            rgb, inst_mask, item, h_img, w_img
        )

        if len(merged_indices) > 1:
            ys, xs = np.where(inst_mask > 0)
            if len(xs) < 16:
                c_rgb, c_gt, c_rim, c_txt, c_bar, c_enc = synthesize_procedural_extreme_sample(
                    self.sc_fonts, self.tc_fonts, rng, self.out_size, return_enclosed_mask=True
                )
                return c_rgb, c_gt, c_rim, c_txt, c_bar, c_enc, 1.0
            x0, x1 = int(xs.min()), int(xs.max()) + 1
            y0, y1 = int(ys.min()), int(ys.max()) + 1
        else:
            bx, by, bbw, bbh = item["bbox"]
            sx_b0 = max(0, int(math.floor(bx)) - 4)
            sy_b0 = max(0, int(math.floor(by)) - 4)
            sx_b1 = min(w_img, int(math.ceil(bx + bbw)) + 4)
            sy_b1 = min(h_img, int(math.ceil(by + bbh)) + 4)
            sub_m = inst_mask[sy_b0:sy_b1, sx_b0:sx_b1]
            ys, xs = np.where(sub_m > 0)
            if len(xs) < 16:
                ys, xs = np.where(inst_mask > 0)
                if len(xs) < 16:
                    c_rgb, c_gt, c_rim, c_txt, c_bar, c_enc = synthesize_procedural_extreme_sample(
                        self.sc_fonts, self.tc_fonts, rng, self.out_size, return_enclosed_mask=True
                    )
                    return c_rgb, c_gt, c_rim, c_txt, c_bar, c_enc, 1.0
                x0, x1 = int(xs.min()), int(xs.max()) + 1
                y0, y1 = int(ys.min()), int(ys.max()) + 1
            else:
                x0, x1 = sx_b0 + int(xs.min()), sx_b0 + int(xs.max()) + 1
                y0, y1 = sy_b0 + int(ys.min()), sy_b0 + int(ys.max()) + 1
        bw, bh = max(8, x1 - x0), max(8, y1 - y0)

        scale_mul = rng.uniform(1.15, 2.35) if self.is_train else 1.48
        span = max(32, int(max(bw, bh) * scale_mul))
        cx = (x0 + x1) * 0.5 + (rng.uniform(-0.25, 0.25) * bw if self.is_train else 0.0)
        cy = (y0 + y1) * 0.5 + (rng.uniform(-0.25, 0.25) * bh if self.is_train else 0.0)
        rx0, ry0 = round_half_up(cx - span * 0.5), round_half_up(cy - span * 0.5)
        rx1, ry1 = rx0 + span, ry0 + span

        # Assemble crop-aligned RGB, target instance, neighbor balloons, character masks & text masks
        crop_rgb_raw = np.full((span, span, 3), 255, dtype=np.uint8)
        crop_inst_raw = np.zeros((span, span), dtype=np.uint8)
        crop_other_raw = np.zeros((span, span), dtype=np.uint8)
        crop_char_raw = np.zeros((span, span), dtype=np.uint8)
        crop_txt_raw = np.zeros((span, span), dtype=np.uint8)

        sx0, sy0 = max(0, rx0), max(0, ry0)
        sx1, sy1 = min(w_img, rx1), min(h_img, ry1)
        if sx1 > sx0 and sy1 > sy0:
            dy0, dy1 = sy0 - ry0, sy1 - ry0
            dx0, dx1 = sx0 - rx0, sx1 - rx0
            crop_rgb_raw[dy0:dy1, dx0:dx1] = rgb[sy0:sy1, sx0:sx1]
            crop_inst_raw[dy0:dy1, dx0:dx1] = inst_mask[sy0:sy1, sx0:sx1]
            for oseg in non_merged_other_segs:
                om = decode_coco_rle(oseg, h_img, w_img)
                if om.shape == (h_img, w_img):
                    crop_other_raw[dy0:dy1, dx0:dx1] |= om[sy0:sy1, sx0:sx1]
            for cseg in rel_char_segs:
                cm = decode_coco_rle(cseg, h_img, w_img)
                if cm.shape == (h_img, w_img):
                    crop_char_raw[dy0:dy1, dx0:dx1] |= cm[sy0:sy1, sx0:sx1]
            for tseg in rel_text_segs:
                tm = decode_coco_rle(tseg, h_img, w_img)
                if tm.shape == (h_img, w_img):
                    crop_txt_raw[dy0:dy1, dx0:dx1] |= tm[sy0:sy1, sx0:sx1]

        crop_other_raw &= (1 - crop_inst_raw)
        crop_txt_raw &= crop_inst_raw

        # Resize to target SxS BEFORE building MS92 dual-branch GT so every kernel & distance matches S!
        S = self.out_size
        crop_rgb = cv2.resize(crop_rgb_raw, (S, S), interpolation=cv2.INTER_AREA)
        crop_inst = (cv2.resize(crop_inst_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
        crop_other = (cv2.resize(crop_other_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
        crop_char = (
            (cv2.resize(crop_char_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
            if crop_char_raw.any() else None
        )
        crop_txt = (cv2.resize(crop_txt_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.35).astype(np.uint8)

        crop_gray = cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2GRAY)
        crop_gt, crop_own_rim, crop_bar, _is_blk = build_ms92_dual_branch_gt(
            crop_gray, crop_inst, crop_other, sub_char=crop_char, s_ratio=self.s_ratio
        )
        own_rim_valid = 1.0

        # Chinese scanlation white-out & SC/TC re-typesetting (with 20% forced enclosed square kanji for R8-a!)
        zh_prob = self.force_zh_prob if self.force_zh_prob is not None else (ZH_SCANLATION_RATIO if self.is_train else 0.0)
        enclosed_tap_mask = np.zeros((S, S), dtype=np.uint8)
        if rng.random() < zh_prob:
            want_enclosed = (self.is_train and rng.random() < ENCLOSED_CHAR_TAP_RATIO)
            text_target = crop_inst if int(crop_inst.sum()) >= round_half_up(120.0 * self.s_ratio * self.s_ratio) else crop_gt
            crop_rgb, rendered_zh_mask, enc_mask = render_chinese_scanlation_in_crop(
                crop_rgb, text_target, crop_txt, self.sc_fonts, self.tc_fonts, rng,
                force_enclosed=want_enclosed,
                return_enclosed_mask=True,
            )
            tap_text_mask = rendered_zh_mask if rendered_zh_mask.any() else crop_txt
            if want_enclosed and enc_mask.any():
                enclosed_tap_mask = enc_mask
        else:
            tap_text_mask = crop_txt

        # Hard-case domain augmentations
        apply_hard = self.is_train or (self.force_hard_prob is not None and self.force_hard_prob > 0)
        if apply_hard:
            p_break = self.force_hard_prob if self.force_hard_prob is not None else 0.45
            p_color = self.force_hard_prob if self.force_hard_prob is not None else 0.40

            if rng.random() < p_break:
                contours, _ = cv2.findContours(crop_gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
                if contours:
                    cnt = max(contours, key=len)
                    if len(cnt) > 24:
                        for _ in range(rng.randint(1, 3)):
                            idx_pt = rng.randint(0, len(cnt) - 1)
                            px, py = int(cnt[idx_pt][0][0]), int(cnt[idx_pt][0][1])
                            r_erase = round_half_up(rng.uniform(4.0, 16.0) * self.s_ratio)
                            col = (rng.randint(238, 255),) * 3
                            cv2.circle(crop_rgb, (px, py), r_erase, col, -1)

            if rng.random() < p_color:
                tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(190, 250)], dtype=np.float32)
                crop_rgb = np.clip(crop_rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
                if rng.random() < 0.70:
                    bar_y = rng.randint(round_half_up(20.0 * self.s_ratio), S - round_half_up(48.0 * self.s_ratio))
                    bar_h = round_half_up(rng.uniform(12.0, 38.0) * self.s_ratio)
                    bar_col = np.array([rng.randint(140, 235), rng.randint(25, 110), rng.randint(25, 115)], dtype=np.float32)
                    alpha_b = rng.uniform(0.28, 0.56)
                    region = crop_rgb[bar_y:bar_y + bar_h].astype(np.float32)
                    crop_rgb[bar_y:bar_y + bar_h] = np.clip(region * (1.0 - alpha_b) + bar_col * alpha_b, 0, 255).astype(np.uint8)

            if self.is_train and rng.random() < 0.15:
                inner_inv = cv2.erode(crop_gt, get_ellipse_kernel(3, self.s_ratio))
                if inner_inv.any():
                    crop_rgb = np.where(inner_inv[:, :, None] > 0, (255 - crop_rgb), crop_rgb)

            if self.is_train and rng.random() < 0.40:
                q = rng.randint(40, 75)
                ok, enc = cv2.imencode(".jpg", cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2BGR), [int(cv2.IMWRITE_JPEG_QUALITY), q])
                if ok:
                    dec = cv2.imdecode(enc, cv2.IMREAD_COLOR)
                    if dec is not None:
                        crop_rgb = cv2.cvtColor(dec, cv2.COLOR_BGR2RGB)

            if self.is_train and rng.random() < 0.25:
                crop_rgb = np.fliplr(crop_rgb).copy()
                crop_gt = np.fliplr(crop_gt).copy()
                crop_own_rim = np.fliplr(crop_own_rim).copy()
                tap_text_mask = np.fliplr(tap_text_mask).copy()
                crop_bar = np.fliplr(crop_bar).copy()
                enclosed_tap_mask = np.fliplr(enclosed_tap_mask).copy()

        return crop_rgb, crop_gt, crop_own_rim, tap_text_mask, crop_bar, enclosed_tap_mask, own_rim_valid

    def get_sample_components(self, idx: int) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, float, float, bool]:
        """Returns (rgb, gt, own_rim, inter_barrier, tx, ty, is_neg)."""
        crop_rgb, crop_gt, crop_rim, _rim_v, crop_bar, tx, ty, _tx2, _ty2, _has_pair, is_neg = self._get_sample_with_optional_pair(
            idx, allow_pair=False
        )
        return crop_rgb, crop_gt, crop_rim, crop_bar, tx, ty, is_neg

    def _get_sample_with_optional_pair(
        self, idx: int, allow_pair: bool
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, float, np.ndarray, float, float, float, float, bool, bool]:
        """Returns (rgb, gt, own_rim, rim_valid, inter_barrier, tx, ty, tx2, ty2, has_pair, is_neg)."""
        rng = random if self.is_train else random.Random(SEED * 1009 + idx)

        if self.only_neg or (self.neg_ratio > 0.0 and (self.pages or self.only_ood_neg) and rng.random() < self.neg_ratio):
            rgb, zero_gt, zero_rim, zero_bar, tx, ty = self._build_hard_negative_crop(idx, rng)
            return rgb, zero_gt, zero_rim, 1.0, zero_bar, tx, ty, tx, ty, False, True

        if self.is_train and rng.random() < PROCEDURAL_RATIO_OF_POS:
            want_enc = (rng.random() < ENCLOSED_CHAR_TAP_RATIO)
            crop_rgb, crop_gt, crop_rim, tap_text_mask, crop_bar, enclosed_mask = synthesize_procedural_extreme_sample(
                self.sc_fonts, self.tc_fonts, rng, self.out_size,
                force_enclosed_text=want_enc,
                return_enclosed_mask=True,
            )
            rim_valid = 1.0
        else:
            item = self.samples[rng.randint(0, len(self.samples) - 1)] if self.is_train else self.samples[idx % len(self.samples)]
            crop_rgb, crop_gt, crop_rim, tap_text_mask, crop_bar, enclosed_mask, rim_valid = self._build_real_crop(item, rng)

        if allow_pair and self.dual_tap_pair_ratio > 0.0 and rng.random() < self.dual_tap_pair_ratio:
            (tx, ty), (tx2, ty2) = sample_two_extreme_taps(crop_gt, tap_text_mask, rng, self.out_size)
            # If enclosed box kanji were forced on this sample, place tap-A right on the enclosed kanji!
            if enclosed_mask.any():
                eys, exs = np.where((enclosed_mask > 0) & (crop_gt > 0))
                if len(exs) > 0:
                    ep = rng.randint(0, len(exs) - 1)
                    tx, ty = float(exs[ep]), float(eys[ep])
            return crop_rgb, crop_gt, crop_rim, rim_valid, crop_bar, tx, ty, tx2, ty2, True, False

        eroded_fg = cv2.erode(crop_gt, get_ellipse_kernel(5, self.s_ratio))
        fg_mask = eroded_fg if eroded_fg.any() else crop_gt
        enc_inside = (enclosed_mask > 0) & (fg_mask > 0)
        text_inside = (tap_text_mask > 0) & (fg_mask > 0)

        if enc_inside.any():
            eys, exs = np.where(enc_inside)
            pick = rng.randint(0, len(exs) - 1)
            tx, ty = float(exs[pick]), float(eys[pick])
        elif text_inside.any() and rng.random() < 0.70:
            tys, txs = np.where(text_inside)
            pick = rng.randint(0, len(txs) - 1)
            tx, ty = float(txs[pick]), float(tys[pick])
        else:
            fys, fxs = np.where(fg_mask > 0)
            if len(fxs) > 0:
                if self.is_train or rng.random() < 0.50:
                    pick = rng.randint(0, len(fxs) - 1)
                    tx, ty = float(fxs[pick]), float(fys[pick])
                else:
                    tx, ty = float(fxs.mean()), float(fys.mean())
            else:
                tx, ty = self.out_size * 0.5, self.out_size * 0.5

        return crop_rgb, crop_gt, crop_rim, rim_valid, crop_bar, tx, ty, tx, ty, False, False

    def __getitem__(self, idx: int) -> Any:
        want_pair = (self.dual_tap_pair_ratio > 0.0)
        crop_rgb, crop_gt, crop_rim, rim_valid, crop_bar, tx, ty, tx2, ty2, has_pair, is_neg = self._get_sample_with_optional_pair(
            idx, allow_pair=want_pair
        )
        rgb_chw = crop_rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        tap_map = compute_hybrid_cavity_tap_map(crop_rgb, tx, ty, self.grid_x, self.grid_y)
        inp = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp[0:3] = rgb_chw
        inp[3] = tap_map
        target = crop_gt[None, :, :].astype(np.float32)
        own_rim = crop_rim[None, :, :].astype(np.float32)
        rim_v = np.float32(rim_valid)
        barrier = crop_bar[None, :, :].astype(np.float32)
        neg_flag = np.float32(1.0 if is_neg else 0.0)

        if want_pair:
            if has_pair:
                tap_map_b = compute_hybrid_cavity_tap_map(crop_rgb, tx2, ty2, self.grid_x, self.grid_y)
                inp_b = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
                inp_b[0:3] = rgb_chw
                inp_b[3] = tap_map_b
            else:
                inp_b = inp
            return (
                torch.from_numpy(inp),
                torch.from_numpy(inp_b),
                torch.tensor(1.0 if has_pair else 0.0, dtype=torch.float32),
                torch.from_numpy(target),
                torch.from_numpy(own_rim),
                torch.tensor(rim_v, dtype=torch.float32),
                torch.from_numpy(barrier),
                torch.tensor(neg_flag, dtype=torch.float32),
            )

        if self.return_tap_xy:
            return (
                torch.from_numpy(inp),
                torch.from_numpy(target),
                torch.from_numpy(own_rim),
                torch.tensor(rim_v, dtype=torch.float32),
                torch.from_numpy(barrier),
                torch.tensor(neg_flag, dtype=torch.float32),
                torch.tensor([tx, ty], dtype=torch.float32),
            )

        return (
            torch.from_numpy(inp),
            torch.from_numpy(target),
            torch.from_numpy(own_rim),
            torch.tensor(rim_v, dtype=torch.float32),
            torch.from_numpy(barrier),
            torch.tensor(neg_flag, dtype=torch.float32),
        )


class TapConsistencyValDataset(Dataset):
    """200-sample deterministic validation benchmark for extreme opposite-end tap invariance."""
    def __init__(
        self,
        val_samples: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        n_real: int = 100,
        n_synth: int = 100,
        out_size: int = DEFAULT_INPUT_SIZE,
    ):
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.out_size = int(out_size)
        self.grid_x, self.grid_y = get_grid_xy(self.out_size)
        ranked = sorted(
            val_samples,
            key=lambda it: (max(float(it["bbox"][2]), float(it["bbox"][3])) * (1.3 if len(it.get("other_balloon_segs", [])) > 0 else 1.0)),
            reverse=True,
        )
        top_pool = ranked[: max(n_real, min(len(ranked), n_real * 4))]
        stride = max(1, len(top_pool) // max(1, n_real))
        self.real_items = top_pool[::stride][:n_real] if top_pool else []
        self.n_real = len(self.real_items)
        self.n_synth = n_synth
        self.helper_ds = MangaBubbleV2Dataset(
            self.real_items, [], sc_fonts, tc_fonts, is_train=False, force_zh_prob=0.35, force_hard_prob=0.20, neg_ratio=0.0, out_size=self.out_size
        )

    def __len__(self) -> int:
        return self.n_real + self.n_synth

    def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
        rng = random.Random(SEED * 3001 + idx)
        if idx < self.n_real:
            crop_rgb, crop_gt, _rim, tap_text_mask, _bar, _enc, _rv = self.helper_ds._build_real_crop(self.real_items[idx], rng)
        else:
            crop_rgb, crop_gt, _rim, tap_text_mask, _bar = synthesize_procedural_extreme_sample(
                self.sc_fonts, self.tc_fonts, rng, self.out_size, force_style="conjoined_chain"
            )
        (tx_a, ty_a), (tx_b, ty_b) = sample_two_extreme_taps(crop_gt, tap_text_mask, rng, self.out_size)
        rgb_chw = crop_rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        tap_a = compute_hybrid_cavity_tap_map(crop_rgb, tx_a, ty_a, self.grid_x, self.grid_y)
        tap_b = compute_hybrid_cavity_tap_map(crop_rgb, tx_b, ty_b, self.grid_x, self.grid_y)
        inp_a = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp_a[0:3] = rgb_chw
        inp_a[3] = tap_a
        inp_b = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp_b[0:3] = rgb_chw
        inp_b[3] = tap_b
        return (
            torch.from_numpy(inp_a),
            torch.from_numpy(inp_b),
            torch.from_numpy(crop_gt[None, :, :].astype(np.float32)),
        )


class ExplosionRimValDataset(Dataset):
    """80-sample deterministic benchmark: white/light-bg thick-black-spike explosion bubbles + hair/frame barrier."""
    def __init__(self, sc_fonts: List[Path], tc_fonts: List[Path], n_samples: int = 80, out_size: int = DEFAULT_INPUT_SIZE):
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.n_samples = int(n_samples)
        self.out_size = int(out_size)
        self.grid_x, self.grid_y = get_grid_xy(self.out_size)

    def __len__(self) -> int:
        return self.n_samples

    def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
        rng = random.Random(SEED * 5003 + idx)
        bg = ("white", "halftone", "speedlines", "white")[idx % 4]
        want_bar = (idx % 4 != 0)  # 75% touching hard character hair / panel frame barrier
        rgb, gt, own_rim, txt, bar = synthesize_procedural_extreme_sample(
            self.sc_fonts, self.tc_fonts, rng, self.out_size,
            force_style="spiky_burst", force_bg=bg, force_hard_barrier=want_bar,
        )
        inner = (gt & (1 - own_rim)).astype(np.uint8)
        ys, xs = np.where((txt > 0) & (inner > 0))
        if len(xs) == 0:
            ys, xs = np.where(inner > 0)
        if len(xs) == 0:
            ys, xs = np.where(gt > 0)
        tx = float(xs.mean()) if len(xs) else self.out_size * 0.5
        ty = float(ys.mean()) if len(ys) else self.out_size * 0.5
        inp = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp[0:3] = rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        inp[3] = compute_hybrid_cavity_tap_map(rgb, tx, ty, self.grid_x, self.grid_y)
        return (
            torch.from_numpy(inp),
            torch.from_numpy(gt[None, :, :].astype(np.float32)),
            torch.from_numpy(own_rim[None, :, :].astype(np.float32)),
            torch.from_numpy(bar[None, :, :].astype(np.float32)),
        )


class BlackBgUniflashValDataset(Dataset):
    """80-sample deterministic benchmark: pure/half black-bg urchin uniflash & jagged white burst bubbles."""
    def __init__(self, sc_fonts: List[Path], tc_fonts: List[Path], n_samples: int = 80, out_size: int = DEFAULT_INPUT_SIZE):
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.n_samples = int(n_samples)
        self.out_size = int(out_size)
        self.grid_x, self.grid_y = get_grid_xy(self.out_size)

    def __len__(self) -> int:
        return self.n_samples

    def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
        rng = random.Random(SEED * 6007 + idx)
        bg = "pure_black" if (idx % 4 != 3) else "half_black_gutter"
        sub = "urchin" if (idx % 4 != 0) else "jagged_white"
        rgb, gt, own_rim, txt, _bar = synthesize_procedural_extreme_sample(
            self.sc_fonts, self.tc_fonts, rng, self.out_size,
            force_style="uniflash_black_bg", force_bg=bg, force_submode=sub,
        )
        inner = (gt & (1 - own_rim)).astype(np.uint8)
        ys, xs = np.where((txt > 0) & (inner > 0))
        if len(xs) == 0:
            ys, xs = np.where(inner > 0)
        if len(xs) == 0:
            ys, xs = np.where(gt > 0)
        tx = float(xs.mean()) if len(xs) else self.out_size * 0.5
        ty = float(ys.mean()) if len(ys) else self.out_size * 0.5
        inp = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp[0:3] = rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        inp[3] = compute_hybrid_cavity_tap_map(rgb, tx, ty, self.grid_x, self.grid_y)
        return (
            torch.from_numpy(inp),
            torch.from_numpy(gt[None, :, :].astype(np.float32)),
            torch.from_numpy(own_rim[None, :, :].astype(np.float32)),
        )


class Touch45DegLeakValDataset(Dataset):
    """60-sample deterministic benchmark: 45-deg diagonal 1-2px antialiased black-line tight pair leak check."""
    def __init__(self, sc_fonts: List[Path], tc_fonts: List[Path], n_samples: int = 60, out_size: int = DEFAULT_INPUT_SIZE):
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.n_samples = int(n_samples)
        self.out_size = int(out_size)
        self.grid_x, self.grid_y = get_grid_xy(self.out_size)

    def __len__(self) -> int:
        return self.n_samples

    def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
        rng = random.Random(SEED * 7001 + idx)
        thick = 1 if (idx % 2 == 0) else 2
        rgb, gt, other_inner, tx, ty = synthesize_45deg_touching_pair_sample(
            self.sc_fonts, self.tc_fonts, rng, self.out_size, line_thickness=thick
        )
        inp = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp[0:3] = rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        inp[3] = compute_hybrid_cavity_tap_map(rgb, tx, ty, self.grid_x, self.grid_y)
        return (
            torch.from_numpy(inp),
            torch.from_numpy(gt[None, :, :].astype(np.float32)),
            torch.from_numpy(other_inner[None, :, :].astype(np.float32)),
        )


# ------------------------------------------------------------------------------
# 7. Dual-Head v3 Multi-Task & Consistency Loss + Classic Baseline + Guided Filter
# ------------------------------------------------------------------------------

def bubble_v3_multitask_loss_per_sample(
    logits: torch.Tensor,
    aux_boundary_logits: torch.Tensor,
    targets: torch.Tensor,
    own_rim: torch.Tensor,
    rim_valid: torch.Tensor,
    inter_barrier: torch.Tensor,
    is_neg: torch.Tensor,
) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, Optional[torch.Tensor]]:
    """
    Dual-Head v3 per-sample loss:
      - Ch0 (logits_sticker): 0.35*wBCE (boundary +3.0, inter_barrier +6.0, neg +0.8)
        + pos_mask*(0.35*SoftDice + 0.16*MainBoundaryDice + 0.04*AuxDice) + 0.04*AuxBCE.
      - Ch1 (logits_rim, when out_channels == 2):
        0.45 * rim_valid * (0.5*wBCE_rim (own_rim +2.0, inter_barrier +4.0, neg +4.0) + 0.5*has_rim*SoftDice_rim).
      - Smooth negative peak error on Ch0 (+ light rim suppression on neg).
    Returns: (per_sample_main_loss [B], per_sample_neg_peak [B], probs_sticker [B,1,S,S], probs_rim_or_None).
    """
    logits_sticker = logits[:, 0:1]
    with torch.no_grad():
        dil = F.max_pool2d(targets, kernel_size=3, stride=1, padding=1)
        ero = -F.max_pool2d(-targets, kernel_size=3, stride=1, padding=1)
        boundary_3x3 = (dil - ero).clamp(0.0, 1.0)
        neg_4d = is_neg.view(-1, 1, 1, 1)
        weights = 1.0 + 3.0 * boundary_3x3 + 6.0 * inter_barrier + 0.8 * neg_4d

    bce_map = F.binary_cross_entropy_with_logits(logits_sticker, targets, weight=weights, reduction="none")
    bce_per = bce_map.mean(dim=(1, 2, 3))
    probs_sticker = torch.sigmoid(logits_sticker)

    pos_mask = 1.0 - is_neg
    inter = (probs_sticker * targets).sum(dim=(1, 2, 3))
    denom = probs_sticker.sum(dim=(1, 2, 3)) + targets.sum(dim=(1, 2, 3)) + 1.0
    dice_per = 1.0 - (2.0 * inter + 1.0) / denom

    pred_bd = (F.max_pool2d(probs_sticker, 3, 1, 1) - (-F.max_pool2d(-probs_sticker, 3, 1, 1))).clamp(0.0, 1.0)
    mb_inter = (pred_bd * boundary_3x3).sum(dim=(1, 2, 3))
    mb_denom = pred_bd.sum(dim=(1, 2, 3)) + boundary_3x3.sum(dim=(1, 2, 3)) + 1.0
    mb_dice_per = 1.0 - (2.0 * mb_inter + 1.0) / mb_denom

    aux_w = 1.0 + 9.0 * boundary_3x3
    aux_bce_per = F.binary_cross_entropy_with_logits(
        aux_boundary_logits, boundary_3x3, weight=aux_w, reduction="none"
    ).mean(dim=(1, 2, 3))
    aux_probs = torch.sigmoid(aux_boundary_logits)
    ab_inter = (aux_probs * boundary_3x3).sum(dim=(1, 2, 3))
    ab_denom = aux_probs.sum(dim=(1, 2, 3)) + boundary_3x3.sum(dim=(1, 2, 3)) + 1.0
    aux_dice_per = 1.0 - (2.0 * ab_inter + 1.0) / ab_denom

    main_per = (
        0.35 * bce_per
        + pos_mask * (0.35 * dice_per + 0.16 * mb_dice_per + 0.04 * aux_dice_per)
        + 0.04 * aux_bce_per
    )

    flat_probs = probs_sticker.flatten(1)
    peak_max = flat_probs.amax(dim=1)
    top32_mean = flat_probs.topk(32, dim=1).values.mean(dim=1)
    neg_err_per = 0.6 * (peak_max ** 2) + 0.4 * (top32_mean ** 2)

    probs_rim: Optional[torch.Tensor] = None
    if logits.shape[1] >= 2:
        logits_rim = logits[:, 1:2]
        with torch.no_grad():
            rim_w = 1.0 + 2.0 * own_rim + 4.0 * inter_barrier + 4.0 * neg_4d
        rim_bce_per = F.binary_cross_entropy_with_logits(
            logits_rim, own_rim, weight=rim_w, reduction="none"
        ).mean(dim=(1, 2, 3))
        probs_rim = torch.sigmoid(logits_rim)
        has_rim = ((own_rim.sum(dim=(1, 2, 3)) > 0.5).float()) * pos_mask
        r_inter = (probs_rim * own_rim).sum(dim=(1, 2, 3))
        r_denom = probs_rim.sum(dim=(1, 2, 3)) + own_rim.sum(dim=(1, 2, 3)) + 1.0
        rim_dice_per = 1.0 - (2.0 * r_inter + 1.0) / r_denom
        rim_loss_per = 0.45 * rim_valid * (0.5 * rim_bce_per + 0.5 * has_rim * rim_dice_per)
        main_per = main_per + rim_loss_per

        flat_rim = probs_rim.flatten(1)
        rim_peak = flat_rim.amax(dim=1)
        neg_err_per = neg_err_per + 0.20 * (rim_peak ** 2)

    return main_per, neg_err_per, probs_sticker, probs_rim


def bubble_v3_dual_view_loss(
    logits_a: torch.Tensor,
    aux_a: torch.Tensor,
    logits_b_pair: Optional[torch.Tensor],
    aux_b_pair: Optional[torch.Tensor],
    pair_idx: torch.Tensor,
    targets: torch.Tensor,
    own_rim: torch.Tensor,
    rim_valid: torch.Tensor,
    inter_barrier: torch.Tensor,
    is_neg: torch.Tensor,
    neg_peak_weight: float = 0.085,
) -> torch.Tensor:
    """
    v3 Dual-Head + Dual-View Extreme-Tap Consistency Loss:
      - Unpaired samples: L_a
      - Paired positive samples (55% of positives):
        0.5*(L_a + L_b) + 0.25*SoftDice(P_a, P_b) + 0.10*L1(P_a, P_b)
        [+ 0.10*SoftDice(P_rim_a, P_rim_b) when out_channels == 2]
      - Batch-wide smooth negative peak penalty.
    """
    main_a, neg_err_a, probs_a, probs_rim_a = bubble_v3_multitask_loss_per_sample(
        logits_a, aux_a, targets, own_rim, rim_valid, inter_barrier, is_neg
    )
    combined = main_a.float().clone()
    if logits_b_pair is not None and aux_b_pair is not None and pair_idx.numel() > 0:
        main_b, _neg_b, probs_b, probs_rim_b = bubble_v3_multitask_loss_per_sample(
            logits_b_pair,
            aux_b_pair,
            targets[pair_idx],
            own_rim[pair_idx],
            rim_valid[pair_idx],
            inter_barrier[pair_idx],
            is_neg[pair_idx],
        )
        pa = probs_a[pair_idx].float()
        pb = probs_b.float()
        inter_ab = (pa * pb).sum(dim=(1, 2, 3))
        denom_ab = pa.sum(dim=(1, 2, 3)) + pb.sum(dim=(1, 2, 3)) + 1.0
        cons_dice = 1.0 - (2.0 * inter_ab + 1.0) / denom_ab
        cons_l1 = (pa - pb).abs().mean(dim=(1, 2, 3))
        pair_loss = 0.5 * (main_a[pair_idx].float() + main_b.float()) + 0.25 * cons_dice + 0.10 * cons_l1

        if probs_rim_a is not None and probs_rim_b is not None:
            pra = probs_rim_a[pair_idx].float()
            prb = probs_rim_b.float()
            r_inter_ab = (pra * prb).sum(dim=(1, 2, 3))
            r_denom_ab = pra.sum(dim=(1, 2, 3)) + prb.sum(dim=(1, 2, 3)) + 1.0
            rim_cons_dice = 1.0 - (2.0 * r_inter_ab + 1.0) / r_denom_ab
            pair_loss = pair_loss + 0.10 * rim_cons_dice

        combined[pair_idx] = pair_loss

    neg_count = is_neg.sum().float()
    neg_peak_penalty = (
        (is_neg.float() * neg_err_a.float()).sum() / neg_count.clamp_min(1.0)
        if neg_count > 0
        else neg_err_a.float().mean() * 0.0
    )
    return combined.mean() + float(neg_peak_weight) * neg_peak_penalty


def classic_flood_baseline(rgb: np.ndarray, tx: float, ty: float) -> np.ndarray:
    gray = cv2.cvtColor(rgb, cv2.COLOR_RGB2GRAY)
    h, w = gray.shape
    s_ratio = float(min(h, w)) / 256.0
    bright = (gray >= 175).astype(np.uint8)
    sx, sy = int(np.clip(round_half_up(tx), 0, w - 1)), int(np.clip(round_half_up(ty), 0, h - 1))
    max_rad = round_half_up(12.0 * s_ratio)
    if bright[sy, sx] == 0:
        found = False
        for rad in range(1, max_rad + 1):
            y0, y1 = max(0, sy - rad), min(h, sy + rad + 1)
            x0, x1 = max(0, sx - rad), min(w, sx + rad + 1)
            ys, xs = np.where(bright[y0:y1, x0:x1] > 0)
            if len(xs) > 0:
                sy, sx = y0 + int(ys[0]), x0 + int(xs[0])
                found = True
                break
        if not found:
            return np.zeros((h, w), dtype=np.uint8)
    ff = bright.copy()
    mask = np.zeros((h + 2, w + 2), dtype=np.uint8)
    cv2.floodFill(ff, mask, (sx, sy), 2)
    region = (ff == 2).astype(np.uint8)
    inv = (1 - region).astype(np.uint8)
    m2 = np.zeros((h + 2, w + 2), dtype=np.uint8)
    cv2.floodFill(inv, m2, (0, 0), 2)
    filled = np.where(inv == 2, 0, 1).astype(np.uint8)
    dil = cv2.dilate(filled, get_ellipse_kernel(5, s_ratio))
    return np.clip(filled | (dil & (gray < 145).astype(np.uint8)), 0, 1).astype(np.uint8)


def fast_guided_filter_ref(guide_luma01: np.ndarray, prob: np.ndarray, r: int = 4, eps: float = 1e-3) -> np.ndarray:
    """Bit-exact float32 reference matching C++17 & TS BT.709 guided filter."""
    g = guide_luma01.astype(np.float32)
    p = prob.astype(np.float32)

    def box2d(src: np.ndarray) -> np.ndarray:
        inv = np.float32(1.0 / (2 * r + 1))
        pad_x = np.pad(src, ((0, 0), (r, r)), mode="edge")
        cs_x = np.cumsum(np.pad(pad_x, ((0, 0), (1, 0)), mode="constant"), axis=1, dtype=np.float64)
        tmp = ((cs_x[:, 2 * r + 1:] - cs_x[:, :-2 * r - 1]) * float(inv)).astype(np.float32)
        pad_y = np.pad(tmp, ((r, r), (0, 0)), mode="edge")
        cs_y = np.cumsum(np.pad(pad_y, ((1, 0), (0, 0)), mode="constant"), axis=0, dtype=np.float64)
        return ((cs_y[2 * r + 1:, :] - cs_y[:-2 * r - 1, :]) * float(inv)).astype(np.float32)

    corr_ii = box2d(g * g)
    corr_ip = box2d(g * p)
    mean_i = box2d(g)
    mean_p = box2d(p)
    var_i = np.maximum(corr_ii - mean_i * mean_i, np.float32(0.0))
    cov_ip = corr_ip - mean_i * mean_p
    a = cov_ip / (var_i + np.float32(eps))
    b = mean_p - a * mean_i
    mean_a = box2d(a)
    mean_b = box2d(b)
    q = mean_a * g + mean_b
    q = np.clip((q - np.float32(0.38)) * np.float32(2.4), np.float32(0.0), np.float32(1.0))
    return np.floor(q * np.float32(255.0) + np.float32(0.5)).astype(np.uint8)


# ------------------------------------------------------------------------------
# 8. Exact Dynamic .mabm v2/arch3 Export + Disk Reload + Reference Forward
# ------------------------------------------------------------------------------

def fold_conv_bn(conv: nn.Conv2d, bn: nn.BatchNorm2d) -> Tuple[np.ndarray, np.ndarray]:
    w = conv.weight.detach().cpu().float()
    mean = bn.running_mean.detach().cpu().float()
    var = bn.running_var.detach().cpu().float()
    gamma = bn.weight.detach().cpu().float()
    beta = bn.bias.detach().cpu().float()
    scale = gamma / torch.sqrt(var + bn.eps)
    w_folded = w * scale.view(-1, 1, 1, 1)
    b_folded = beta - mean * scale
    return w_folded.numpy(), b_folded.numpy()


def unpack_fp16_u16_array(u16: np.ndarray) -> np.ndarray:
    return u16.view(np.float16).astype(np.float32)


def load_mabm_v3_from_disk(path: Path) -> Tuple[Arch3Spec, np.ndarray, np.ndarray, int]:
    """Read and strictly validate a 64-byte header v2/arch3 .mabm file from disk."""
    raw = path.read_bytes()
    if len(raw) < 64:
        raise ValueError(f"Truncated .mabm file: {len(raw)} < 64 bytes")
    magic, ver, arch, inp_sz, w_cnt, b_cnt, crc = struct.unpack("<4sIIIIII", raw[:28])
    if magic != b"MABM" or ver != MABM_VERSION or arch != MABM_ARCH_ID:
        raise ValueError(f"Invalid .mabm v3 header: magic={magic!r} ver={ver} arch={arch}")
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = struct.unpack("<8H", raw[28:44])
    if raw[44:64] != b"\x00" * 20:
        raise ValueError("Non-zero reserved bytes in .mabm arch3 header[44..63]")
    spec = Arch3Spec(
        input_size=int(inp_sz),
        c0=int(c0),
        c1=int(c1),
        c2=int(c2),
        c3=int(c3),
        cb=int(cb),
        n_bot=int(n_bot),
        cr=int(cr),
        out_channels=int(out_ch),
    )
    exp_w, exp_b, exp_bytes = spec.param_counts()
    if w_cnt != exp_w or b_cnt != exp_b or len(raw) != exp_bytes:
        raise ValueError(
            f"Arch3 param/size mismatch: got w={w_cnt} b={b_cnt} bytes={len(raw)}, "
            f"expected w={exp_w} b={exp_b} bytes={exp_bytes}"
        )
    payload = raw[64:]
    actual_crc = zlib.crc32(payload) & 0xFFFFFFFF
    if actual_crc != crc:
        raise ValueError(f"CRC mismatch: 0x{actual_crc:08x} != 0x{crc:08x}")
    w_bytes = w_cnt * 2
    weights_u16 = np.frombuffer(payload[:w_bytes], dtype="<u2")
    biases_f32 = np.frombuffer(payload[w_bytes:], dtype="<f4").copy()
    weights_f32 = unpack_fp16_u16_array(weights_u16)
    if not (np.all(np.isfinite(weights_f32)) and np.all(np.isfinite(biases_f32))):
        raise ValueError("Non-finite weight or bias detected in .mabm payload")
    return spec, weights_f32, biases_f32, crc


def ref_bilinear_up2x(x: np.ndarray) -> np.ndarray:
    """Exact 2x bilinear upsampling: src = clamp((dst + 0.5) * 0.5 - 0.5, 0, H - 1)."""
    c, h, w = x.shape
    oh, ow = h * 2, w * 2
    sy = np.clip((np.arange(oh, dtype=np.float32) + 0.5) * 0.5 - 0.5, 0.0, float(h - 1))
    sx = np.clip((np.arange(ow, dtype=np.float32) + 0.5) * 0.5 - 0.5, 0.0, float(w - 1))
    y0 = np.floor(sy).astype(np.int32)
    x0 = np.floor(sx).astype(np.int32)
    y1 = np.minimum(y0 + 1, h - 1)
    x1 = np.minimum(x0 + 1, w - 1)
    wy = (sy - y0).astype(np.float32)[:, None]
    wx = (sx - x0).astype(np.float32)[None, :]
    out = np.empty((c, oh, ow), dtype=np.float32)
    for ch in range(c):
        plane = x[ch]
        top = plane[y0][:, x0] * (1.0 - wx) + plane[y0][:, x1] * wx
        bot = plane[y1][:, x0] * (1.0 - wx) + plane[y1][:, x1] * wx
        out[ch] = top * (1.0 - wy) + bot * wy
    return out


def ref_silu(x: np.ndarray) -> np.ndarray:
    xc = np.clip(x, -80.0, 80.0)
    return (xc / (1.0 + np.exp(-xc))).astype(np.float32)


def ref_conv2d(
    x: np.ndarray,
    w: np.ndarray,
    b: np.ndarray,
    stride: int,
    pad: int,
    groups: int,
    act: str,
    dilation: int = 1,
) -> np.ndarray:
    xt = torch.from_numpy(x[None].astype(np.float32))
    wt = torch.from_numpy(w.astype(np.float32))
    bt = torch.from_numpy(b.astype(np.float32))
    yt = F.conv2d(xt, wt, bt, stride=stride, padding=pad, dilation=dilation, groups=groups)
    arr = yt[0].numpy().astype(np.float32)
    if act == "silu":
        return ref_silu(arr)
    if act == "sigmoid":
        xc = np.clip(arr, -80.0, 80.0)
        return (1.0 / (1.0 + np.exp(-xc))).astype(np.float32)
    return arr


def run_mabm_v3_disk_reference_forward(mabm_path: Path, inp_4xSxS: np.ndarray) -> np.ndarray:
    """
    Dynamically reads 64-byte header from v2/arch3 .mabm and replays exact FP32 disk reference forward.
    Returns probability array of shape (out_channels, S, S) [i.e. (2, S, S) for dual-head v3].
    """
    spec, weights, biases, _ = load_mabm_v3_from_disk(mabm_path)
    S = spec.input_size
    if inp_4xSxS.shape != (4, S, S):
        raise ValueError(f"Expected input shape (4, {S}, {S}), got {inp_4xSxS.shape}")
    c0, c1, c2, c3, cb = spec.channels
    cr = spec.cr
    out_ch = spec.out_channels
    wi = 0
    bi = 0

    def take(w_shape: Tuple[int, ...], b_len: int) -> Tuple[np.ndarray, np.ndarray]:
        nonlocal wi, bi
        wn = int(np.prod(w_shape))
        w = weights[wi:wi + wn].reshape(w_shape)
        b = biases[bi:bi + b_len]
        wi += wn
        bi += b_len
        return w, b

    def ds_conv(x: np.ndarray, in_c: int, out_c: int, stride: int) -> np.ndarray:
        dw_w, dw_b = take((in_c, 1, 3, 3), in_c)
        pw_w, pw_b = take((out_c, in_c, 1, 1), out_c)
        y = ref_conv2d(x, dw_w, dw_b, stride=stride, pad=1, groups=in_c, act="silu")
        return ref_conv2d(y, pw_w, pw_b, stride=1, pad=0, groups=1, act="silu")

    def ds_res(x: np.ndarray, ch: int, dilation: int = 1) -> np.ndarray:
        dw_w, dw_b = take((ch, 1, 3, 3), ch)
        pw_w, pw_b = take((ch, ch, 1, 1), ch)
        y = ref_conv2d(x, dw_w, dw_b, stride=1, pad=dilation, dilation=dilation, groups=ch, act="silu")
        h = ref_conv2d(y, pw_w, pw_b, stride=1, pad=0, groups=1, act="none")
        return ref_silu(x + h)

    # 1. enc0 (S)
    e0w, e0b = take((c0, 4, 3, 3), c0)
    s0 = ds_res(ref_conv2d(inp_4xSxS, e0w, e0b, stride=1, pad=1, groups=1, act="silu"), c0, dilation=1)
    # 2. enc1 (S/2)
    s1 = ds_res(ds_conv(s0, c0, c1, stride=2), c1, dilation=1)
    # 3. enc2 (S/4)
    s2 = ds_res(ds_conv(s1, c1, c2, stride=2), c2, dilation=1)
    # 4. enc3 (S/8)
    s3 = ds_res(ds_conv(s2, c2, c3, stride=2), c3, dilation=1)
    # 5. bot (S/16)
    b = ds_conv(s3, c3, cb, stride=2)
    for d in spec.bot_dilations:
        b = ds_res(b, cb, dilation=d)
    # 6..8. decoder
    u3 = ds_conv(np.concatenate([ref_bilinear_up2x(b), s3], axis=0), cb + c3, c3, stride=1)
    u2 = ds_conv(np.concatenate([ref_bilinear_up2x(u3), s2], axis=0), c3 + c2, c2, stride=1)
    u1 = ds_conv(np.concatenate([ref_bilinear_up2x(u2), s1], axis=0), c2 + c1, c1, stride=1)
    # 9. refine (S)
    up0 = ref_bilinear_up2x(u1)
    rpw, rpb = take((cr, c1 + c0 + 4, 1, 1), cr)
    r = ref_conv2d(np.concatenate([up0, s0, inp_4xSxS], axis=0), rpw, rpb, stride=1, pad=0, groups=1, act="silu")
    feat = ds_res(ds_res(r, cr, dilation=1), cr, dilation=2)
    # 10. head (S)
    hw, hb = take((out_ch, cr, 1, 1), out_ch)
    prob = ref_conv2d(feat, hw, hb, stride=1, pad=0, groups=1, act="sigmoid")
    assert wi == len(weights) and bi == len(biases), f"Cursor mismatch: {wi}/{len(weights)}, {bi}/{len(biases)}"
    return prob


def build_analytic_golden_input_v3(input_size: int = DEFAULT_INPUT_SIZE) -> Tuple[np.ndarray, Dict[str, Any]]:
    """
    Pure analytic SxSx4 v3 fixture (ZERO OpenCV antialiasing dependency!)
    with resolution-invariant Channel-4 v3 (8-conn + R8-a + half-up scaling).
    """
    S = int(input_size)
    s_ratio = float(S) / 256.0
    xx, yy = get_grid_xy(S)
    canvas = np.full((S, S, 3), 255, dtype=np.uint8)
    ec_x = 128.0 * s_ratio
    ec_y = 124.0 * s_ratio
    ea_x = 72.0 * s_ratio
    ea_y = 92.0 * s_ratio
    dist2 = ((xx - ec_x) / ea_x) ** 2 + ((yy - ec_y) / ea_y) ** 2
    ring = (dist2 >= 0.94) & (dist2 <= 1.06)
    canvas[ring] = (0, 0, 0)

    col0_a, col0_b = 106.0 * s_ratio, 114.0 * s_ratio
    col1_a, col1_b = 138.0 * s_ratio, 146.0 * s_ratio
    sy0, sy1 = 74.0 * s_ratio, 172.0 * s_ratio
    dash_p = max(2, round_half_up(14.0 * s_ratio))
    dash_on = max(1, round_half_up(10.0 * s_ratio))
    strokes = (
        (((xx >= col0_a) & (xx <= col0_b)) | ((xx >= col1_a) & (xx <= col1_b)))
        & (yy >= sy0) & (yy <= sy1)
        & (((yy.astype(np.int32) - round_half_up(sy0)) % dash_p) < dash_on)
    )
    canvas[strokes] = (20, 20, 20)
    tap = compute_hybrid_cavity_tap_map(canvas, ec_x, ec_y, xx, yy)
    inp = np.zeros((4, S, S), dtype=np.float32)
    inp[0:3] = canvas.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
    inp[3] = tap

    meta = {
        "kind": "analytic_oval_strokes_v3",
        "inputSize": S,
        "sRatio": s_ratio,
        "ellipseCenter": [ec_x, ec_y],
        "ellipseAxes": [ea_x, ea_y],
        "ringDist2Range": [0.94, 1.06],
        "strokeColumns": [[col0_a, col0_b], [col1_a, col1_b]],
        "strokeYRange": [sy0, sy1],
        "strokeDashPeriod": dash_p,
        "strokeDashOn": dash_on,
        "strokeValue": 20,
        "tapSeed": [ec_x, ec_y],
        "sigmaNear": TAP_SIGMA_NEAR_BASE * s_ratio,
        "sigmaFar": TAP_SIGMA_FAR_BASE * s_ratio,
        "weightNear": TAP_WEIGHT_NEAR,
        "weightFar": TAP_WEIGHT_FAR,
        "weightCav": TAP_WEIGHT_CAV,
        "cavPullAlpha": CAV_PULL_ALPHA,
        "cavWhiteLumaMin": CAV_WHITE_LUMA_MIN,
        "seedRadius": round_half_up(12.0 * s_ratio),
        "cavDilateRadius": round_half_up(2.0 * s_ratio),
        "connectivity": 8,
        "r8aEnabled": True,
    }
    return inp, meta


def export_mabm_v3_and_golden(model: BubbleMicroUNetV3, out_mabm: Path, out_golden: Path) -> Dict[str, Any]:
    raw = model.module if hasattr(model, "module") else model
    raw.eval()
    spec: Arch3Spec = raw.spec
    exp_w, exp_b, exp_bytes = spec.param_counts()

    w_list: List[np.ndarray] = []
    b_list: List[np.ndarray] = []

    def emit_conv_bn(conv: nn.Conv2d, bn: nn.BatchNorm2d) -> None:
        wf, bf = fold_conv_bn(conv, bn)
        w_list.append(wf.astype(np.float16).ravel())
        b_list.append(bf.astype(np.float32).ravel())

    def emit_ds(blk: nn.Module) -> None:
        emit_conv_bn(blk.dw, blk.dw_bn)
        emit_conv_bn(blk.pw, blk.pw_bn)

    # Exact sequential order matching run_mabm_v3_disk_reference_forward / C++17 / TS:
    # 1. enc0
    emit_conv_bn(raw.enc0_conv, raw.enc0_bn)
    emit_ds(raw.enc0_res)
    # 2. enc1
    emit_ds(raw.down1)
    emit_ds(raw.enc1_res)
    # 3. enc2
    emit_ds(raw.down2)
    emit_ds(raw.enc2_res)
    # 4. enc3
    emit_ds(raw.down3)
    emit_ds(raw.enc3_res)
    # 5. bot
    emit_ds(raw.down4)
    for blk in raw.bot_blocks:
        emit_ds(blk)
    # 6..8. decoder
    emit_ds(raw.dec3)
    emit_ds(raw.dec2)
    emit_ds(raw.dec1)
    # 9. refine (d=1 -> d=2)
    emit_conv_bn(raw.refine_proj, raw.refine_proj_bn)
    emit_ds(raw.refine_res1)
    emit_ds(raw.refine_res2)
    # 10. head (aux_boundary_head intentionally omitted!)
    hw = raw.head.weight.detach().cpu().float().numpy().astype(np.float16).ravel()
    hb = raw.head.bias.detach().cpu().float().numpy().astype(np.float32).ravel()
    w_list.append(hw)
    b_list.append(hb)

    all_w_fp16 = np.concatenate(w_list)
    all_b_fp32 = np.concatenate(b_list)
    assert all_w_fp16.size == exp_w, f"Unexpected arch3 weight count: {all_w_fp16.size} != {exp_w}"
    assert all_b_fp32.size == exp_b, f"Unexpected arch3 bias count: {all_b_fp32.size} != {exp_b}"

    payload = all_w_fp16.astype("<f2").tobytes() + all_b_fp32.astype("<f4").tobytes()
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    header = struct.pack(
        "<4sIIIIII8H20x",
        b"MABM",
        MABM_VERSION,
        MABM_ARCH_ID,
        spec.input_size,
        all_w_fp16.size,
        all_b_fp32.size,
        crc,
        spec.c0,
        spec.c1,
        spec.c2,
        spec.c3,
        spec.cb,
        spec.n_bot,
        spec.cr,
        spec.out_channels,
    )
    assert len(header) == 64
    out_mabm.parent.mkdir(parents=True, exist_ok=True)
    out_mabm.write_bytes(header + payload)
    assert out_mabm.stat().st_size == exp_bytes, f"Size mismatch: {out_mabm.stat().st_size} != {exp_bytes}"
    print(
        f"[OK] Wrote {out_mabm} ({out_mabm.stat().st_size:,} bytes, v{MABM_VERSION}/arch{MABM_ARCH_ID}, "
        f"S={spec.input_size}, ch={spec.channels}, n_bot={spec.n_bot}, cr={spec.cr}, out={spec.out_channels}, "
        f"W={exp_w:,}, B={exp_b:,}, CRC32=0x{crc:08x})",
        flush=True,
    )

    # Disk-reload bit-exact reference forward
    analytic_inp, fixture_meta = build_analytic_golden_input_v3(spec.input_size)
    prob_disk_ref = run_mabm_v3_disk_reference_forward(out_mabm, analytic_inp)  # (out_ch, S, S)

    with torch.no_grad():
        dev = next(raw.parameters()).device
        prob_pt = torch.sigmoid(raw(torch.from_numpy(analytic_inp[None]).to(dev)))[0].cpu().numpy()

    max_fp16_drift_ch0 = float(np.max(np.abs(prob_disk_ref[0] - prob_pt[0])))
    mean_fp16_drift_ch0 = float(np.mean(np.abs(prob_disk_ref[0] - prob_pt[0])))
    if spec.out_channels >= 2:
        max_fp16_drift_ch1 = float(np.max(np.abs(prob_disk_ref[1] - prob_pt[1])))
        mean_fp16_drift_ch1 = float(np.mean(np.abs(prob_disk_ref[1] - prob_pt[1])))
    else:
        max_fp16_drift_ch1 = 0.0
        mean_fp16_drift_ch1 = 0.0
    print(
        f"[CHECK] FP16 disk-reload vs PyTorch FP32: ch0 max_abs={max_fp16_drift_ch0:.6f} (mean={mean_fp16_drift_ch0:.6f}), "
        f"ch1 max_abs={max_fp16_drift_ch1:.6f} (mean={mean_fp16_drift_ch1:.6f})",
        flush=True,
    )

    step16 = spec.input_size // 16
    off16 = step16 // 2
    grid16 = np.floor(prob_disk_ref[0, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
    assert len(grid16) == 16 and len(grid16[0]) == 16
    if spec.out_channels >= 2:
        rim_grid16: Optional[List[List[int]]] = np.floor(
            prob_disk_ref[1, off16::step16, off16::step16] * 255.0 + 0.5
        ).astype(int).tolist()
        assert rim_grid16 is not None and len(rim_grid16) == 16 and len(rim_grid16[0]) == 16
        expected_rim_area = int((prob_disk_ref[1] >= 0.5).sum())
    else:
        rim_grid16 = None
        expected_rim_area = 0

    gy, gx = np.meshgrid(np.arange(64, dtype=np.float32), np.arange(64, dtype=np.float32), indexing="ij")
    gf_dist2 = ((gx - 32.0) / 18.0) ** 2 + ((gy - 32.0) / 22.0) ** 2
    gf_guide = np.where((gf_dist2 >= 0.85) & (gf_dist2 <= 1.15), 0.05, 0.96).astype(np.float32)
    gf_prob = np.clip(1.0 - (gf_dist2 - 0.75) * 1.1, 0.0, 1.0).astype(np.float32)
    gf_out = fast_guided_filter_ref(gf_guide, gf_prob, r=4, eps=1e-3)
    gf_grid8 = gf_out[4::8, 4::8].astype(int).tolist()

    fixture_payload = {
        **fixture_meta,
        "expectedGrid16x16U8": grid16,
        "expectedRimGrid16x16U8": rim_grid16,
        "expectedForegroundArea": int((prob_disk_ref[0] >= 0.5).sum()),
        "expectedRimArea": expected_rim_area,
    }

    golden = {
        "schemaVersion": 2,
        "modelFile": out_mabm.name,
        "modelBytes": exp_bytes,
        "version": MABM_VERSION,
        "arch": MABM_ARCH_ID,
        "inputSize": spec.input_size,
        "headerSpec": spec.to_header_dict(),
        "weightCount": exp_w,
        "biasCount": exp_b,
        "crc32Hex": f"{crc:08x}",
        "upsampleRule": "src = clamp((dst + 0.5) * 0.5 - 0.5, 0, H - 1)",
        "botDilations": list(spec.bot_dilations),
        "refineDilations": [1, 2],
        "tapRule": "v3(sRatio=S/256): 0.28*exp(-d2Tap/(2*(14*sR)^2)) + 0.42*exp(-d2Eff/(2*(56*sR)^2)) + 0.30*cavHint(luma>=192,1px4Erode,8conn,R8a,dilR=floor(2*sR+0.5),pull=0.45)",
        "fp16ReloadMaxAbsDriftVsFp32": round(max_fp16_drift_ch0, 6),
        "fp16ReloadRimMaxAbsDriftVsFp32": round(max_fp16_drift_ch1, 6),
        "fixture": fixture_payload,
        "guidedFilterFixture": {
            "size": 64,
            "r": 4,
            "eps": 1e-3,
            "expectedGrid8x8U8": gf_grid8,
        },
    }
    out_golden.parent.mkdir(parents=True, exist_ok=True)
    out_golden.write_text(json.dumps(golden, indent=2) + "\n", encoding="utf-8")
    print(f"[OK] Wrote bit-exact FP16-reloaded v3 golden vector {out_golden}", flush=True)
    return {
        "crc32Hex": f"{crc:08x}",
        "mabm_bytes": exp_bytes,
        "weight_count": exp_w,
        "bias_count": exp_b,
        "fp16_max_abs_drift": max_fp16_drift_ch0,
        "fp16_mean_abs_drift": mean_fp16_drift_ch0,
        "fp16_rim_max_abs_drift": max_fp16_drift_ch1,
        "fp16_rim_mean_abs_drift": mean_fp16_drift_ch1,
        "golden_fg_area": int((prob_disk_ref[0] >= 0.5).sum()),
        "golden_rim_area": expected_rim_area,
    }


# ------------------------------------------------------------------------------
# 9. Evaluation Suite (Core + Race Metrics + sRatio-Scaled Stage-3) & 32-Row Gallery
# ------------------------------------------------------------------------------

@torch.no_grad()
def evaluate_pos_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> Tuple[float, float, float]:
    """Returns (mean_iou, mean_3x3_bf1, empty_collapse_rate) on Ch0 sticker logits."""
    model.eval()
    ious: List[float] = []
    bf1s: List[float] = []
    empties: List[float] = []
    for batch in loader:
        inp = batch[0].to(device, non_blocking=True)
        tgt = batch[1].to(device, non_blocking=True)
        S = int(inp.shape[-1])
        s_ratio = float(S) / 256.0
        min_empty_px = float(round_half_up(32.0 * s_ratio * s_ratio))
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)[:, 0:1]
        probs = (torch.sigmoid(logits) >= 0.5).float()
        pred_area = probs.sum(dim=(1, 2, 3))
        empties.extend((pred_area < min_empty_px).float().cpu().tolist())
        inter = (probs * tgt).sum(dim=(1, 2, 3))
        union = ((probs + tgt) > 0.5).float().sum(dim=(1, 2, 3)).clamp_min(1.0)
        ious.extend((inter / union).cpu().tolist())
        p_dil = F.max_pool2d(probs, 3, 1, 1) - (-F.max_pool2d(-probs, 3, 1, 1))
        t_dil = F.max_pool2d(tgt, 3, 1, 1) - (-F.max_pool2d(-tgt, 3, 1, 1))
        b_inter = (p_dil * t_dil).sum(dim=(1, 2, 3))
        b_den = p_dil.sum(dim=(1, 2, 3)) + t_dil.sum(dim=(1, 2, 3)) + 1e-6
        bf1s.extend((2.0 * b_inter / b_den).cpu().tolist())
    return float(np.mean(ious)), float(np.mean(bf1s)), float(np.mean(empties))


@torch.no_grad()
def recalibrate_bn_stats(model: nn.Module, loader: DataLoader, device: torch.device, max_batches: int = 40) -> None:
    """Recompute exact BatchNorm running_mean/running_var for EMA weights before export."""
    momenta: Dict[nn.Module, Optional[float]] = {}
    for m in model.modules():
        if isinstance(m, nn.BatchNorm2d):
            m.reset_running_stats()
            momenta[m] = m.momentum
            m.momentum = None
    model.train()
    seen = 0
    for batch in loader:
        inp = batch[0].to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            _ = model(inp)
        seen += 1
        if seen >= max_batches:
            break
    for m, mom in momenta.items():
        m.momentum = mom
    model.eval()


@torch.no_grad()
def evaluate_neg_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> Tuple[float, float]:
    """Returns (mean_max_prob_neg, fp_rate_at_0.5) on Ch0 sticker logits."""
    model.eval()
    max_probs: List[float] = []
    for batch in loader:
        inp = batch[0].to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)[:, 0:1]
        probs = torch.sigmoid(logits)
        peaks = probs.amax(dim=(1, 2, 3))
        max_probs.extend(peaks.cpu().tolist())
    arr = np.array(max_probs, dtype=np.float32)
    return float(arr.mean()), float((arr >= 0.5).mean())


def passes_stage3_six_gates(prob_map: np.ndarray, tx: float, ty: float) -> bool:
    """
    Resolution-invariant Python twin of C++17 & Web TS Stage-3 six-gate check (v4.4.3 sRatio + R5):
      - All distance/area constants scale by sRatio = S / 256.0 via floor(val + 0.5) (exact parity at S=256).
    """
    h, w = prob_map.shape
    s_ratio = float(min(h, w)) / 256.0
    s_ratio2 = s_ratio * s_ratio
    seed_r = round_half_up(22.0 * s_ratio)
    min_filled_area = round_half_up(320.0 * s_ratio2)
    large_area_thr = round_half_up(2400.0 * s_ratio2)
    r5_min_filled = round_half_up(640.0 * s_ratio2)
    r5_min_shaved = round_half_up(240.0 * s_ratio2)
    r5_shave_dist = 2.95 * s_ratio

    bin50 = (prob_map >= 0.5).astype(np.uint8)
    if not bin50.any():
        return False

    itx = max(0, min(w - 1, round_half_up(tx)))
    ity = max(0, min(h - 1, round_half_up(ty)))
    y0 = max(0, ity - seed_r)
    y1 = min(h, ity + seed_r + 1)
    x0 = max(0, itx - seed_r)
    x1 = min(w, itx + seed_r + 1)
    sub = bin50[y0:y1, x0:x1]
    sy, sx = np.where(sub > 0)
    if len(sx) == 0:
        return False
    dy = (sy + y0) - ity
    dx = (sx + x0) - itx
    d2 = dx * dx + dy * dy
    best_i = int(np.argmin(d2))
    if int(d2[best_i]) > seed_r * seed_r:
        return False
    seed_x = int(sx[best_i] + x0)
    seed_y = int(sy[best_i] + y0)

    _, labels = cv2.connectedComponents(bin50, connectivity=4)
    seed_lbl = int(labels[seed_y, seed_x])
    if seed_lbl <= 0:
        return False
    comp = (labels == seed_lbl).astype(np.uint8)
    raw_pre_fill_area = int(comp.sum())
    if raw_pre_fill_area < min_filled_area:
        return False

    inv = (1 - comp).astype(np.uint8)
    pad_inv = np.pad(inv, ((1, 1), (1, 1)), mode="constant", constant_values=1)
    _, ext_labels = cv2.connectedComponents(pad_inv, connectivity=4)
    ext_lbl = int(ext_labels[0, 0])
    filled = (ext_labels[1:-1, 1:-1] != ext_lbl).astype(np.uint8)

    filled_area = int(filled.sum())
    if filled_area < min_filled_area:
        return False
    ys, xs = np.where(filled > 0)
    box_w = int(xs.max() - xs.min() + 1)
    box_h = int(ys.max() - ys.min() + 1)

    def _boundary_perim(mask_bin: np.ndarray) -> int:
        up = np.zeros_like(mask_bin)
        up[1:, :] = mask_bin[:-1, :]
        dn = np.zeros_like(mask_bin)
        dn[:-1, :] = mask_bin[1:, :]
        lf = np.zeros_like(mask_bin)
        lf[:, 1:] = mask_bin[:, :-1]
        rt = np.zeros_like(mask_bin)
        rt[:, :-1] = mask_bin[:, 1:]
        interior = mask_bin & up & dn & lf & rt
        return int((mask_bin - interior).sum())

    perim = _boundary_perim(filled)
    if perim <= 0:
        return False

    pre_fill_solidity = float(raw_pre_fill_area) / float(filled_area)
    probs_in = prob_map[filled > 0]
    mean_prob = float(probs_in.mean())
    high_conf_ratio = float((probs_in >= 0.75).mean())
    fill_to_box = float(filled_area) / float(max(1, box_w * box_h))
    compactness = (4.0 * math.pi * float(filled_area)) / float(perim * perim)

    if pre_fill_solidity < 0.68 or mean_prob < 0.62 or high_conf_ratio < 0.40:
        return False

    min_fill_to_box = 0.24 if (filled_area >= large_area_thr and mean_prob >= 0.70 and pre_fill_solidity >= 0.76) else 0.34
    if fill_to_box < min_fill_to_box:
        return False

    if compactness >= 0.12:
        return True

    # R5 spiky-burst r = 3*sRatio shaved-core compactness exemption
    if filled_area >= r5_min_filled and pre_fill_solidity >= 0.75 and mean_prob >= 0.68:
        pad_f = np.pad(filled, ((1, 1), (1, 1)), mode="constant", constant_values=0)
        dist_ext = cv2.distanceTransform(pad_f, cv2.DIST_L2, cv2.DIST_MASK_PRECISE)[1:-1, 1:-1]
        shaved = ((filled > 0) & (dist_ext >= r5_shave_dist)).astype(np.uint8)
        shaved_area = int(shaved.sum())
        if shaved_area >= r5_min_shaved:
            shaved_perim = _boundary_perim(shaved)
            if shaved_perim > 0:
                core_compactness = (4.0 * math.pi * float(shaved_area)) / float(shaved_perim * shaved_perim)
                if core_compactness >= 0.22:
                    return True
    return False


@torch.no_grad()
def evaluate_neg_ood_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> Tuple[float, float, float]:
    """Returns (mean_max_prob_neg_ood, fp_rate_at_0.5, stage3_six_gate_fp_rate)."""
    model.eval()
    max_probs: List[float] = []
    stage3_fps: List[float] = []
    for batch in loader:
        inp = batch[0]
        tap_xy = batch[-1].numpy() if len(batch) >= 7 else None
        tap_maps = inp[:, 3].numpy()
        inp_dev = inp.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp_dev)
        probs = torch.sigmoid(logits)[:, 0].cpu().numpy()
        for bi in range(probs.shape[0]):
            pmap = probs[bi]
            max_probs.append(float(pmap.max()))
            if tap_xy is not None:
                tx, ty = float(tap_xy[bi, 0]), float(tap_xy[bi, 1])
            else:
                flat_idx = int(np.argmax(tap_maps[bi]))
                ty_i, tx_i = divmod(flat_idx, pmap.shape[1])
                tx, ty = float(tx_i), float(ty_i)
            stage3_fps.append(1.0 if passes_stage3_six_gates(pmap, tx, ty) else 0.0)
    arr = np.array(max_probs, dtype=np.float32)
    s3_arr = np.array(stage3_fps, dtype=np.float32)
    return float(arr.mean()), float((arr >= 0.5).mean()), float(s3_arr.mean())


@torch.no_grad()
def evaluate_tap_consistency_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> Tuple[float, float]:
    """Returns (mean_extreme_tap_pair_iou, mean_vs_gt_iou) across 200 multi-chamber / large-span bubbles."""
    model.eval()
    pair_ious: List[float] = []
    gt_ious: List[float] = []
    for inp_a, inp_b, tgt in loader:
        inp_a = inp_a.to(device, non_blocking=True)
        inp_b = inp_b.to(device, non_blocking=True)
        tgt = tgt.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            la = model(inp_a)[:, 0:1]
            lb = model(inp_b)[:, 0:1]
        pa = (torch.sigmoid(la) >= 0.5).float()
        pb = (torch.sigmoid(lb) >= 0.5).float()
        inter_ab = (pa * pb).sum(dim=(1, 2, 3))
        union_ab = ((pa + pb) > 0.5).float().sum(dim=(1, 2, 3)).clamp_min(1.0)
        pair_ious.extend((inter_ab / union_ab).cpu().tolist())

        inter_a = (pa * tgt).sum(dim=(1, 2, 3))
        union_a = ((pa + tgt) > 0.5).float().sum(dim=(1, 2, 3)).clamp_min(1.0)
        inter_b = (pb * tgt).sum(dim=(1, 2, 3))
        union_b = ((pb + tgt) > 0.5).float().sum(dim=(1, 2, 3)).clamp_min(1.0)
        gt_ious.extend((0.5 * (inter_a / union_a + inter_b / union_b)).cpu().tolist())
    return float(np.mean(pair_ious)), float(np.mean(gt_ious))


@torch.no_grad()
def evaluate_explosion_rim_loader(
    model: nn.Module, loader: DataLoader, device: torch.device
) -> Tuple[float, float, float]:
    """
    Evaluates 80 white/light-bg thick-black-spike explosion bubbles.
    Returns (val_explosion_rim_recall, val_explosion_touching_hair_leak, val_explosion_sticker_rim_recall):
      - Dual-head (out_ch==2): rim recall checks (p_sticker>=0.5) & (p_rim>=0.35) on own_rim;
      - Single-head (out_ch==1): rim recall checks (p_sticker>=0.5) on own_rim.
      - hair_leak: fraction of hard-barrier pixels (hair/frame) falsely absorbed by p_sticker>=0.5.
    """
    model.eval()
    rim_recalls: List[float] = []
    sticker_rim_recalls: List[float] = []
    hair_leaks: List[float] = []
    for inp, _gt, own_rim, barrier in loader:
        inp = inp.to(device, non_blocking=True)
        own_rim = own_rim.to(device, non_blocking=True)
        barrier = barrier.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)
        p_st = torch.sigmoid(logits[:, 0:1])
        pred_st = (p_st >= 0.5)
        if logits.shape[1] >= 2:
            p_rim = torch.sigmoid(logits[:, 1:2])
            pred_rim = pred_st & (p_rim >= 0.35)
        else:
            pred_rim = pred_st

        rim_gt = (own_rim > 0.5)
        bar_gt = (barrier > 0.5)
        for bi in range(inp.shape[0]):
            r_den = float(rim_gt[bi].sum().item())
            if r_den > 0:
                rim_recalls.append(float((pred_rim[bi] & rim_gt[bi]).sum().item()) / r_den)
                sticker_rim_recalls.append(float((pred_st[bi] & rim_gt[bi]).sum().item()) / r_den)
            b_den = float(bar_gt[bi].sum().item())
            if b_den > 0:
                hair_leaks.append(float((pred_st[bi] & bar_gt[bi]).sum().item()) / b_den)
    return (
        float(np.mean(rim_recalls)) if rim_recalls else 0.0,
        float(np.mean(hair_leaks)) if hair_leaks else 0.0,
        float(np.mean(sticker_rim_recalls)) if sticker_rim_recalls else 0.0,
    )


@torch.no_grad()
def evaluate_black_bg_uniflash_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> float:
    """Evaluates 80 pure/half black-bg uniflash & jagged white burst bubbles -> mean full-sticker IoU."""
    model.eval()
    ious: List[float] = []
    for inp, gt, _own_rim in loader:
        inp = inp.to(device, non_blocking=True)
        gt = gt.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)[:, 0:1]
        pred = (torch.sigmoid(logits) >= 0.5).float()
        inter = (pred * gt).sum(dim=(1, 2, 3))
        union = ((pred + gt) > 0.5).float().sum(dim=(1, 2, 3)).clamp_min(1.0)
        ious.extend((inter / union).cpu().tolist())
    return float(np.mean(ious)) if ious else 0.0


@torch.no_grad()
def evaluate_45deg_touching_leak_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> float:
    """Evaluates 60 45-deg 1-2px antialiased black-line tight pairs -> mean leaked neighbor pixels (target 0.0 px)."""
    model.eval()
    leak_pxs: List[float] = []
    for inp, _gt, other_inner in loader:
        inp = inp.to(device, non_blocking=True)
        other_inner = other_inner.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)[:, 0:1]
        pred = (torch.sigmoid(logits) >= 0.5).float()
        leaks = (pred * (other_inner > 0.5).float()).sum(dim=(1, 2, 3))
        leak_pxs.extend(leaks.cpu().tolist())
    return float(np.mean(leak_pxs)) if leak_pxs else 0.0


def compute_race_composite_score(
    val_pos_miou: float,
    val_explosion_rim_recall: float,
    val_black_bg_uniflash_iou: float,
    val_tap_consistency_iou: float,
) -> float:
    return (
        0.30 * float(val_pos_miou)
        + 0.25 * float(val_explosion_rim_recall)
        + 0.25 * float(val_black_bg_uniflash_iou)
        + 0.20 * float(val_tap_consistency_iou)
    )


def make_checkerboard(h: int, w: int, cell: int = 12) -> np.ndarray:
    yy, xx = np.mgrid[0:h, 0:w]
    chk = (((xx // cell) + (yy // cell)) % 2 == 0).astype(np.uint8)
    out = np.empty((h, w, 3), dtype=np.uint8)
    out[chk == 1] = (232, 232, 236)
    out[chk == 0] = (196, 198, 206)
    return out


def composite_on_checker(rgb: np.ndarray, alpha_u8: np.ndarray) -> np.ndarray:
    bg = make_checkerboard(rgb.shape[0], rgb.shape[1]).astype(np.float32)
    a = (alpha_u8.astype(np.float32) / 255.0)[:, :, None]
    return np.clip(rgb.astype(np.float32) * a + bg * (1.0 - a), 0, 255).astype(np.uint8)


def generate_val_cutout_gallery_v3(
    mabm_path: Path,
    spec: Arch3Spec,
    val_jp_ds: MangaBubbleV2Dataset,
    val_zh_ds: MangaBubbleV2Dataset,
    val_hard_ds: MangaBubbleV2Dataset,
    val_neg_ds: MangaBubbleV2Dataset,
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    out_png: Path,
) -> Dict[str, Any]:
    """
    32-row visual inspection gallery using ACTUAL disk-reloaded arch3 .mabm weights:
      - 6 real JP val balloons, 4 hard JP, 6 ZH scanlation, 2 conjoined TapA/TapB,
        4 classic synth stress rows, 4 hard negative char rows, 2 OOD emblem negative rows,
      - PLUS 4 dedicated v4.4.3 race rows:
          1) V3-Explode-Hair (white-bg thick-black explosion bubble touching character hair)
          2) V3-BlackBg-Uniflash (pure black-bg radiating urchin uniflash bubble)
          3) V3-HalfBlack-Burst (half black-bg crossing white gutter jagged white burst)
          4) V3-Diag45-Conjoined (45-deg narrow diagonal neck conjoined bubble)
      - 4 columns: Input+Tap | Classic Flood Baseline | UNet-v3 Sticker Cutout | Ch1 own_rim Heatmap
    """
    S = spec.input_size
    rows: List[Tuple[str, np.ndarray, np.ndarray, float, float, bool]] = []
    for i in range(6):
        rgb, gt, _rim, _bar, tx, ty, is_neg = val_jp_ds.get_sample_components(i * 37 + 3)
        rows.append((f"JP-{i+1:02d}", rgb, gt, tx, ty, is_neg))
    for i in range(4):
        rgb, gt, _rim, _bar, tx, ty, is_neg = val_hard_ds.get_sample_components(i * 41 + 11)
        rows.append((f"JP-Hard-{i+1:02d}", rgb, gt, tx, ty, is_neg))
    for i in range(6):
        rgb, gt, _rim, _bar, tx, ty, is_neg = val_zh_ds.get_sample_components(i * 29 + 5)
        rows.append((f"ZH-Scan-{i+1:02d}", rgb, gt, tx, ty, is_neg))

    synth_rng = random.Random(SEED + 2026)
    conj_rgb, conj_gt, _conj_rim, conj_txt, _conj_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, synth_rng, S, force_style="conjoined_chain", force_bg="halftone"
    )
    (c_txa, c_tya), (c_txb, c_tyb) = sample_two_extreme_taps(conj_gt, conj_txt, synth_rng, S)
    rows.append(("Synth-Conj-TapA", conj_rgb, conj_gt, c_txa, c_tya, False))
    rows.append(("Synth-Conj-TapB", conj_rgb, conj_gt, c_txb, c_tyb, False))

    def _center_tap(gt_m: np.ndarray, txt_m: np.ndarray) -> Tuple[float, float]:
        ys, xs = np.where((txt_m > 0) & (gt_m > 0))
        if len(xs) == 0:
            ys, xs = np.where(gt_m > 0)
        return (float(xs.mean()) if len(xs) else S * 0.5), (float(ys.mean()) if len(ys) else S * 0.5)

    for tag, st, bg in (
        ("Synth-Rect", "rect_narration", "halftone"),
        ("Synth-Touch", "touching_pair", "speedlines"),
        ("Synth-BlackBg", "thin_tail", "pure_black"),
        ("Synth-Wedge", "wedge_corner", "halftone"),
    ):
        rgb, gt, _rim, txt, _bar = synthesize_procedural_extreme_sample(sc_fonts, tc_fonts, synth_rng, S, force_style=st, force_bg=bg)
        tx, ty = _center_tap(gt, txt)
        rows.append((tag, rgb, gt, tx, ty, False))

    for i in range(4):
        rgb, gt, _rim, _bar, tx, ty, is_neg = val_neg_ds.get_sample_components(i * 17 + 2)
        rows.append((f"NEG-Char-{i+1:02d}", rgb, gt, tx, ty, True))

    ood_rng = random.Random(SEED + 4410)
    zero_gt = np.zeros((S, S), dtype=np.uint8)
    for tag, fam in (("NEG-Emblem-01", "typhoon_smiley"), ("NEG-Emblem-02", "clock_gauge")):
        rgb_e, tx_e, ty_e = synthesize_ood_emblem_negative(ood_rng, S, force_family=fam, apply_domain_aug=True)
        rows.append((tag, rgb_e, zero_gt, tx_e, ty_e, True))

    # 4 dedicated fixed v4.4.3 race showcase rows
    race_rng = random.Random(SEED + 4430)
    r1_rgb, r1_gt, r1_rim, r1_txt, _r1_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, race_rng, S, force_style="spiky_burst", force_bg="white", force_hard_barrier=True
    )
    r1_tx, r1_ty = _center_tap((r1_gt & (1 - r1_rim)).astype(np.uint8), r1_txt)
    rows.append(("V3-Explode-Hair", r1_rgb, r1_gt, r1_tx, r1_ty, False))

    r2_rgb, r2_gt, r2_rim, r2_txt, _r2_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, race_rng, S, force_style="uniflash_black_bg", force_bg="pure_black", force_submode="urchin"
    )
    r2_tx, r2_ty = _center_tap((r2_gt & (1 - r2_rim)).astype(np.uint8), r2_txt)
    rows.append(("V3-BlackBg-Uniflash", r2_rgb, r2_gt, r2_tx, r2_ty, False))

    r3_rgb, r3_gt, r3_rim, r3_txt, _r3_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, race_rng, S, force_style="uniflash_black_bg", force_bg="half_black_gutter", force_submode="jagged_white"
    )
    r3_tx, r3_ty = _center_tap((r3_gt & (1 - r3_rim)).astype(np.uint8), r3_txt)
    rows.append(("V3-HalfBlack-Burst", r3_rgb, r3_gt, r3_tx, r3_ty, False))

    r4_rgb, r4_gt, _r4_rim, r4_txt, _r4_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, race_rng, S, force_style="conjoined_chain", force_bg="halftone", force_submode="diag45_narrow"
    )
    (r4_tx, r4_ty), _ = sample_two_extreme_taps(r4_gt, r4_txt, race_rng, S)
    rows.append(("V3-Diag45-Conjoined", r4_rgb, r4_gt, r4_tx, r4_ty, False))

    xx, yy = get_grid_xy(S)
    tile_sz = 224
    pad = 8
    header_h = 34
    cols = 4
    n_rows = len(rows)
    grid_w = cols * tile_sz + (cols + 1) * pad
    grid_h = header_h + n_rows * (tile_sz + 24 + pad) + pad
    canvas = np.full((grid_h, grid_w, 3), 248, dtype=np.uint8)

    col_titles = [
        "1. Input Crop + Tap (Red +)",
        "2. Classic Flood Baseline",
        "3. UNet-v3 Sticker Cutout",
        "4. Ch1 own_rim Heatmap" if spec.out_channels >= 2 else "4. Ch0 Sticker Prob Heatmap",
    ]
    for ci, title in enumerate(col_titles):
        x = pad + ci * (tile_sz + pad) + 4
        cv2.putText(canvas, title, (x, 23), cv2.FONT_HERSHEY_SIMPLEX, 0.48, (25, 25, 30), 1, cv2.LINE_AA)

    classic_ious: List[float] = []
    unet_ious: List[float] = []
    neg_peaks: List[float] = []

    for r_idx, (tag, rgb, gt, tx, ty, is_neg) in enumerate(rows):
        tap_map = compute_hybrid_cavity_tap_map(rgb, tx, ty, xx, yy)
        inp = np.zeros((4, S, S), dtype=np.float32)
        inp[0:3] = rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        inp[3] = tap_map

        probs_all = run_mabm_v3_disk_reference_forward(mabm_path, inp)
        prob_st = probs_all[0]
        prob_rim = probs_all[1] if probs_all.shape[0] >= 2 else prob_st

        guide = (0.2126 * rgb[:, :, 0] + 0.7152 * rgb[:, :, 1] + 0.0722 * rgb[:, :, 2]).astype(np.float32) / 255.0
        snapped_u8 = fast_guided_filter_ref(guide, prob_st, r=4, eps=1e-3)
        classic_bin = classic_flood_baseline(rgb, tx, ty)

        c1 = rgb.copy()
        itx, ity = round_half_up(tx), round_half_up(ty)
        cv2.drawMarker(c1, (itx, ity), (235, 30, 30), cv2.MARKER_CROSS, 18, 2, cv2.LINE_AA)
        c2 = composite_on_checker(rgb, classic_bin * 255)
        c3 = composite_on_checker(rgb, snapped_u8)
        heat_rim = cv2.applyColorMap(np.clip(prob_rim * 255.0, 0, 255).astype(np.uint8), cv2.COLORMAP_TURBO)
        c4 = cv2.cvtColor(heat_rim, cv2.COLOR_BGR2RGB)

        if is_neg:
            pk = float(prob_st.max())
            neg_peaks.append(pk)
            label_txt = f"{tag} | NEG REJECT max_prob={pk:.4f} (cutout_px={(snapped_u8 >= 128).sum()})"
            label_col = (20, 120, 40) if pk < 0.25 else (195, 30, 30)
        else:
            pred_bin = (snapped_u8 >= 128).astype(np.uint8)
            u_iou = float((pred_bin & gt).sum()) / float(max(1, (pred_bin | gt).sum()))
            c_iou = float((classic_bin & gt).sum()) / float(max(1, (classic_bin | gt).sum()))
            unet_ious.append(u_iou)
            classic_ious.append(c_iou)
            label_txt = f"{tag} | Classic IoU={c_iou:.3f} -> UNet-v3+GF IoU={u_iou:.3f} | rim_max={float(prob_rim.max()):.2f}"
            label_col = (20, 20, 24)

        y_top = header_h + r_idx * (tile_sz + 24 + pad)
        cv2.putText(canvas, label_txt, (pad + 2, y_top + 16), cv2.FONT_HERSHEY_SIMPLEX, 0.46, label_col, 1, cv2.LINE_AA)
        for ci, img_tile in enumerate((c1, c2, c3, c4)):
            x_left = pad + ci * (tile_sz + pad)
            resized = cv2.resize(img_tile, (tile_sz, tile_sz), interpolation=cv2.INTER_AREA)
            canvas[y_top + 22:y_top + 22 + tile_sz, x_left:x_left + tile_sz] = resized
            cv2.rectangle(canvas, (x_left, y_top + 22), (x_left + tile_sz - 1, y_top + 22 + tile_sz - 1), (180, 182, 190), 1)

    cv2.imwrite(str(out_png), cv2.cvtColor(canvas, cv2.COLOR_RGB2BGR))
    print(
        f"[OK] Saved {n_rows}-row v3 inspection gallery {out_png} ({out_png.stat().st_size:,} B) | "
        f"pos Classic={np.mean(classic_ious):.4f} -> UNet-v3+GF={np.mean(unet_ious):.4f} | "
        f"neg gallery mean_max_prob={np.mean(neg_peaks):.4f}",
        flush=True,
    )
    return {
        "gallery_classic_miou": round(float(np.mean(classic_ious)), 4),
        "gallery_unet_gf_miou": round(float(np.mean(unet_ious)), 4),
        "gallery_neg_mean_max_prob": round(float(np.mean(neg_peaks)), 4),
        "gallery_rows": n_rows,
    }


# ------------------------------------------------------------------------------
# 10. Comprehensive Self-Test & Preflight Verification (Zero GPU / Zero Network)
# ------------------------------------------------------------------------------

def verify_arch3_export_reload_and_loss(spec: Arch3Spec, device: torch.device, tag: str) -> Dict[str, Any]:
    """Build model, verify forward+dual-view-loss+backward, export .mabm, disk-reload 0-LSB reference forward."""
    exp_w, exp_b, exp_bytes = spec.param_counts()
    S = spec.input_size
    m = BubbleMicroUNetV3(spec).to(device)
    x = torch.randn(2, 4, S, S, device=device)
    xb = torch.randn(1, 4, S, S, device=device)
    logits, aux = m(x, return_aux=True)
    logits_b, aux_b = m(xb, return_aux=True)
    assert logits.shape == (2, spec.out_channels, S, S), f"{tag}: bad logits shape {logits.shape}"
    assert aux.shape == (2, 1, S, S), f"{tag}: bad aux shape {aux.shape}"
    tgt = (torch.rand(2, 1, S, S, device=device) > 0.5).float()
    rim = (torch.rand(2, 1, S, S, device=device) > 0.85).float()
    rim_v = torch.tensor([1.0, 1.0], device=device)
    bar = (torch.rand(2, 1, S, S, device=device) > 0.90).float()
    neg = torch.tensor([0.0, 1.0], device=device)
    pair_idx = torch.tensor([0], dtype=torch.long, device=device)
    loss = bubble_v3_dual_view_loss(logits, aux, logits_b, aux_b, pair_idx, tgt, rim, rim_v, bar, neg)
    assert torch.isfinite(loss), f"{tag}: non-finite loss"
    loss.backward()

    TMP_DIR.mkdir(parents=True, exist_ok=True)
    tmp_m = TMP_DIR / f"_selftest_{tag}.mabm"
    tmp_g = TMP_DIR / f"_selftest_{tag}.json"
    info = export_mabm_v3_and_golden(m, tmp_m, tmp_g)
    assert tmp_m.stat().st_size == exp_bytes, f"{tag}: file bytes {tmp_m.stat().st_size} != {exp_bytes}"
    golden = json.loads(tmp_g.read_text(encoding="utf-8"))
    assert golden["arch"] == 3 and golden["inputSize"] == S and golden["headerSpec"] == spec.to_header_dict()
    assert golden["fixture"]["kind"] == "analytic_oval_strokes_v3"
    assert info["fp16_max_abs_drift"] < 0.015, f"{tag}: ch0 FP16 drift too large: {info}"
    assert info["fp16_rim_max_abs_drift"] < 0.015, f"{tag}: ch1 FP16 drift too large: {info}"

    # Verify disk-reload reference forward 0-LSB exact parity against golden JSON grids
    analytic_inp, _ = build_analytic_golden_input_v3(S)
    ref1 = run_mabm_v3_disk_reference_forward(tmp_m, analytic_inp)
    assert ref1.shape == (spec.out_channels, S, S)
    step16 = S // 16
    off16 = step16 // 2
    reloaded_g16 = np.floor(ref1[0, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
    assert reloaded_g16 == golden["fixture"]["expectedGrid16x16U8"], f"{tag}: ch0 0-LSB grid mismatch on reload"
    if spec.out_channels >= 2:
        reloaded_r16 = np.floor(ref1[1, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
        assert reloaded_r16 == golden["fixture"]["expectedRimGrid16x16U8"], f"{tag}: ch1 0-LSB grid mismatch on reload"

    tmp_m.unlink(missing_ok=True)
    tmp_g.unlink(missing_ok=True)
    return info


def verify_ch4_v3_8conn_and_r8a_for_size(S: int) -> None:
    """
    Verifies Channel-4 v3 at resolution S in {256, 320}:
      1. 45-deg 1px & 2px antialiased black line between touching bubbles -> 0 px cavHint leakage.
      2. 45-deg 3-4px narrow diagonal open white neck -> 8-conn cavHint traverses both chambers!
      3. R8-a enclosed box kanji ('回' / '口') inside bubble -> escapes to outer parent bubble cavity!
      4. Neighbor independent small bubble outside primary bubble -> NEVER triggers false R8-a escape!
    """
    s_ratio = float(S) / 256.0
    # 1. 45-deg 1px and 2px antialiased black wall -> 0 px leak
    for wall_t in (1, 2):
        diag_rgb = np.full((S, S, 3), 230, dtype=np.uint8)
        b1_m = np.zeros((S, S), dtype=np.uint8)
        b2_m = np.zeros((S, S), dtype=np.uint8)
        c1 = (round_half_up(158.0 * s_ratio), round_half_up(98.0 * s_ratio))
        c2 = (round_half_up(98.0 * s_ratio), round_half_up(158.0 * s_ratio))
        rad = round_half_up(52.0 * s_ratio)
        cv2.ellipse(b1_m, c1, (rad, rad), 0, 0, 360, 1, -1)
        cv2.ellipse(b2_m, c2, (rad, rad), 0, 0, 360, 1, -1)
        diag_rgb[b2_m > 0] = (255, 255, 255)
        cv2.ellipse(diag_rgb, c2, (rad, rad), 0, 0, 360, (10, 10, 10), wall_t, cv2.LINE_AA)
        diag_rgb[b1_m > 0] = (255, 255, 255)
        cv2.ellipse(diag_rgb, c1, (rad, rad), 0, 0, 360, (10, 10, 10), wall_t, cv2.LINE_AA)
        _ch4, valid_c, cav_h, _cex, _cey, _esc = compute_hybrid_cavity_tap_map(
            diag_rgb, float(c1[0]), float(c1[1]), return_debug=True
        )
        assert valid_c is True, f"S={S} wall={wall_t}: primary cavity should be valid"
        b2_inner = cv2.erode(b2_m & (1 - b1_m), get_ellipse_kernel(9, s_ratio))
        leak_px = int((cav_h & b2_inner).sum())
        assert leak_px == 0, f"S={S} wall={wall_t}: cavHint leaked {leak_px} px across 45-deg black wall!"

    # 2. 45-deg 3px narrow diagonal white neck -> 8-conn connects both chambers!
    neck_rgb = np.full((S, S, 3), 20, dtype=np.uint8)
    n1 = (round_half_up(84.0 * s_ratio), round_half_up(84.0 * s_ratio))
    n2 = (round_half_up(172.0 * s_ratio), round_half_up(172.0 * s_ratio))
    nr = round_half_up(36.0 * s_ratio)
    neck_body = np.zeros((S, S), dtype=np.uint8)
    cv2.ellipse(neck_body, n1, (nr, nr), 0, 0, 360, 1, -1)
    cv2.ellipse(neck_body, n2, (nr, nr), 0, 0, 360, 1, -1)
    # 3px-wide 45-deg white bridge (1px pre-erosion leaves a 1px diagonal backbone -> connected ONLY by 8-conn!)
    for t_k in range(n1[0], n2[0] + 1):
        for dy in (-1, 0, 1):
            for dx in (-1, 0, 1):
                if abs(dx) + abs(dy) <= 1:
                    neck_body[t_k + dy, t_k + dx] = 1
    neck_rgb[neck_body > 0] = (255, 255, 255)
    _ch4_n, valid_n, cav_n, _nx, _ny, _nesc = compute_hybrid_cavity_tap_map(
        neck_rgb, float(n1[0]), float(n1[1]), return_debug=True
    )
    assert valid_n is True, f"S={S}: 45-deg narrow neck cavity should be valid"
    assert cav_n[n2[1], n2[0]] > 0, f"S={S}: 8-conn failed to traverse 3px 45-deg narrow white neck!"

    # 3. R8-a enclosed square kanji ('口'/'回') escape inside a white bubble
    enc_rgb = np.full((S, S, 3), 25, dtype=np.uint8)
    bc = (S // 2, S // 2)
    brx, bry = round_half_up(68.0 * s_ratio), round_half_up(82.0 * s_ratio)
    cv2.ellipse(enc_rgb, bc, (brx, bry), 0, 0, 360, (255, 255, 255), -1)
    cv2.ellipse(enc_rgb, bc, (brx, bry), 0, 0, 360, (10, 10, 10), 2)
    # Draw closed square kanji box '口' centered at bc: 18x18 white cavity enclosed by 2px black stroke
    half_k = round_half_up(10.0 * s_ratio)
    cv2.rectangle(enc_rgb, (bc[0] - half_k, bc[1] - half_k), (bc[0] + half_k, bc[1] + half_k), (10, 10, 10), 2)
    _ch4_e, valid_e, cav_e, _ex, _ey, escaped = compute_hybrid_cavity_tap_map(
        enc_rgb, float(bc[0]), float(bc[1]), return_debug=True
    )
    assert valid_e is True and escaped is True, f"S={S}: R8-a failed to escape enclosed kanji box!"
    # Verify cav_e covers the outer parent bubble well outside the kanji box
    outer_probe_y = bc[1] - round_half_up(46.0 * s_ratio)
    assert cav_e[outer_probe_y, bc[0]] > 0, f"S={S}: R8-a escaped cavity did not cover parent bubble!"

    # 4. Independent small bubble diagonally adjacent to a larger bubble (only 2 sides exceed: pMaxX>maxX & pMaxY>maxY < 3) -> NO false escape!
    side_rgb = np.full((S, S, 3), 20, dtype=np.uint8)
    small_c = (round_half_up(76.0 * s_ratio), round_half_up(76.0 * s_ratio))
    small_r = round_half_up(14.0 * s_ratio)
    big_c = (round_half_up(142.0 * s_ratio), round_half_up(142.0 * s_ratio))
    big_rx, big_ry = round_half_up(68.0 * s_ratio), round_half_up(68.0 * s_ratio)
    cv2.ellipse(side_rgb, big_c, (big_rx, big_ry), 0, 0, 360, (255, 255, 255), -1)
    cv2.ellipse(side_rgb, small_c, (small_r, small_r), 0, 0, 360, (255, 255, 255), -1)
    cv2.ellipse(side_rgb, small_c, (small_r, small_r), 0, 0, 360, (10, 10, 10), 2)
    _ch4_s, valid_s, cav_s, _sx, _sy, esc_side = compute_hybrid_cavity_tap_map(
        side_rgb, float(small_c[0]), float(small_c[1]), return_debug=True
    )
    assert valid_s is True and esc_side is False, f"S={S}: adjacent neighbor bubble falsely triggered R8-a escape!"
    assert cav_s[big_c[1], big_c[0]] == 0, f"S={S}: cavHint leaked into adjacent non-surrounding big bubble!"

    # 5. Surgery A: Broken-outline small bubble leaking into [14..S-15] panel corridor -> panel-wide leak circuit breaker trips!
    leak_rgb = np.full((S, S, 3), 12, dtype=np.uint8)
    m = 14
    leak_rgb[m : S - m, m : S - m] = (252, 252, 252)
    # Place large dark character torso + side furniture silhouettes inside corridor so
    # cavFillRatio < 0.52 across all S in {256, 320, 384} (reproducing manga frames 00:34 / 00:38).
    cv2.rectangle(
        leak_rgb,
        (round_half_up(36.0 * s_ratio), round_half_up(100.0 * s_ratio)),
        (round_half_up(220.0 * s_ratio), round_half_up(232.0 * s_ratio)),
        (16, 16, 16),
        -1,
    )
    cv2.ellipse(
        leak_rgb,
        (round_half_up(46.0 * s_ratio), round_half_up(64.0 * s_ratio)),
        (round_half_up(26.0 * s_ratio), round_half_up(34.0 * s_ratio)),
        0,
        0,
        360,
        (10, 10, 10),
        -1,
    )
    cv2.ellipse(
        leak_rgb,
        (round_half_up(210.0 * s_ratio), round_half_up(64.0 * s_ratio)),
        (round_half_up(26.0 * s_ratio), round_half_up(34.0 * s_ratio)),
        0,
        0,
        360,
        (10, 10, 10),
        -1,
    )
    # Small middle bubble with a 5px-scaled breach on bottom-left opening into corridor
    mb_c = (S // 2, round_half_up(56.0 * s_ratio))
    mb_rx, mb_ry = round_half_up(34.0 * s_ratio), round_half_up(24.0 * s_ratio)
    cv2.ellipse(leak_rgb, mb_c, (mb_rx, mb_ry), 0, 0, 360, (10, 10, 10), 3)
    cv2.ellipse(leak_rgb, mb_c, (max(2, mb_rx - 3), max(2, mb_ry - 3)), 0, 0, 360, (252, 252, 252), -1)
    gap_half = max(3, round_half_up(4.0 * s_ratio))
    cv2.rectangle(
        leak_rgb,
        (mb_c[0] - mb_rx // 2 - gap_half, mb_c[1] + mb_ry - gap_half - 4),
        (mb_c[0] - mb_rx // 2 + gap_half, mb_c[1] + mb_ry + gap_half + 4),
        (252, 252, 252),
        -1,
    )
    _ch4_lk, valid_lk, cav_lk, _lkx, _lky, _esc_lk = compute_hybrid_cavity_tap_map(
        leak_rgb, float(mb_c[0]), float(mb_c[1]), return_debug=True
    )
    assert valid_lk is False, f"S={S}: Surgery A failed to trip panelWideLeak circuit breaker!"
    assert int(cav_lk[S - m - 8, S - m - 8]) == 0, f"S={S}: cavHint leaked into distant panel corridor!"


def verify_ms92_dual_branch_gt_unit(S: int) -> None:
    """Unit-tests both branches of build_ms92_dual_branch_gt: black-bg uniflash & white-bg spiky burst + char hair."""
    s_ratio = float(S) / 256.0
    # Branch A: Black-bg surrounding with thin radiating bright spikes
    blk_gray = np.full((S, S), 14, dtype=np.uint8)
    inst_a = np.zeros((S, S), dtype=np.uint8)
    c = (S // 2, S // 2)
    rx, ry = round_half_up(46.0 * s_ratio), round_half_up(54.0 * s_ratio)
    cv2.ellipse(inst_a, c, (rx, ry), 0, 0, 360, 1, -1)
    blk_gray[inst_a > 0] = 250
    for ri in range(160):
        ang = (ri / 160.0) * 2.0 * math.pi
        p0 = (round_half_up(c[0] + math.cos(ang) * rx * 0.8), round_half_up(c[1] + math.sin(ang) * ry * 0.8))
        p1 = (round_half_up(c[0] + math.cos(ang) * rx * 1.24), round_half_up(c[1] + math.sin(ang) * ry * 1.24))
        cv2.line(blk_gray, p0, p1, 245, 1)
    gt_a, rim_a, bar_a, is_blk_a = build_ms92_dual_branch_gt(
        blk_gray, inst_a, np.zeros((S, S), dtype=np.uint8), sub_char=None, s_ratio=s_ratio
    )
    assert is_blk_a is True, f"S={S}: MS92 black-bg branch failed to trigger"
    assert int(gt_a.sum()) > int(inst_a.sum()) + 200, f"S={S}: black-bg GT did not absorb uniflash needles + cushion"
    assert int(rim_a.sum()) > 100 and int(bar_a.sum()) > 200, f"S={S}: black-bg own_rim/barrier empty"
    assert int((gt_a & bar_a).sum()) == 0, f"S={S}: black-bg GT overlaps barrier"

    # Branch B: White-bg solid thick black explosion spikes touching character black hair on left
    wht_gray = np.full((S, S), 250, dtype=np.uint8)
    inst_b = np.zeros((S, S), dtype=np.uint8)
    outer_b = np.zeros((S, S), dtype=np.uint8)
    rng_u = random.Random(12345)
    _draw_thick_spiky_burst_layer(inst_b, outer_b, S * 0.54, S * 0.5, 44.0 * s_ratio, 50.0 * s_ratio, 16, s_ratio, rng_u)
    wht_gray[outer_b > 0] = 12
    wht_gray[inst_b > 0] = 250
    # Add character hair block on the left genuinely touching the leftmost explosion spike tips
    _yb, xb = np.where(outer_b > 0)
    hair_right_x = min(S - 1, int(xb.min()) + round_half_up(6.0 * s_ratio))
    char_m = np.zeros((S, S), dtype=np.uint8)
    char_m[:, :hair_right_x] = 1
    char_m &= (1 - inst_b)
    wht_gray[char_m > 0] = 10
    gt_b, rim_b, bar_b, is_blk_b = build_ms92_dual_branch_gt(
        wht_gray, inst_b, np.zeros((S, S), dtype=np.uint8), sub_char=char_m, s_ratio=s_ratio
    )
    assert is_blk_b is False, f"S={S}: white-bg spiky burst misclassified as black-bg"
    # Own thick spikes on the right side (away from char hair) MUST be captured in own_rim!
    right_spikes = ((outer_b > 0) & (inst_b == 0) & (char_m == 0)).astype(np.uint8)
    spike_recall = float((rim_b & right_spikes).sum()) / float(max(1, right_spikes.sum()))
    assert spike_recall >= 0.70, f"S={S}: white-bg tapered spike own_rim recall too low ({spike_recall:.3f})"
    # Character hair block far left MUST NOT be swallowed into gt_b, and its contact edge MUST be in bar_b!
    deep_hair = np.zeros((S, S), dtype=np.uint8)
    deep_hair[:, :max(1, hair_right_x - round_half_up(14.0 * s_ratio))] = 1
    assert int((gt_b & deep_hair).sum()) == 0, f"S={S}: character hair leaked into white-bg GT"
    assert int(bar_b.sum()) > 20, f"S={S}: white-bg character hair barrier missing (got {int(bar_b.sum())})"


def run_preflight_architecture_selftest(spec: Arch3Spec, device: torch.device) -> None:
    """Fast preflight verification before downloading 3.3 GB datasets."""
    print(
        f"==> [PREFLIGHT] Verifying BubbleMicroUNetV3 S={spec.input_size}, ch={spec.channels}, "
        f"n_bot={spec.n_bot} d={spec.bot_dilations}, cr={spec.cr}, out_ch={spec.out_channels}...",
        flush=True,
    )
    info = verify_arch3_export_reload_and_loss(spec, device, f"preflight_{spec.input_size}")
    verify_ch4_v3_8conn_and_r8a_for_size(spec.input_size)
    verify_ms92_dual_branch_gt_unit(spec.input_size)

    # Verify Stage-3 6-gate + R5 burst parity at spec.input_size
    S = spec.input_size
    s_ratio = spec.s_ratio
    yy, xx = np.mgrid[0:S, 0:S]
    disc = (((xx - S * 0.5) ** 2 + (yy - S * 0.5) ** 2) <= (42.0 * s_ratio) ** 2).astype(np.float32) * 0.92
    assert passes_stage3_six_gates(disc, S * 0.5, S * 0.5) is True
    assert passes_stage3_six_gates(np.zeros((S, S), dtype=np.float32), S * 0.5, S * 0.5) is False

    burst_bin = np.zeros((S, S), dtype=np.uint8)
    cv2.ellipse(burst_bin, (S // 2, S // 2), (round_half_up(44.0 * s_ratio), round_half_up(52.0 * s_ratio)), 0, 0, 360, 1, -1)
    for si in range(24):
        ang = (si / 24.0) * 2.0 * math.pi
        ca, sa = math.cos(ang), math.sin(ang)
        bx_s, by_s = S * 0.5 + ca * 42.0 * s_ratio, S * 0.5 + sa * 50.0 * s_ratio
        tx_s, ty_s = S * 0.5 + ca * 66.0 * s_ratio, S * 0.5 + sa * 74.0 * s_ratio
        px_p, py_p = -sa * 2.5 * s_ratio, ca * 2.5 * s_ratio
        tri = np.array([
            [round_half_up(bx_s + px_p), round_half_up(by_s + py_p)],
            [round_half_up(bx_s - px_p), round_half_up(by_s - py_p)],
            [round_half_up(tx_s), round_half_up(ty_s)],
        ], dtype=np.int32)
        cv2.fillPoly(burst_bin, [tri], 1)
    assert passes_stage3_six_gates(burst_bin.astype(np.float32) * 0.92, S * 0.5, S * 0.5) is True, "R5 burst should pass!"

    print(
        f"    [OK] Preflight passed! bytes={info['mabm_bytes']:,} B, "
        f"drift_ch0={info['fp16_max_abs_drift']:.6f}, drift_ch1={info['fp16_rim_max_abs_drift']:.6f}, "
        f"8-conn + R8-a + MS92 dual-branch + R5 Stage-3 verified",
        flush=True,
    )


def run_local_selftest_only() -> int:
    """
    Comprehensive local CPU / zero-network / zero-HF-token selftest covering:
      - Track-A (exact 385,128 B = 186,608 W + 2,962 B), Track-B (S=320), Track-C (S=320 n_bot=4), + 1-ch check
      - Forward, dual-head dual-view loss, .mabm v2/arch3 export, disk-reload 0-LSB reference forward
      - Channel-4 v3 (8-conn narrow 45-deg neck, 0px 45-deg 1-2px wall leak, R8-a enclosed kanji escape) at 256 & 320
      - MS92 dual-branch GT (black-bg uniflash & white-bg spiky burst + character hair barrier) at 256 & 320
      - Full procedural synthesizer styles (conjoined_chain, spiky_burst, uniflash_black_bg, etc.) + race val datasets
    """
    t0 = time.time()
    torch.set_num_threads(min(4, max(1, os.cpu_count() or 1)))
    device = torch.device("cpu")
    print("==> [SELFTEST] Starting v4.4.3 BubbleMicroUNetV3 comprehensive local selftest...", flush=True)

    # 1. Verify exact Track-A formula lock: 385,128 B (186,608 W, 2,962 B)
    track_a = Arch3Spec(input_size=256, c0=24, c1=32, c2=64, c3=112, cb=160, n_bot=3, cr=32, out_channels=2)
    w_a, b_a, bytes_a = track_a.param_counts()
    assert (w_a, b_a, bytes_a) == (186608, 2962, 385128), f"Track-A contract mismatch: {(w_a, b_a, bytes_a)}"
    print(f"    [OK] Track-A exact param lock verified: W={w_a:,}, B={b_a:,}, bytes={bytes_a:,} B", flush=True)

    track_b = Arch3Spec(input_size=320, c0=24, c1=32, c2=64, c3=112, cb=160, n_bot=3, cr=32, out_channels=2)
    track_c = Arch3Spec(input_size=320, c0=24, c1=40, c2=96, c3=192, cb=256, n_bot=4, cr=32, out_channels=2)
    track_1ch = Arch3Spec(input_size=256, c0=24, c1=32, c2=64, c3=112, cb=160, n_bot=3, cr=32, out_channels=1)

    for tag, sp in (("trackA", track_a), ("trackB", track_b), ("trackC", track_c), ("track1ch", track_1ch)):
        info = verify_arch3_export_reload_and_loss(sp, device, tag)
        print(
            f"    [OK] {tag}: S={sp.input_size}, ch={sp.channels}, n_bot={sp.n_bot}, out={sp.out_channels}, "
            f"bytes={info['mabm_bytes']:,} B, ch0_drift={info['fp16_max_abs_drift']:.6f}, ch1_drift={info['fp16_rim_max_abs_drift']:.6f}",
            flush=True,
        )

    # 2. Verify Channel-4 v3 (8-conn + R8-a + anti-leak) and MS92 dual-branch GT at S=256 & S=320
    for sz in ALLOWED_INPUT_SIZES:
        verify_ch4_v3_8conn_and_r8a_for_size(sz)
        verify_ms92_dual_branch_gt_unit(sz)
        print(f"    [OK] S={sz}: Channel-4 v3 (8-conn, 0px 45-deg anti-leak, R8-a) & MS92 dual-branch GT PASS", flush=True)

    # 3. Verify MS92 open-neck merging (black-wall-safe)
    m_open = np.full((256, 256, 3), 255, dtype=np.uint8)
    m_a = np.zeros((256, 256), dtype=np.uint8)
    m_b = np.zeros((256, 256), dtype=np.uint8)
    m_c = np.zeros((256, 256), dtype=np.uint8)
    m_a[60:140, 40:110] = 1
    m_b[60:140, 111:180] = 1
    m_c[60:140, 182:240] = 1
    m_open[:, 180:182] = (10, 10, 10)

    def _to_poly_seg(mask_bin: np.ndarray) -> List[List[float]]:
        cnts, _ = cv2.findContours(mask_bin, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_SIMPLE)
        return [cnts[0].reshape(-1).astype(float).tolist()]

    fake_balloons = [
        {"bbox": [40.0, 60.0, 70.0, 80.0], "segmentation": _to_poly_seg(m_a)},
        {"bbox": [111.0, 60.0, 69.0, 80.0], "segmentation": _to_poly_seg(m_b)},
        {"bbox": [182.0, 60.0, 58.0, 80.0], "segmentation": _to_poly_seg(m_c)},
    ]
    fake_item = {"balloon_idx": 0, "page_balloons": fake_balloons, "page_texts": [], "page_chars": [], "text_segs": [], "other_balloon_segs": [], "char_segs": []}
    _merged_m, merged_ids, _rt, _ro, _rc = merge_ms92_open_neck_siblings(m_open, m_a, fake_item, 256, 256)
    assert merged_ids == {0, 1} and len(_ro) == 1, f"MS92 merge test failed: {merged_ids}, {len(_ro)}"

    # 4. Verify all procedural styles, enclosed kanji tap masks, and race validation loaders
    sc_fonts, tc_fonts = discover_local_system_cjk_fonts()
    rng = random.Random(SEED + 443)
    for sz in ALLOWED_INPUT_SIZES:
        for st in (
            "conjoined_chain",
            "spiky_burst",
            "uniflash_black_bg",
            "short_round_exclamation",
            "rect_narration",
            "touching_pair",
            "wedge_corner",
            "thin_tail",
            "open_cloud",
        ):
            rgb_s, gt_s, rim_s, txt_s, bar_s, enc_s = synthesize_procedural_extreme_sample(
                sc_fonts, tc_fonts, rng, sz, force_style=st, force_enclosed_text=True, return_enclosed_mask=True
            )
            assert rgb_s.shape == (sz, sz, 3) and gt_s.shape == (sz, sz) and rim_s.shape == (sz, sz)
            assert int(gt_s.sum()) > 1000, f"S={sz} style={st}: gt too small ({int(gt_s.sum())})"
            if st in ("spiky_burst", "uniflash_black_bg"):
                assert int(rim_s.sum()) > 100, f"S={sz} style={st}: own_rim too small ({int(rim_s.sum())})"
            if st == "uniflash_black_bg":
                assert int(bar_s.sum()) > 100, f"S={sz} style={st}: black-bg barrier too small ({int(bar_s.sum())})"
            assert int((gt_s & bar_s).sum()) == 0, f"S={sz} style={st}: gt overlaps barrier"
            assert int((rim_s & (1 - gt_s)).sum()) == 0, f"S={sz} style={st}: own_rim outside gt"
            if sc_fonts and st not in ("short_round_exclamation",):
                assert int(enc_s.sum()) > 0, f"S={sz} style={st}: forced enclosed kanji mask empty with local CJK fonts"

    # 5. Smoke-test race specialized eval loaders & OOD loader on CPU
    m_small = BubbleMicroUNetV3(track_a).to(device).eval()
    exp_loader = DataLoader(ExplosionRimValDataset(sc_fonts, tc_fonts, n_samples=4, out_size=256), batch_size=4)
    uni_loader = DataLoader(BlackBgUniflashValDataset(sc_fonts, tc_fonts, n_samples=4, out_size=256), batch_size=4)
    t45_loader = DataLoader(Touch45DegLeakValDataset(sc_fonts, tc_fonts, n_samples=4, out_size=256), batch_size=4)
    ood_loader = DataLoader(
        MangaBubbleV2Dataset([], [], sc_fonts, tc_fonts, is_train=False, epoch_length=4, only_ood_neg=True, return_tap_xy=True, out_size=256),
        batch_size=4,
    )
    e_rec, e_leak, e_st_rec = evaluate_explosion_rim_loader(m_small, exp_loader, device)
    u_iou = evaluate_black_bg_uniflash_loader(m_small, uni_loader, device)
    l45 = evaluate_45deg_touching_leak_loader(m_small, t45_loader, device)
    ood_max, ood_fp05, ood_s3 = evaluate_neg_ood_loader(m_small, ood_loader, device)
    rc_score = compute_race_composite_score(0.95, e_rec, u_iou, 0.92)
    assert 0.0 <= e_rec <= 1.0 and 0.0 <= e_leak <= 1.0 and 0.0 <= e_st_rec <= 1.0
    assert 0.0 <= u_iou <= 1.0 and l45 >= 0.0 and 0.0 <= rc_score <= 1.0
    assert 0.0 <= ood_max <= 1.0 and 0.0 <= ood_fp05 <= 1.0 and 0.0 <= ood_s3 <= 1.0

    print(
        f"[OK] Local v4.4.3 selftest ALL PASSED in {time.time() - t0:.2f}s! "
        f"(Track-A 385,128 B, Track-B/C S=320 n_bot=3|4, 8-conn + R8-a + MS92 dual-branch + all 9 synth styles + 4 race eval loaders)",
        flush=True,
    )
    return 0


# ------------------------------------------------------------------------------
# 11. CLI Parser & Main Training Orchestrator (Clean From-Scratch 36 Epochs)
# ------------------------------------------------------------------------------

def seed_worker(worker_id: int) -> None:
    cv2.setNumThreads(1)
    wseed = (torch.initial_seed() + worker_id * 9973) % (2**32)
    random.seed(wseed)
    np.random.seed(wseed)


def resolve_batch_size(device: torch.device, spec: Arch3Spec) -> int:
    env_bs = os.environ.get("MA_BATCH_SIZE", "").strip()
    if env_bs:
        return int(env_bs)
    if device.type == "cuda":
        vram_gb = torch.cuda.get_device_properties(0).total_memory / (1024 ** 3)
        is_large_ch = (spec.cb >= 224 or spec.n_bot >= 4)
        is_hi_res = (spec.input_size >= 320)
        if vram_gb >= 35.0:
            if is_hi_res:
                return 48 if is_large_ch else 64
            return 64 if is_large_ch else 96
        if vram_gb >= 20.0:
            if is_hi_res:
                return 32 if is_large_ch else 40
            return 48 if is_large_ch else 64
        if is_hi_res:
            return 16 if is_large_ch else 24
        return 24 if is_large_ch else 32
    return 16


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="MangaAlpha v4.4.3 BubbleMicroUNetV3 (arch3) Trainer & Bit-Exact .mabm Exporter"
    )
    parser.add_argument(
        "--input-size",
        type=int,
        choices=list(ALLOWED_INPUT_SIZES),
        default=int(os.environ.get("MA_INPUT_SIZE", str(DEFAULT_INPUT_SIZE))),
        help="Model square input resolution S in {256, 320} (default: 256)",
    )
    parser.add_argument(
        "--channels",
        type=str,
        default=os.environ.get("MA_CHANNELS", ",".join(str(v) for v in DEFAULT_CHANNELS)),
        help="5 comma-separated even channels c0,c1,c2,c3,cb (default: 24,32,64,112,160)",
    )
    parser.add_argument(
        "--n-bot",
        type=int,
        choices=list(ALLOWED_N_BOT),
        default=int(os.environ.get("MA_N_BOT", str(DEFAULT_N_BOT))),
        help="Bottleneck DSResBlock count in {3, 4}: 3->d=(2,4,6), 4->d=(1,2,4,6) (default: 3)",
    )
    parser.add_argument(
        "--refine-ch",
        type=int,
        default=int(os.environ.get("MA_REFINE_CH", str(DEFAULT_REFINE_CH))),
        help="Full-resolution refine channel width cr (default: 32)",
    )
    parser.add_argument(
        "--out-channels",
        type=int,
        choices=list(ALLOWED_OUT_CHANNELS),
        default=int(os.environ.get("MA_OUT_CHANNELS", str(DEFAULT_OUT_CHANNELS))),
        help="Output head channels in {1, 2} (2 = [sticker, own_rim], default: 2)",
    )
    parser.add_argument(
        "--epochs",
        type=int,
        default=int(os.environ.get("MA_EPOCHS", str(DEFAULT_EPOCHS))),
        help="Total from-scratch training epochs (default: 36)",
    )
    parser.add_argument(
        "--out-dir",
        type=str,
        default=os.environ.get("MA_OUT_DIR", ""),
        help="Output artifact directory (default: /content/bubble_train_out on Colab)",
    )
    parser.add_argument(
        "--selftest",
        "--selftest-only",
        dest="selftest",
        action="store_true",
        help="Run zero-GPU / zero-HF-token comprehensive local self-test and exit",
    )
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    global WORK_DIR
    args = build_arg_parser().parse_args(argv)
    if args.selftest:
        return run_local_selftest_only()

    # Enforce v4.4.3 clean from-scratch training rule: NEVER warm-start from legacy .mabm!
    if os.environ.get("MA_INIT_MABM", "").strip() or os.environ.get("MA_INIT_PT", "").strip():
        raise RuntimeError("v4.4.3 BubbleMicroUNetV3 forbids warm-starting from legacy .mabm/.pt checkpoints; train clean from scratch.")

    c0, c1, c2, c3, cb = parse_channels_csv(args.channels)
    spec = Arch3Spec(
        input_size=int(args.input_size),
        c0=c0,
        c1=c1,
        c2=c2,
        c3=c3,
        cb=cb,
        n_bot=int(args.n_bot),
        cr=int(args.refine_ch),
        out_channels=int(args.out_channels),
    )
    epochs = int(args.epochs)
    if epochs < 1:
        raise ValueError(f"--epochs must be >= 1, got {epochs}")
    if args.out_dir:
        WORK_DIR = Path(args.out_dir)
    WORK_DIR.mkdir(parents=True, exist_ok=True)
    TMP_DIR.mkdir(parents=True, exist_ok=True)

    exp_w, exp_b, exp_bytes = spec.param_counts()
    t_all = time.time()
    n_gpu = torch.cuda.device_count()
    device = torch.device("cuda" if n_gpu > 0 else "cpu")
    batch_size = resolve_batch_size(device, spec)
    print(
        f"==> [INIT] BubbleMicroUNetV3 (v{MABM_VERSION}/arch{MABM_ARCH_ID}) Trainer | PyTorch {torch.__version__}, "
        f"GPUs={n_gpu}, device={device}, batch={batch_size}, S={spec.input_size}, ch={spec.channels}, "
        f"n_bot={spec.n_bot} d={spec.bot_dilations}, cr={spec.cr}, out_ch={spec.out_channels}, "
        f"expected_mabm={exp_bytes:,} B ({exp_w:,} W / {exp_b:,} B), out_dir={WORK_DIR}",
        flush=True,
    )
    for gi in range(n_gpu):
        props = torch.cuda.get_device_properties(gi)
        print(f"    GPU[{gi}]: {props.name} ({props.total_memory / (1024**3):.1f} GiB VRAM)", flush=True)

    # Fast preflight check BEFORE downloading 3.3 GB datasets
    run_preflight_architecture_selftest(spec, device)

    hf_token = load_hf_token()
    sc_fonts, tc_fonts = prepare_verified_chinese_fonts()
    train_samples, val_samples, train_pages, val_pages, data_stats = prepare_manga109_and_ms92(hf_token)

    S = spec.input_size
    train_ds = MangaBubbleV2Dataset(
        train_samples, train_pages, sc_fonts, tc_fonts,
        is_train=True, epoch_length=SAMPLES_PER_EPOCH, neg_ratio=NEG_SAMPLE_RATIO,
        dual_tap_pair_ratio=DUAL_TAP_PAIR_RATIO, out_size=S,
    )
    val_jp_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(800, len(val_samples)), force_zh_prob=0.0, force_hard_prob=0.0, neg_ratio=0.0, out_size=S,
    )
    val_zh_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(800, len(val_samples)), force_zh_prob=1.0, force_hard_prob=0.35, neg_ratio=0.0, out_size=S,
    )
    val_hard_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(600, len(val_samples)), force_zh_prob=0.5, force_hard_prob=0.90, neg_ratio=0.0, out_size=S,
    )
    val_neg_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(500, max(200, len(val_pages) * 2)), only_neg=True, out_size=S,
    )
    val_neg_ood_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=300, only_neg=True, only_ood_neg=True, return_tap_xy=True, out_size=S,
    )
    val_tap_cons_ds = TapConsistencyValDataset(val_samples, sc_fonts, tc_fonts, n_real=100, n_synth=100, out_size=S)
    val_exp_rim_ds = ExplosionRimValDataset(sc_fonts, tc_fonts, n_samples=80, out_size=S)
    val_black_uni_ds = BlackBgUniflashValDataset(sc_fonts, tc_fonts, n_samples=80, out_size=S)
    val_touch45_ds = Touch45DegLeakValDataset(sc_fonts, tc_fonts, n_samples=60, out_size=S)

    cv2.setNumThreads(1)
    num_workers = int(os.environ.get("MA_NUM_WORKERS", str(min(10, os.cpu_count() or 4))))
    loader_kw: Dict[str, Any] = {"prefetch_factor": 4} if num_workers > 0 else {}
    train_loader = DataLoader(
        train_ds, batch_size=batch_size, shuffle=True, num_workers=num_workers,
        pin_memory=(device.type == "cuda"), drop_last=True, persistent_workers=(num_workers > 0),
        worker_init_fn=seed_worker, **loader_kw,
    )
    val_workers = min(4, num_workers)
    val_jp_loader = DataLoader(val_jp_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_zh_loader = DataLoader(val_zh_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_hard_loader = DataLoader(val_hard_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_neg_loader = DataLoader(val_neg_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_neg_ood_loader = DataLoader(val_neg_ood_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_tap_cons_loader = DataLoader(val_tap_cons_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_exp_rim_loader = DataLoader(val_exp_rim_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_black_uni_loader = DataLoader(val_black_uni_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)
    val_touch45_loader = DataLoader(val_touch45_ds, batch_size=batch_size, shuffle=False, num_workers=val_workers, pin_memory=(device.type == "cuda"), worker_init_fn=seed_worker)

    base_model = BubbleMicroUNetV3(spec).to(device)
    ema_model = copy.deepcopy(base_model).eval()
    for p in ema_model.parameters():
        p.requires_grad_(False)

    model: nn.Module = nn.DataParallel(base_model) if n_gpu > 1 else base_model
    optimizer = torch.optim.AdamW(model.parameters(), lr=LR, weight_decay=1e-4)
    total_steps = epochs * len(train_loader)
    warmup_steps = max(1, len(train_loader))

    def lr_lambda(step: int) -> float:
        if step < warmup_steps:
            return float(step + 1) / float(warmup_steps)
        prog = float(step - warmup_steps) / float(max(1, total_steps - warmup_steps))
        return 0.02 + 0.98 * 0.5 * (1.0 + math.cos(math.pi * min(1.0, prog)))

    scheduler = torch.optim.lr_scheduler.LambdaLR(optimizer, lr_lambda)
    scaler = torch.amp.GradScaler("cuda", enabled=(device.type == "cuda"))

    def run_full_validation(eval_model: nn.Module) -> Dict[str, Any]:
        jp_iou, jp_bf1, jp_empty = evaluate_pos_loader(eval_model, val_jp_loader, device)
        zh_iou, zh_bf1, zh_empty = evaluate_pos_loader(eval_model, val_zh_loader, device)
        hd_iou, hd_bf1, hd_empty = evaluate_pos_loader(eval_model, val_hard_loader, device)
        neg_mean_max, neg_fp05 = evaluate_neg_loader(eval_model, val_neg_loader, device)
        neg_ood_max, neg_ood_fp05, neg_ood_s3_fp = evaluate_neg_ood_loader(eval_model, val_neg_ood_loader, device)
        tap_cons_iou, tap_cons_gt_iou = evaluate_tap_consistency_loader(eval_model, val_tap_cons_loader, device)
        exp_rim_rec, exp_hair_leak, exp_st_rim_rec = evaluate_explosion_rim_loader(eval_model, val_exp_rim_loader, device)
        blk_uni_iou = evaluate_black_bg_uniflash_loader(eval_model, val_black_uni_loader, device)
        leak_45deg_px = evaluate_45deg_touching_leak_loader(eval_model, val_touch45_loader, device)

        pos_miou = 0.45 * jp_iou + 0.40 * zh_iou + 0.15 * hd_iou
        pos_bf1 = 0.45 * jp_bf1 + 0.40 * zh_bf1 + 0.15 * hd_bf1
        race_comp = compute_race_composite_score(pos_miou, exp_rim_rec, blk_uni_iou, tap_cons_iou)
        weighted = (
            0.65 * race_comp
            + 0.12 * pos_bf1
            + 0.08 * (1.0 - min(1.0, neg_mean_max))
            + 0.08 * (1.0 - min(1.0, 0.5 * neg_ood_max + 0.5 * neg_ood_s3_fp))
            + 0.07 * (1.0 - min(1.0, exp_hair_leak))
        )
        return {
            "val_jp_miou": round(jp_iou, 4),
            "val_jp_bf1": round(jp_bf1, 4),
            "val_jp_empty_rate": round(jp_empty, 4),
            "val_zh_miou": round(zh_iou, 4),
            "val_zh_bf1": round(zh_bf1, 4),
            "val_zh_empty_rate": round(zh_empty, 4),
            "val_hard_miou": round(hd_iou, 4),
            "val_hard_bf1": round(hd_bf1, 4),
            "val_hard_empty_rate": round(hd_empty, 4),
            "val_pos_miou": round(pos_miou, 4),
            "val_pos_bf1": round(pos_bf1, 4),
            "val_tap_consistency_iou": round(tap_cons_iou, 4),
            "val_tap_consistency_gt_iou": round(tap_cons_gt_iou, 4),
            "val_neg_mean_max_prob": round(neg_mean_max, 4),
            "val_neg_fp_rate_05": round(neg_fp05, 4),
            "val_neg_ood_mean_max_prob": round(neg_ood_max, 4),
            "val_neg_ood_fp_rate_05": round(neg_ood_fp05, 4),
            "val_neg_ood_stage3_fp_rate": round(neg_ood_s3_fp, 4),
            "val_explosion_rim_recall": round(exp_rim_rec, 4),
            "val_explosion_sticker_rim_recall": round(exp_st_rim_rec, 4),
            "val_explosion_touching_hair_leak": round(exp_hair_leak, 4),
            "val_black_bg_uniflash_iou": round(blk_uni_iou, 4),
            "val_45deg_touching_1to2px_leak": round(leak_45deg_px, 4),
            "race_composite_score": round(race_comp, 4),
            "weighted_score": round(weighted, 4),
        }

    best_score = -1.0
    best_state: Optional[dict] = None
    best_metrics_rec: Dict[str, Any] = {}
    history: List[dict] = []
    global_step = 0

    print(
        f"==> [TRAIN] Starting v4.4.3 clean from-scratch {epochs} epochs x {SAMPLES_PER_EPOCH:,} samples "
        f"(batch={batch_size}, lr={LR}, neg={NEG_SAMPLE_RATIO:.0%}, dual_tap={DUAL_TAP_PAIR_RATIO:.0%}, "
        f"proc={PROCEDURAL_RATIO_OF_POS:.0%}, S={S}, out_ch={spec.out_channels})...",
        flush=True,
    )
    for epoch in range(1, epochs + 1):
        t_ep = time.time()
        model.train()
        running_loss = 0.0
        steps = 0
        neg_peak_w = 0.085 * min(1.0, max(0.18, (epoch - 1) / 4.0))
        for inp_a, inp_b, has_pair, tgt, own_rim, rim_v, bar, neg_flag in train_loader:
            inp_a = inp_a.to(device, non_blocking=True)
            tgt = tgt.to(device, non_blocking=True)
            own_rim = own_rim.to(device, non_blocking=True)
            rim_v = rim_v.to(device, non_blocking=True)
            bar = bar.to(device, non_blocking=True)
            neg_flag = neg_flag.to(device, non_blocking=True)
            pair_idx = torch.nonzero(has_pair > 0.5, as_tuple=False).squeeze(1)
            inp_b_pair = inp_b[pair_idx].to(device, non_blocking=True) if pair_idx.numel() > 0 else None
            pair_idx_dev = pair_idx.to(device, non_blocking=True)

            optimizer.zero_grad(set_to_none=True)
            with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
                logits_a, aux_a = model(inp_a, return_aux=True)
                if inp_b_pair is not None:
                    logits_b, aux_b = model(inp_b_pair, return_aux=True)
                else:
                    logits_b, aux_b = None, None
                loss = bubble_v3_dual_view_loss(
                    logits_a, aux_a, logits_b, aux_b, pair_idx_dev,
                    tgt, own_rim, rim_v, bar, neg_flag, neg_peak_weight=neg_peak_w,
                )
            scaler.scale(loss).backward()
            scaler.unscale_(optimizer)
            torch.nn.utils.clip_grad_norm_(model.parameters(), 2.0)
            scaler.step(optimizer)
            scaler.update()
            scheduler.step()

            global_step += 1
            decay = min(0.995, (1.0 + global_step) / (10.0 + global_step))
            with torch.no_grad():
                for ema_p, cur_p in zip(ema_model.parameters(), base_model.parameters()):
                    ema_p.mul_(decay).add_(cur_p, alpha=1.0 - decay)
                for ema_b, cur_b in zip(ema_model.buffers(), base_model.buffers()):
                    if ema_b.is_floating_point():
                        ema_b.mul_(decay).add_(cur_b, alpha=1.0 - decay)
                    else:
                        ema_b.copy_(cur_b)

            running_loss += float(loss.item())
            steps += 1

        avg_loss = running_loss / max(1, steps)
        ep_sec = time.time() - t_ep

        if epoch % 2 == 0 or epoch == epochs or epoch == 1:
            vm = run_full_validation(ema_model)
            rec = {
                "epoch": epoch,
                "train_loss": round(avg_loss, 5),
                "lr": round(optimizer.param_groups[0]["lr"], 6),
                **vm,
                "epoch_sec": round(ep_sec, 1),
            }
            history.append(rec)
            print(
                f"  Epoch {epoch:02d}/{epochs} ({ep_sec:.1f}s) loss={avg_loss:.4f} | "
                f"pos_mIoU={vm['val_pos_miou']:.4f} (JP={vm['val_jp_miou']:.4f}/e={vm['val_jp_empty_rate']:.3f} "
                f"ZH={vm['val_zh_miou']:.4f}/e={vm['val_zh_empty_rate']:.3f} Hard={vm['val_hard_miou']:.4f}) "
                f"expRim={vm['val_explosion_rim_recall']:.4f} hairLeak={vm['val_explosion_touching_hair_leak']:.4f} "
                f"blkUni={vm['val_black_bg_uniflash_iou']:.4f} leak45={vm['val_45deg_touching_1to2px_leak']:.2f}px "
                f"tapCons={vm['val_tap_consistency_iou']:.4f} negMax={vm['val_neg_mean_max_prob']:.4f} "
                f"oodS3={vm['val_neg_ood_stage3_fp_rate']:.4f} Race={vm['race_composite_score']:.4f} W={vm['weighted_score']:.4f}",
                flush=True,
            )
            if vm["weighted_score"] > best_score:
                best_score = float(vm["weighted_score"])
                best_metrics_rec = dict(rec)
                best_state = copy.deepcopy(ema_model.state_dict())
                torch.save(best_state, WORK_DIR / "best_ema_v2.pt")
        else:
            print(f"  Epoch {epoch:02d}/{epochs} ({ep_sec:.1f}s) loss={avg_loss:.4f}", flush=True)

    assert best_state is not None
    ema_model.load_state_dict(best_state)
    print("==> [BN-RECAL] Recalibrating exact EMA BatchNorm stats over 40 train batches...", flush=True)
    recalibrate_bn_stats(ema_model, train_loader, device, max_batches=40)
    rvm = run_full_validation(ema_model)
    print(
        f"    [BN-RECAL] pos_mIoU={rvm['val_pos_miou']:.4f} expRim={rvm['val_explosion_rim_recall']:.4f} "
        f"hairLeak={rvm['val_explosion_touching_hair_leak']:.4f} blkUni={rvm['val_black_bg_uniflash_iou']:.4f} "
        f"leak45={rvm['val_45deg_touching_1to2px_leak']:.2f}px tapCons={rvm['val_tap_consistency_iou']:.4f} "
        f"Race={rvm['race_composite_score']:.4f} W={rvm['weighted_score']:.4f} (pre-recal={best_score:.4f})",
        flush=True,
    )
    if float(rvm["weighted_score"]) >= best_score:
        best_score = float(rvm["weighted_score"])
        best_metrics_rec = {
            **best_metrics_rec,
            "bn_recalibrated": True,
            **rvm,
        }
        torch.save(ema_model.state_dict(), WORK_DIR / "best_ema_v2.pt")
    else:
        ema_model.load_state_dict(best_state)
    ema_model.eval()

    out_mabm = WORK_DIR / MABM_FILENAME
    out_golden = WORK_DIR / "manga-bubble-mask-golden.json"
    out_gallery = WORK_DIR / "val_cutout_gallery.png"
    out_metrics = WORK_DIR / "train_metrics.json"

    export_info = export_mabm_v3_and_golden(ema_model, out_mabm, out_golden)
    gallery_stats = generate_val_cutout_gallery_v3(
        out_mabm, spec, val_jp_ds, val_zh_ds, val_hard_ds, val_neg_ds, sc_fonts, tc_fonts, out_gallery
    )

    gate_check = {
        "fp16_max_abs_drift_lt_0015": bool(
            export_info.get("fp16_max_abs_drift", 1.0) < 0.015
            and export_info.get("fp16_rim_max_abs_drift", 1.0) < 0.015
        ),
        "pos_miou_ge_0942": bool(best_metrics_rec.get("val_pos_miou", 0.0) >= 0.942),
        "jp_empty_rate_le_0010": bool(best_metrics_rec.get("val_jp_empty_rate", 1.0) <= 0.010),
        "zh_empty_rate_eq_0": bool(best_metrics_rec.get("val_zh_empty_rate", 1.0) == 0.0),
        "tap_consistency_iou_ge_090": bool(best_metrics_rec.get("val_tap_consistency_iou", 0.0) >= 0.90),
        "neg_mean_max_prob_lt_0065": bool(best_metrics_rec.get("val_neg_mean_max_prob", 1.0) < 0.065),
        "neg_ood_stage3_fp_rate_le_0005": bool(best_metrics_rec.get("val_neg_ood_stage3_fp_rate", 1.0) <= 0.005),
        "explosion_rim_recall_ge_085": bool(best_metrics_rec.get("val_explosion_rim_recall", 0.0) >= 0.85),
        "black_bg_uniflash_iou_ge_088": bool(best_metrics_rec.get("val_black_bg_uniflash_iou", 0.0) >= 0.88),
        "touch45_leak_le_1px": bool(best_metrics_rec.get("val_45deg_touching_1to2px_leak", 99.0) <= 1.0),
    }

    metrics = {
        "model_version": MABM_VERSION,
        "arch_id": MABM_ARCH_ID,
        "input_size": spec.input_size,
        "header_spec": spec.to_header_dict(),
        "mabm_bytes": exp_bytes,
        "weight_count": exp_w,
        "bias_count": exp_b,
        "completed_at_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "total_elapsed_sec": round(time.time() - t_all, 1),
        "gpus": [torch.cuda.get_device_name(i) for i in range(n_gpu)],
        "init_source": "from_scratch_v3",
        "epochs": epochs,
        "samples_per_epoch": SAMPLES_PER_EPOCH,
        "batch_size": batch_size,
        "neg_sample_ratio": NEG_SAMPLE_RATIO,
        "ood_emblem_ratio_of_neg": OOD_EMBLEM_RATIO_OF_NEG,
        "verified_sc_fonts": [p.name for p in sc_fonts],
        "verified_tc_fonts": [p.name for p in tc_fonts],
        "data_stats": data_stats,
        "best_weighted_score": round(best_score, 4),
        "race_composite_score": best_metrics_rec.get("race_composite_score"),
        "val_explosion_rim_recall": best_metrics_rec.get("val_explosion_rim_recall"),
        "val_explosion_touching_hair_leak": best_metrics_rec.get("val_explosion_touching_hair_leak"),
        "val_black_bg_uniflash_iou": best_metrics_rec.get("val_black_bg_uniflash_iou"),
        "val_45deg_touching_1to2px_leak": best_metrics_rec.get("val_45deg_touching_1to2px_leak"),
        "best_epoch_metrics": best_metrics_rec,
        "gate_check": gate_check,
        "export_info": export_info,
        "gallery_stats": gallery_stats,
        "history": history,
    }
    out_metrics.write_text(json.dumps(metrics, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(
        f"==> [DONE] Total time {metrics['total_elapsed_sec']}s | race={metrics['race_composite_score']} | "
        f"best={best_metrics_rec} | gates={gate_check}",
        flush=True,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
