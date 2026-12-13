#!/usr/bin/env python3
"""
MangaAlpha v4.4.2 — BubbleMicroUNet v2.2 (Hybrid Cavity-Aware Tap Prior + Dilated Bottleneck
d=(2,4) + Dual-Tap Consistency + MS92 Open-Neck Merging) Trainer & Bit-Exact .mabm v2 Exporter.

Locked binary layout (zero size inflation: exact 221,508 B, v2/arch2):
  1. Full-resolution 256x256 `enc0` skip branch, dilated bottleneck `DSResBlock(128, d=2)` +
     `DSResBlock(128, d=4)` (expanded receptive field for multi-chamber conjoined bubbles),
     and dual full-res `DSResBlock(24)` refine (33 conv ops, 106,512 FP16 W + 2,105 FP32 B).
  2. Channel-4 Hybrid Cavity-Aware Tap Prior (`compute_hybrid_cavity_tap_map_256`):
     `luma >= 192` + 1px 4-neighbor `whiteCore` pre-erosion (seals 45-deg antialiased black borders)
     + 4-connected BFS with leak/dark-bubble guards + 5x5 dilation `cavHint` + centroid pull (0.45):
     `0.28*G(tap, sigma=14) + 0.42*G(eff, sigma=56) + 0.30*cavHint`.
  3. MS92 open white-neck sibling merging (up to 3 hops, contact>=12 & white>=0.68, black-wall-safe)
     + 22% procedural `conjoined_chain` (2-4 chambers, 55% tight 1-2px black-line neighbor)
     + 20% `short_round_exclamation` + 18% hard negatives (incl. 28% OOD geometric emblems).
  4. 55% positive dual extreme-tap consistency loss:
     `0.5*(L_a + L_b) + 0.25*SoftDice(P_a, P_b) + 0.10*L1(P_a, P_b)`.
  5. Hard exit gates: pos_mIoU >= 0.942, tap_consistency_iou >= 0.90, neg_mean_max_prob < 0.065,
     neg_ood_stage3_fp_rate <= 0.5% (with R5 spiky-burst shaved-core Stage-3 gate parity).

Academic dataset attributions (zero dataset redistribution; only trained weights are distributed):
  - Manga109-s: Aizawa-Yamasaki-Matsui Lab, The University of Tokyo (commercial 87-book subset).
  - MS92/MangaSegmentation: "Copyrighted by Minshan Xie", CVPR 2025.
"""

from __future__ import annotations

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
# 0. Runtime Paths, Locked v2 Constants & Secret Loading (NEVER print tokens!)
# ------------------------------------------------------------------------------

SEED = 42
random.seed(SEED)
np.random.seed(SEED)
torch.manual_seed(SEED)
if torch.cuda.is_available():
    torch.cuda.manual_seed_all(SEED)
torch.backends.cudnn.benchmark = True

if Path("/kaggle/working").exists():
    WORK_DIR = Path("/kaggle/working")
    TMP_DIR = Path("/tmp/mangaalpha_bubble_train_v2")
elif Path("/content").exists():
    WORK_DIR = Path("/content/bubble_train_out")
    TMP_DIR = Path("/content/tmp_ma_bubble_v2")
else:
    WORK_DIR = Path("./bubble_train_out")
    TMP_DIR = Path("/tmp/mangaalpha_bubble_train_v2")
WORK_DIR.mkdir(parents=True, exist_ok=True)
TMP_DIR.mkdir(parents=True, exist_ok=True)

# Locked BubbleMicroUNet v2 binary contract
MABM_FILENAME = "bubble_micro_unet_v2.mabm"
MABM_VERSION = 2
MABM_ARCH_ID = 2
OUT_SIZE = 256
MABM_WEIGHT_COUNT = 106512
MABM_BIAS_COUNT = 2105
MABM_FILE_BYTES = 64 + MABM_WEIGHT_COUNT * 2 + MABM_BIAS_COUNT * 4  # 221,508 exact

# v2.2 Hybrid cavity-aware tap prior constants (bit-exact across Python / C++17 / TypeScript)
TAP_SIGMA_NEAR = 14.0
TAP_SIGMA_FAR = 56.0
TAP_WEIGHT_NEAR = 0.28
TAP_WEIGHT_FAR = 0.42
TAP_WEIGHT_CAV = 0.30
CAV_PULL_ALPHA = 0.45
CAV_WHITE_LUMA_MIN = 192
BOT_DILATION_1 = 2
BOT_DILATION_2 = 4

EPOCHS = int(os.environ.get("MA_EPOCHS", "32"))
SAMPLES_PER_EPOCH = int(os.environ.get("MA_SAMPLES_PER_EPOCH", "26000"))
NEG_SAMPLE_RATIO = float(os.environ.get("MA_NEG_SAMPLE_RATIO", "0.18"))
OOD_EMBLEM_RATIO_OF_NEG = float(os.environ.get("MA_OOD_EMBLEM_RATIO_OF_NEG", "0.28"))
PROCEDURAL_RATIO_OF_POS = 0.20
DUAL_TAP_PAIR_RATIO = 0.55
ZH_SCANLATION_RATIO = 0.42
NEG_EXCLUSION_MARGIN_PX = 36
LR = float(os.environ.get("MA_LR", "2.6e-3"))

_GRID_Y_256, _GRID_X_256 = np.meshgrid(
    np.arange(OUT_SIZE, dtype=np.float32),
    np.arange(OUT_SIZE, dtype=np.float32),
    indexing="ij",
)
_KERNEL_5X5_ONES = np.ones((5, 5), dtype=np.uint8)


def compute_hybrid_cavity_tap_map_256(
    rgb_256: np.ndarray,
    tx: float,
    ty: float,
    grid_x: Optional[np.ndarray] = None,
    grid_y: Optional[np.ndarray] = None,
    invert_luma: bool = False,
    return_debug: bool = False,
) -> Any:
    """
    Bit-exact v2.2 Channel-4 Hybrid Cavity-Aware Tap Prior (matches C++17 & TS 0 LSB):
      1. Integer BT.709-like luma: (54*r + 183*g + 19*b + 128) >> 8, white = (luma >= 192).
      2. 1px 4-neighbor pre-erosion on interior [1..254] -> whiteCore (border ring preserves white[]).
      3. Seed at floor(tap + 0.5) or strictly nearest whiteCore in [-12..+12] (row-major tie-break).
      4. 4-connected BFS on whiteCore -> validCavity iff 48 <= area <= 44000 && !spansLR && !spansTB.
      5. Valid cavity: mean=(sum/area in f64 -> f32), eff=0.55*tap + 0.45*mean, cavHint=5x5 dilate.
      6. chT = 0.28*exp(-d2Tap/(2*196)) + 0.42*exp(-d2Eff/(2*3136)) + (cavHint ? 0.30 : 0.0).
    """
    gx = _GRID_X_256 if grid_x is None else grid_x
    gy = _GRID_Y_256 if grid_y is None else grid_y

    r = rgb_256[:, :, 0].astype(np.int32)
    g = rgb_256[:, :, 1].astype(np.int32)
    b = rgb_256[:, :, 2].astype(np.int32)
    if invert_luma:
        r = 255 - r
        g = 255 - g
        b = 255 - b
    luma = (54 * r + 183 * g + 19 * b + 128) >> 8
    white = (luma >= CAV_WHITE_LUMA_MIN).astype(np.uint8)

    white_core = white.copy()
    white_core[1:255, 1:255] = (
        white[1:255, 1:255]
        & white[1:255, 0:254]
        & white[1:255, 2:256]
        & white[0:254, 1:255]
        & white[2:256, 1:255]
    )

    tx_f = np.float32(tx)
    ty_f = np.float32(ty)
    itx = max(0, min(255, int(math.floor(float(tx_f) + 0.5))))
    ity = max(0, min(255, int(math.floor(float(ty_f) + 0.5))))

    found = False
    sx, sy = itx, ity
    if white_core[ity, itx] == 1:
        found = True
    else:
        y0s, y1s = max(0, ity - 12), min(255, ity + 12) + 1
        x0s, x1s = max(0, itx - 12), min(255, itx + 12) + 1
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
    cx_eff = tx_f
    cy_eff = ty_f
    cav_hint: Optional[np.ndarray] = None

    if found:
        _, labels = cv2.connectedComponents(white_core, connectivity=4)
        lbl = int(labels[sy, sx])
        if lbl > 0:
            comp_core = (labels == lbl).astype(np.uint8)
            ys, xs = np.where(comp_core > 0)
            area_core = int(len(xs))
            if 48 <= area_core <= 44000:
                min_x, max_x = int(xs.min()), int(xs.max())
                min_y, max_y = int(ys.min()), int(ys.max())
                spans_lr = (min_x <= 1 and max_x >= 254)
                spans_tb = (min_y <= 1 and max_y >= 254)
                if not spans_lr and not spans_tb:
                    valid_cavity = True
                    sum_x = int(xs.sum())
                    sum_y = int(ys.sum())
                    mean_x = np.float32(float(sum_x) / float(area_core))
                    mean_y = np.float32(float(sum_y) / float(area_core))
                    cx_eff = np.float32(np.float32(1.0 - CAV_PULL_ALPHA) * tx_f + np.float32(CAV_PULL_ALPHA) * mean_x)
                    cy_eff = np.float32(np.float32(1.0 - CAV_PULL_ALPHA) * ty_f + np.float32(CAV_PULL_ALPHA) * mean_y)
                    cav_hint = cv2.dilate(
                        comp_core,
                        _KERNEL_5X5_ONES,
                        borderType=cv2.BORDER_CONSTANT,
                        borderValue=0,
                    )

    dx_t = gx - tx_f
    dy_t = gy - ty_f
    d2_tap = dx_t * dx_t + dy_t * dy_t
    dx_e = gx - cx_eff
    dy_e = gy - cy_eff
    d2_eff = dx_e * dx_e + dy_e * dy_e

    g_near = np.exp((-d2_tap) / np.float32(2.0 * 196.0)).astype(np.float32)
    g_far = np.exp((-d2_eff) / np.float32(2.0 * 3136.0)).astype(np.float32)
    out = (np.float32(TAP_WEIGHT_NEAR) * g_near + np.float32(TAP_WEIGHT_FAR) * g_far).astype(np.float32)
    if cav_hint is not None:
        out = (out + np.where(cav_hint > 0, np.float32(TAP_WEIGHT_CAV), np.float32(0.0))).astype(np.float32)

    if return_debug:
        return out, valid_cavity, (cav_hint if cav_hint is not None else np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)), float(cx_eff), float(cy_eff)
    return out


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
# 1. Exact 10-Stage / 33-Conv BubbleMicroUNet v2
#    (106,512 FP16 weights + 2,105 FP32 biases + 64 B header = 221,508 B exact)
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
        self.dilation = dilation
        self.dw = nn.Conv2d(ch, ch, 3, stride=1, padding=dilation, dilation=dilation, groups=ch, bias=False)
        self.dw_bn = nn.BatchNorm2d(ch)
        self.pw = nn.Conv2d(ch, ch, 1, stride=1, padding=0, bias=False)
        self.pw_bn = nn.BatchNorm2d(ch)
        self.act = nn.SiLU(inplace=True)

    def forward(self, x: torch.Tensor) -> torch.Tensor:
        y = self.act(self.dw_bn(self.dw(x)))
        h = self.pw_bn(self.pw(y))
        return F.silu(x + h)


class BubbleMicroUNetV2(nn.Module):
    """
    Input : [B, 4, 256, 256] float32 in [0, 1] -> (R, G, B, DualScaleTapMap)
    Output: logits [B, 1, 256, 256] (and optional aux_boundary_logits [B, 1, 256, 256] during training)
    """
    def __init__(self):
        super().__init__()
        self.act = nn.SiLU(inplace=True)

        # 1. enc0 (256x256): Conv3x3(4->16, s=1) + SiLU -> DSResBlock(16)
        self.enc0_conv = nn.Conv2d(4, 16, 3, stride=1, padding=1, bias=False)
        self.enc0_bn = nn.BatchNorm2d(16)
        self.enc0_res = DSResBlock(16, dilation=1)

        # 2. enc1 (128x128): DSConv(16->24, s=2) -> DSResBlock(24)
        self.down1 = DSConvBlock(16, 24, stride=2)
        self.enc1_res = DSResBlock(24, dilation=1)

        # 3. enc2 (64x64): DSConv(24->48, s=2) -> DSResBlock(48)
        self.down2 = DSConvBlock(24, 48, stride=2)
        self.enc2_res = DSResBlock(48, dilation=1)

        # 4. enc3 (32x32): DSConv(48->96, s=2) -> DSResBlock(96)
        self.down3 = DSConvBlock(48, 96, stride=2)
        self.enc3_res = DSResBlock(96, dilation=1)

        # 5. bot (16x16): DSConv(96->128, s=2) -> DSResBlock(128, d=2) -> DSResBlock(128, d=4)
        self.down4 = DSConvBlock(96, 128, stride=2)
        self.bot1_res = DSResBlock(128, dilation=BOT_DILATION_1)
        self.bot2_res = DSResBlock(128, dilation=BOT_DILATION_2)

        # 6..8. Decoder stages
        self.dec3 = DSConvBlock(128 + 96, 96, stride=1)  # 224 -> 96 @ 32
        self.dec2 = DSConvBlock(96 + 48, 48, stride=1)   # 144 -> 48 @ 64
        self.dec1 = DSConvBlock(48 + 24, 24, stride=1)   # 72 -> 24 @ 128

        # 9. refine256 (256x256): PWConv1x1(44->24) + SiLU -> DSResBlock(24) -> DSResBlock(24)
        self.refine_proj = nn.Conv2d(24 + 16 + 4, 24, 1, stride=1, padding=0, bias=False)
        self.refine_proj_bn = nn.BatchNorm2d(24)
        self.refine_res1 = DSResBlock(24, dilation=1)
        self.refine_res2 = DSResBlock(24, dilation=1)

        # 10. head (256x256): Conv1x1(24->1, bias=True)
        self.head = nn.Conv2d(24, 1, 1, stride=1, padding=0, bias=True)

        # Training-only auxiliary 3x3 boundary head (explicitly discarded on .mabm export)
        self.aux_boundary_head = nn.Conv2d(24, 1, 1, stride=1, padding=0, bias=True)

    def forward(self, x: torch.Tensor, return_aux: bool = False) -> Any:
        s0 = self.enc0_res(self.act(self.enc0_bn(self.enc0_conv(x))))
        s1 = self.enc1_res(self.down1(s0))
        s2 = self.enc2_res(self.down2(s1))
        s3 = self.enc3_res(self.down3(s2))
        b = self.bot2_res(self.bot1_res(self.down4(s3)))

        u3 = self.dec3(torch.cat([F.interpolate(b, scale_factor=2.0, mode="bilinear", align_corners=False), s3], dim=1))
        u2 = self.dec2(torch.cat([F.interpolate(u3, scale_factor=2.0, mode="bilinear", align_corners=False), s2], dim=1))
        u1 = self.dec1(torch.cat([F.interpolate(u2, scale_factor=2.0, mode="bilinear", align_corners=False), s1], dim=1))
        up0 = F.interpolate(u1, scale_factor=2.0, mode="bilinear", align_corners=False)

        r = self.act(self.refine_proj_bn(self.refine_proj(torch.cat([up0, s0, x], dim=1))))
        feat256 = self.refine_res2(self.refine_res1(r))
        logits = self.head(feat256)
        if return_aux:
            return logits, self.aux_boundary_head(feat256)
        return logits


# ------------------------------------------------------------------------------
# 2. Pure-Python + pycocotools RLE Decoder & HF Resumable Downloader
# ------------------------------------------------------------------------------

try:
    from pycocotools import mask as coco_mask  # type: ignore
except Exception:
    try:
        subprocess.run([sys.executable, "-m", "pip", "install", "-q", "pycocotools"], check=False, timeout=90)
        from pycocotools import mask as coco_mask  # type: ignore
    except Exception:
        coco_mask = None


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
        if coco_mask is not None:
            rle = {"size": [h, w], "counts": counts.encode("ascii") if isinstance(counts, str) else counts}
            return coco_mask.decode(rle).astype(np.uint8)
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
        hdrs.setdefault("User-Agent", "MangaAlpha-Trainer/2.0")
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
# 3. SIL OFL Chinese Fonts (SC + TC) with Mandatory Anti-Tofu Verification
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
]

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
]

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
    eroded_inner = cv2.erode(crop_balloon_bin, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (9, 9)))
    ys, xs = np.where(eroded_inner > 0)
    if len(xs) < 64:
        eroded_inner = cv2.erode(crop_balloon_bin, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (5, 5)))
        ys, xs = np.where(eroded_inner > 0)
    if len(xs) < 32:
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
        # Try another verified font first before falling back to guaranteed SC/TC punctuation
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
    raw_px = int(max(14, min(42, min_dim * scale_frac)))
    font_px = max(14, min(42, (raw_px // 2) * 2))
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
        y0 = int(round(cy_mid - total_h * 0.5))
        x0 = int(round(cx_mid - font_px * 0.5))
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
        x0 = int(round(cx_mid - total_w * 0.5))
        y0 = int(round(cy_mid - font_px * 0.52))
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
) -> Tuple[np.ndarray, np.ndarray]:
    """White-out original Japanese text inside balloon and embed vertical/horizontal SC/TC text."""
    h, w = crop_balloon_bin.shape
    eroded_inner = cv2.erode(crop_balloon_bin, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (5, 5)))
    if eroded_inner.sum() < 120:
        eroded_inner = crop_balloon_bin

    erase_mask = crop_orig_text_bin
    if erase_mask.sum() < 16:
        gray = cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2GRAY)
        erase_mask = ((gray < 155) & (eroded_inner > 0)).astype(np.uint8)
    erase_dil = cv2.dilate(erase_mask, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (7, 7)))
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
    if len(xs) < 60:
        return out, np.zeros((h, w), dtype=np.uint8)
    x0, x1 = int(xs.min()), int(xs.max())
    y0, y1 = int(ys.min()), int(ys.max())
    bw, bh = max(12, x1 - x0), max(12, y1 - y0)
    ix0 = x0 + int(bw * 0.10)
    ix1 = x1 - int(bw * 0.10)
    iy0 = y0 + int(bh * 0.08)
    iy1 = y1 - int(bh * 0.08)
    if ix1 - ix0 < 14 or iy1 - iy0 < 14:
        ix0, ix1, iy0, iy1 = x0, x1, y0, y1

    use_tc = rng.random() < 0.30
    font_pool = tc_fonts if use_tc else sc_fonts
    font_path = rng.choice(font_pool)
    text_pool = TC_DIALOGUES if use_tc else SC_DIALOGUES
    phrase = rng.choice(text_pool)
    if rng.random() < 0.35:
        phrase = phrase + rng.choice(text_pool)[: rng.randint(4, 10)]

    vertical = rng.random() < 0.50
    min_dim = min(ix1 - ix0, iy1 - iy0)
    raw_px = int(max(12, min(32, min_dim * rng.uniform(0.18, 0.34))))
    font_px = max(12, min(32, (raw_px // 2) * 2))
    try:
        font = load_cached_font(str(font_path), font_px)
    except Exception:
        return out, np.zeros((h, w), dtype=np.uint8)

    interior_luma = float(np.mean(fill_col))
    is_dark_bg = interior_luma < 110.0
    text_color = (248, 248, 248) if is_dark_bg else (rng.randint(5, 32),) * 3
    use_stroke = (not is_dark_bg) and (interior_luma < 235.0 or rng.random() < 0.30)
    stroke_w = rng.choice([1, 2]) if use_stroke else 0
    stroke_col = (255, 255, 255) if not is_dark_bg else (10, 10, 10)

    pil_img = Image.fromarray(out)
    text_mask_img = Image.new("L", (w, h), 0)
    draw_rgb = ImageDraw.Draw(pil_img)
    draw_msk = ImageDraw.Draw(text_mask_img)

    step_y = max(font_px + rng.randint(1, 3), 10)
    step_x = max(font_px + rng.randint(2, 5), 11)
    drawn_chars = 0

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
                cy = cy_start + r_idx * step_y
                gx = min(max(cx + font_px // 2, 0), w - 1)
                gy = min(max(cy + font_px // 2, 0), h - 1)
                if eroded_inner[gy, gx] > 0:
                    draw_rgb.text((cx, cy), ch, fill=text_color, font=font, stroke_width=stroke_w, stroke_fill=stroke_col)
                    draw_msk.text((cx, cy), ch, fill=255, font=font)
                    drawn_chars += 1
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
                cx = cx_start + c_idx * font_px
                gx = min(max(cx + font_px // 2, 0), w - 1)
                gy = min(max(cy + font_px // 2, 0), h - 1)
                if eroded_inner[gy, gx] > 0:
                    draw_rgb.text((cx, cy), ch, fill=text_color, font=font, stroke_width=stroke_w, stroke_fill=stroke_col)
                    draw_msk.text((cx, cy), ch, fill=255, font=font)
                    drawn_chars += 1

    if drawn_chars == 0:
        return out, np.zeros((h, w), dtype=np.uint8)

    rendered = np.array(pil_img, dtype=np.uint8)
    mask_u8 = (np.array(text_mask_img, dtype=np.uint8) > 64).astype(np.uint8) & eroded_inner
    out = np.where(eroded_inner[:, :, None] > 0, rendered, out)
    return out, mask_u8


# ------------------------------------------------------------------------------
# 4. Data Prep: Redline #1 (87 Commercial Books + Polluted-Images Filter)
#    + Collect Neighbor Balloons & Character (face=3, body=4) Masks for v2!
# ------------------------------------------------------------------------------

def prepare_manga109_and_ms92(
    hf_token: str,
) -> Tuple[List[dict], List[dict], List[dict], List[dict], Dict[str, Any]]:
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
        # Dynamically resolve MS92 categories (real schema: 1=frame, 2=text, 3=face, 4=body, 5=balloon, 6=onomatopoeia)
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

            # Register page for hard-negative illustration sampling using fast bbox arrays (0 RLE decode cost!)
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
                # Tight 18px neighborhood box: only directly touching/adjacent sibling balloons can hit 5px dil_own
                pad_nb = 18.0
                nx0, ny0, nx1, ny1 = bx - pad_nb, by - pad_nb, bx2 + pad_nb, by2 + pad_nb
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
                    "balloon_idx": bi_idx,
                    "page_balloons": b_list,
                    "page_texts": t_list,
                })

    stats["train_balloons"] = len(train_samples)
    stats["val_balloons"] = len(val_samples)
    stats["train_pages_for_neg"] = len(train_pages)
    stats["val_pages_for_neg"] = len(val_pages)

    # Sub-second bbox-based hard-negative candidate precomputation (zero RLE decodes! 36px clean exclusion margin!)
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
                # 12% inward inset keeps clicks firmly on character face/torso rather than outer bbox corners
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
) -> Tuple[np.ndarray, set[int], List[Any], List[Any]]:
    """
    Merge MS92 sister balloon chambers connected by an open white neck (up to 3 hops):
      - Inspects both the strict 1..2px gap (`between = (dil5(cur) & dil5(cand)) & ~(cur | cand)`)
        and direct boundary touch (`direct = (dil3(cur) & cand) | (dil3(cand) & cur)`).
      - Requires total contact >= 12 px AND gray >= 192 ratio >= 0.68; if `between` has >= 4 px,
        `between` itself must ALSO have gray >= 192 ratio >= 0.68 so a 1..2px black border line
        between two independent bubbles is NEVER merged.
      - Removes merged siblings from `other_balloon_segs` (eliminating false +6.0 barrier penalty)
        and gathers all relevant texts and non-merged neighbor balloon segmentations.
    """
    page_balloons = item.get("page_balloons")
    page_texts = item.get("page_texts")
    bi_idx = item.get("balloon_idx")
    if not page_balloons or bi_idx is None or len(page_balloons) <= 1:
        return inst_mask, ({int(bi_idx)} if bi_idx is not None else set()), list(item.get("text_segs", [])), list(item.get("other_balloon_segs", []))

    merged_indices: set[int] = {int(bi_idx)}
    cur_mask = inst_mask.copy()
    cur_bbox = list(page_balloons[bi_idx]["bbox"])  # [x, y, w, h]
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
        return cur_mask, merged_indices, list(item.get("text_segs", [])), list(item.get("other_balloon_segs", []))

    pad_nb = 18.0
    nx0, ny0, nx1, ny1 = cx0 - pad_nb, cy0 - pad_nb, cx1 + pad_nb, cy1 + pad_nb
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
    return cur_mask, merged_indices, rel_texts, non_merged_others


# ------------------------------------------------------------------------------
# 5. Procedural Extreme & Structured Bubble Synthesizer (20% of Positives)
#    Includes 22% conjoined_chain (2-4 chambers + 55% 1-2px black-line neighbor),
#    20% short_round_exclamation, right-angle narration, wedge corners & spiky bursts.
# ------------------------------------------------------------------------------

def synthesize_procedural_extreme_sample(
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    rng: random.Random,
    out_size: int = 256,
    force_style: Optional[str] = None,
    force_bg: Optional[str] = None,
) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
    """
    Returns (rgb_256, gt_mask_256_u8, tap_candidates_mask_u8, inter_barrier_256_u8).
    """
    # Background mix: 25% pure black surrounding white bubble, plus halftone/speedlines/color/white
    if force_bg is not None:
        bg_type = force_bg
    else:
        r_bg = rng.random()
        if r_bg < 0.25:
            bg_type = "pure_black"
        elif r_bg < 0.48:
            bg_type = "halftone"
        elif r_bg < 0.68:
            bg_type = "speedlines"
        elif r_bg < 0.85:
            bg_type = "color_panel"
        else:
            bg_type = "white"

    external_dark_mass = np.zeros((out_size, out_size), dtype=np.uint8)
    if bg_type == "pure_black":
        rgb = np.full((out_size, out_size, 3), rng.randint(4, 24), dtype=np.uint8)
        external_dark_mass[:] = 1
    else:
        rgb = np.full((out_size, out_size, 3), rng.randint(215, 255), dtype=np.uint8)
        if bg_type == "halftone":
            yy, xx = np.mgrid[0:out_size, 0:out_size]
            step = rng.choice([4, 5, 6])
            dots = ((xx % step < 2) & (yy % step < 2)).astype(np.uint8)
            rgb[dots > 0] = rng.randint(55, 135)
        elif bg_type == "speedlines":
            for _ in range(rng.randint(25, 60)):
                x0, y0 = rng.randint(-40, out_size + 40), rng.randint(-40, out_size + 40)
                ang = rng.uniform(0, 2 * math.pi)
                x1, y1 = int(x0 + math.cos(ang) * 320), int(y0 + math.sin(ang) * 320)
                cv2.line(rgb, (x0, y0), (x1, y1), (rng.randint(15, 90),) * 3, rng.randint(1, 3))
        elif bg_type == "color_panel":
            c1 = np.array([rng.randint(90, 230), rng.randint(90, 230), rng.randint(90, 230)], dtype=np.float32)
            c2 = np.array([rng.randint(60, 220), rng.randint(60, 220), rng.randint(60, 220)], dtype=np.float32)
            t = np.linspace(0, 1, out_size, dtype=np.float32)[:, None, None]
            grad = np.clip(c1 * (1 - t) + c2 * t, 0, 255).astype(np.uint8)
            rgb = np.repeat(grad, out_size, axis=1).copy()

    # 22% conjoined_chain (2-4 open-neck chambers, 55% tight 1-2px black-line distractor neighbor),
    # 20% paired short_round_exclamation contrast positives, plus rect_narration / wedge_corner /
    # touching_pair / spiky_burst / thin_tail / open_cloud.
    if force_style is not None:
        style = force_style
    else:
        r_st = rng.random()
        if r_st < 0.22:
            style = "conjoined_chain"
        elif r_st < 0.42:
            style = "short_round_exclamation"
        elif r_st < 0.58:
            style = "rect_narration"
        elif r_st < 0.68:
            style = "wedge_corner"
        elif r_st < 0.80:
            style = "touching_pair"
        elif r_st < 0.89:
            style = "spiky_burst"
        elif r_st < 0.95:
            style = "thin_tail"
        else:
            style = "open_cloud"

    gt = np.zeros((out_size, out_size), dtype=np.uint8)
    other_mask = np.zeros((out_size, out_size), dtype=np.uint8)

    def draw_spiky_poly(cx: float, cy: float, rx: float, ry: float, spikes: int) -> np.ndarray:
        pts = []
        for i in range(spikes * 2):
            ang = (i / (spikes * 2)) * 2 * math.pi + rng.uniform(-0.05, 0.05)
            mul = rng.uniform(1.12, 1.38) if (i % 2 == 0) else rng.uniform(0.68, 0.88)
            pts.append([int(round(cx + math.cos(ang) * rx * mul)), int(round(cy + math.sin(ang) * ry * mul))])
        return np.array(pts, dtype=np.int32)

    cx = out_size * 0.5 + rng.uniform(-24, 24)
    cy = out_size * 0.5 + rng.uniform(-24, 24)
    rx = rng.uniform(44, 86)
    ry = rng.uniform(52, 94)
    border_col = (rng.randint(0, 28),) * 3
    fill_col = (rng.randint(242, 255),) * 3
    thick = rng.randint(2, 4)

    if style == "conjoined_chain":
        # 2..4 open-white-neck conjoined chambers (L-shape, diagonal stair, horizontal/vertical chain)
        # with 55% chance of an adjacent independent distractor bubble separated by a crisp 1-2px black wall!
        n_chambers = rng.randint(2, 4)
        layout = rng.choice(["l_shape", "stair_diag", "horiz", "vert"])
        chambers: List[Tuple[int, int, int, int]] = []
        cur_rx = rng.uniform(28.0, 46.0) if n_chambers >= 3 else rng.uniform(36.0, 56.0)
        cur_ry = rng.uniform(32.0, 52.0) if n_chambers >= 3 else rng.uniform(40.0, 62.0)
        pts_raw: List[Tuple[float, float, float, float]] = [(0.0, 0.0, cur_rx, cur_ry)]
        px_c, py_c = 0.0, 0.0
        dir_x = rng.choice([-1.0, 1.0])
        dir_y = rng.choice([-1.0, 1.0])
        for ci in range(1, n_chambers):
            nrx = rng.uniform(24.0, 44.0) if n_chambers >= 3 else rng.uniform(32.0, 54.0)
            nry = rng.uniform(28.0, 48.0) if n_chambers >= 3 else rng.uniform(36.0, 58.0)
            if layout == "horiz":
                step_x = dir_x * (cur_rx + nrx) * rng.uniform(0.58, 0.76)
                step_y = rng.uniform(-16.0, 16.0)
            elif layout == "vert":
                step_x = rng.uniform(-16.0, 16.0)
                step_y = dir_y * (cur_ry + nry) * rng.uniform(0.58, 0.76)
            elif layout == "l_shape":
                if ci == 1:
                    step_x = dir_x * (cur_rx + nrx) * rng.uniform(0.56, 0.74)
                    step_y = rng.uniform(-10.0, 10.0)
                elif ci == 2:
                    step_x = rng.uniform(-12.0, 12.0)
                    step_y = dir_y * (cur_ry + nry) * rng.uniform(0.56, 0.74)
                else:
                    step_x = dir_x * (cur_rx + nrx) * rng.uniform(0.54, 0.72)
                    step_y = rng.uniform(-12.0, 12.0)
            else:  # stair_diag
                step_x = dir_x * (cur_rx + nrx) * rng.uniform(0.46, 0.64)
                step_y = dir_y * (cur_ry + nry) * rng.uniform(0.46, 0.64)
            px_c += step_x
            py_c += step_y
            pts_raw.append((px_c, py_c, nrx, nry))
            cur_rx, cur_ry = nrx, nry

        min_x = min(p[0] - p[2] for p in pts_raw)
        max_x = max(p[0] + p[2] for p in pts_raw)
        min_y = min(p[1] - p[3] for p in pts_raw)
        max_y = max(p[1] + p[3] for p in pts_raw)
        span_x = max(1.0, max_x - min_x)
        span_y = max(1.0, max_y - min_y)
        max_allow = rng.uniform(168.0, 212.0)
        sc = min(1.0, max_allow / max(span_x, span_y))
        mid_x = 0.5 * (min_x + max_x)
        mid_y = 0.5 * (min_y + max_y)
        off_x = out_size * 0.5 + rng.uniform(-14.0, 14.0)
        off_y = out_size * 0.5 + rng.uniform(-14.0, 14.0)
        for p0x, p0y, prx, pry in pts_raw:
            icx = int(round(np.clip((p0x - mid_x) * sc + off_x, 22.0, out_size - 23.0)))
            icy = int(round(np.clip((p0y - mid_y) * sc + off_y, 22.0, out_size - 23.0)))
            irx = max(16, int(round(prx * sc)))
            iry = max(16, int(round(pry * sc)))
            chambers.append((icx, icy, irx, iry))
            cv2.ellipse(gt, (icx, icy), (irx, iry), 0, 0, 360, 1, -1)

        for ci in range(len(chambers) - 1):
            c1x, c1y, c1rx, c1ry = chambers[ci]
            c2x, c2y, c2rx, c2ry = chambers[ci + 1]
            neck_t = max(10, int(round(min(c1rx, c1ry, c2rx, c2ry) * rng.uniform(0.45, 0.72))))
            cv2.line(gt, (c1x, c1y), (c2x, c2y), 1, neck_t)

        if rng.random() < 0.45:
            tcx, tcy, trx, try_ = rng.choice([chambers[0], chambers[-1]])
            ang = rng.uniform(0, 2 * math.pi)
            b1 = (int(tcx + math.cos(ang - 0.16) * trx * 0.80), int(tcy + math.sin(ang - 0.16) * try_ * 0.80))
            b2 = (int(tcx + math.cos(ang + 0.16) * trx * 0.80), int(tcy + math.sin(ang + 0.16) * try_ * 0.80))
            tip = (
                int(np.clip(tcx + math.cos(ang) * (trx + rng.uniform(14.0, 28.0)), 4, out_size - 5)),
                int(np.clip(tcy + math.sin(ang) * (try_ + rng.uniform(14.0, 28.0)), 4, out_size - 5)),
            )
            cv2.fillPoly(gt, [np.array([b1, b2, tip], dtype=np.int32)], 1)

        neighbor_chamber: Optional[Tuple[int, int, int, int]] = None
        if rng.random() < 0.55:
            anchor = rng.choice(chambers)
            acx, acy, arx, ary = anchor
            nb_ang = rng.choice([math.pi * 0.25, math.pi * 0.75, -math.pi * 0.25, -math.pi * 0.75, 0.0, math.pi, math.pi * 0.5, -math.pi * 0.5]) + rng.uniform(-0.18, 0.18)
            nb_rx = max(20, int(round(arx * rng.uniform(0.85, 1.15))))
            nb_ry = max(22, int(round(ary * rng.uniform(0.85, 1.15))))
            nb_cx = int(round(acx + math.cos(nb_ang) * (arx + nb_rx) * rng.uniform(0.82, 0.96)))
            nb_cy = int(round(acy + math.sin(nb_ang) * (ary + nb_ry) * rng.uniform(0.82, 0.96)))
            nb_mask_tmp = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(nb_mask_tmp, (nb_cx, nb_cy), (nb_rx, nb_ry), 0, 0, 360, 1, -1)
            if int((nb_mask_tmp & (1 - gt)).sum()) >= 500:
                nb_thick = rng.choice([1, 2])
                rgb[nb_mask_tmp > 0] = fill_col
                cv2.ellipse(rgb, (nb_cx, nb_cy), (nb_rx, nb_ry), 0, 0, 360, border_col, nb_thick, cv2.LINE_AA)
                other_mask = (nb_mask_tmp & (1 - gt)).astype(np.uint8)
                neighbor_chamber = (nb_cx, nb_cy, nb_rx, nb_ry)

        chain_thick = rng.choice([2, 2, 3])
        rgb[gt > 0] = fill_col
        cnts, _ = cv2.findContours(gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, chain_thick, cv2.LINE_AA)
        cv2.drawContours(gt, cnts, -1, 1, max(2, chain_thick))
        other_mask &= (1 - gt)

        if neighbor_chamber is not None and other_mask.sum() >= 500:
            rgb, _ = render_chinese_scanlation_in_crop(rgb, other_mask, np.zeros_like(other_mask), sc_fonts, tc_fonts, rng)

        text_mask = np.zeros((out_size, out_size), dtype=np.uint8)
        for icx, icy, irx, iry in chambers:
            lobe_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(lobe_mask, (icx, icy), (max(10, irx - 2), max(10, iry - 2)), 0, 0, 360, 1, -1)
            lobe_mask &= gt
            if lobe_mask.sum() >= 300:
                rgb, lobe_txt = render_chinese_scanlation_in_crop(rgb, lobe_mask, np.zeros_like(lobe_mask), sc_fonts, tc_fonts, rng)
                text_mask |= lobe_txt
    elif style == "short_round_exclamation":
        # Paired contrast positive: aspect 0.85..1.15 round/near-round white bubble (60% short sharp tail, 40% tailless)
        # with centered 1..3 char short exclamation/punctuation so OOD emblem training never suppresses round bubbles.
        base_r = rng.uniform(36.0, 78.0)
        aspect = rng.uniform(0.85, 1.15)
        rx_s = int(round(max(28.0, min(88.0, base_r * math.sqrt(aspect)))))
        ry_s = int(round(max(28.0, min(88.0, base_r / math.sqrt(aspect)))))
        cx_s = int(round(np.clip(cx, rx_s + 14, out_size - rx_s - 14)))
        cy_s = int(round(np.clip(cy, ry_s + 14, out_size - ry_s - 14)))
        cv2.ellipse(gt, (cx_s, cy_s), (rx_s, ry_s), 0, 0, 360, 1, -1)
        if rng.random() < 0.60:
            ang = rng.uniform(0, 2 * math.pi)
            b1 = (int(cx_s + math.cos(ang - 0.16) * rx_s * 0.86), int(cy_s + math.sin(ang - 0.16) * ry_s * 0.86))
            b2 = (int(cx_s + math.cos(ang + 0.16) * rx_s * 0.86), int(cy_s + math.sin(ang + 0.16) * ry_s * 0.86))
            tail_len = rng.uniform(14.0, 32.0)
            tip = (
                int(np.clip(cx_s + math.cos(ang) * (rx_s + tail_len), 4, out_size - 5)),
                int(np.clip(cy_s + math.sin(ang) * (ry_s + tail_len), 4, out_size - 5)),
            )
            cv2.fillPoly(gt, [np.array([b1, b2, tip], dtype=np.int32)], 1)
        rgb[gt > 0] = fill_col
        cnts, _ = cv2.findContours(gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick)
        cv2.drawContours(gt, cnts, -1, 1, max(2, thick))
    elif style == "rect_narration":
        # Crisp 90-degree single-line or double-line rectangular narration box
        w_box = int(rng.uniform(76, 168))
        h_box = int(rng.uniform(86, 184))
        x0 = max(14, min(out_size - w_box - 14, int(cx - w_box * 0.5)))
        y0 = max(14, min(out_size - h_box - 14, int(cy - h_box * 0.5)))
        x1, y1 = x0 + w_box, y0 + h_box
        cv2.rectangle(rgb, (x0, y0), (x1, y1), fill_col, -1)
        cv2.rectangle(rgb, (x0, y0), (x1, y1), border_col, thick)
        if rng.random() < 0.45:
            # Double-line narration frame
            inset = thick + rng.randint(3, 5)
            if x1 - x0 > inset * 2 + 24 and y1 - y0 > inset * 2 + 24:
                cv2.rectangle(rgb, (x0 + inset, y0 + inset), (x1 - inset, y1 - inset), border_col, max(1, thick - 1))
        # Exact crisp 90-degree mask (include own thin border only)
        pad_b = max(1, thick // 2)
        cv2.rectangle(gt, (max(0, x0 - pad_b), max(0, y0 - pad_b)), (min(out_size - 1, x1 + pad_b), min(out_size - 1, y1 + pad_b)), 1, -1)
    elif style == "wedge_corner":
        # Bubble tucked tightly into a sharp panel-frame corner with thick black gutter/frame outside
        corner = rng.choice(["tl", "tr", "bl", "br"])
        fx0, fy0 = rng.randint(26, 48), rng.randint(26, 48)
        fx1, fy1 = out_size - rng.randint(26, 48), out_size - rng.randint(26, 48)
        # White paper outside panel + thick black panel border
        panel_inner = np.zeros((out_size, out_size), dtype=np.uint8)
        panel_inner[fy0:fy1, fx0:fx1] = 1
        rgb[panel_inner == 0] = rng.randint(242, 255)
        frame_t = rng.randint(3, 6)
        cv2.rectangle(rgb, (fx0, fy0), (fx1, fy1), (rng.randint(0, 22),) * 3, frame_t)
        # Draw a clipped oval wedged strictly into the chosen corner of the panel
        bx = fx0 + int(rx * 0.72) if "l" in corner else fx1 - int(rx * 0.72)
        by = fy0 + int(ry * 0.72) if "t" in corner else fy1 - int(ry * 0.72)
        raw_b = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(raw_b, (bx, by), (int(rx * 0.95), int(ry * 0.95)), 0, 0, 360, 1, -1)
        gt = (raw_b & panel_inner).astype(np.uint8)
        rgb[gt > 0] = fill_col
        cnts, _ = cv2.findContours(gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick)
        cv2.drawContours(gt, cnts, -1, 1, max(2, thick))
        # Mark thick panel border just outside wedge as external barrier
        cv2.rectangle(external_dark_mass, (fx0, fy0), (fx1, fy1), 1, frame_t + 2)
    elif style == "spiky_burst":
        poly = draw_spiky_poly(cx, cy, rx, ry, rng.randint(10, 18))
        cv2.fillPoly(rgb, [poly], fill_col)
        cv2.polylines(rgb, [poly], True, border_col, thick)
        cv2.fillPoly(gt, [poly], 1)
        cv2.polylines(gt, [poly], True, 1, max(2, thick))
    elif style == "thin_tail":
        cv2.ellipse(rgb, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, fill_col, -1)
        cv2.ellipse(gt, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, 1, -1)
        ang = rng.uniform(0, 2 * math.pi)
        base1 = (int(cx + math.cos(ang - 0.14) * rx * 0.85), int(cy + math.sin(ang - 0.14) * ry * 0.85))
        base2 = (int(cx + math.cos(ang + 0.14) * rx * 0.85), int(cy + math.sin(ang + 0.14) * ry * 0.85))
        tip = (int(cx + math.cos(ang) * (max(rx, ry) + rng.uniform(22, 46))),
               int(cy + math.sin(ang) * (max(rx, ry) + rng.uniform(22, 46))))
        tri = np.array([base1, base2, tip], dtype=np.int32)
        cv2.fillPoly(rgb, [tri], fill_col)
        cv2.fillPoly(gt, [tri], 1)
        cnts, _ = cv2.findContours(gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
        cv2.drawContours(rgb, cnts, -1, border_col, thick)
        cv2.drawContours(gt, cnts, -1, 1, max(2, thick))
    elif style == "touching_pair":
        # Two adjacent bubbles separated by crisp 1-2px shared black border; ONLY primary belongs to GT!
        off = rng.choice([-1, 1]) * (rx * rng.uniform(1.32, 1.55))
        cx2 = cx + off
        cy2 = cy + rng.uniform(-18, 18)
        rx2, ry2 = int(rx * 0.85), int(ry * 0.85)
        cv2.ellipse(rgb, (int(cx2), int(cy2)), (rx2, ry2), 0, 0, 360, fill_col, -1)
        cv2.ellipse(rgb, (int(cx2), int(cy2)), (rx2, ry2), 0, 0, 360, border_col, thick)
        cv2.ellipse(other_mask, (int(cx2), int(cy2)), (rx2, ry2), 0, 0, 360, 1, -1)
        cv2.ellipse(rgb, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, fill_col, -1)
        cv2.ellipse(rgb, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, border_col, thick)
        cv2.ellipse(gt, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, 1, -1)
        cv2.ellipse(gt, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, 1, max(2, thick))
        other_mask &= (1 - gt)
    else:
        cv2.ellipse(rgb, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, fill_col, -1)
        cv2.ellipse(gt, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, 1, -1)
        for seg_start in range(0, 360, 90):
            if rng.random() < 0.72:
                cv2.ellipse(rgb, (int(cx), int(cy)), (int(rx), int(ry)), 0, seg_start, seg_start + 62, border_col, thick)
        cv2.ellipse(gt, (int(cx), int(cy)), (int(rx), int(ry)), 0, 0, 360, 1, max(2, thick))

    if style == "conjoined_chain":
        pass  # Per-chamber dialogue text already rendered above
    elif style == "short_round_exclamation":
        rgb, text_mask = render_short_exclamation_in_crop(rgb, gt, sc_fonts, tc_fonts, rng)
        if not text_mask.any():
            rgb, text_mask = render_chinese_scanlation_in_crop(rgb, gt, np.zeros_like(gt), sc_fonts, tc_fonts, rng)
    else:
        rgb, text_mask = render_chinese_scanlation_in_crop(rgb, gt, np.zeros_like(gt), sc_fonts, tc_fonts, rng)

    k5 = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (5, 5))
    dil_own = cv2.dilate(gt, k5)
    dil_other = cv2.dilate(other_mask, k5) if other_mask.any() else other_mask
    ext_mass = external_dark_mass & (1 - gt)
    inter_barrier = (((dil_own & dil_other) | (dil_own & ext_mass)) & (1 - gt)).astype(np.uint8)
    return rgb, gt, text_mask, inter_barrier


def synthesize_ood_emblem_negative_256(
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
    Returns (rgb_256, tx, ty).
    """
    # Optional realistic background: clean white, map color/grid, halftone screentone, or manga lines
    r_bg = rng.random()
    if r_bg < 0.28:
        rgb = np.full((out_size, out_size, 3), rng.randint(236, 255), dtype=np.uint8)
    elif r_bg < 0.56:
        # Weather map / pastel color panel with coastline or lat-lon grid lines
        base_col = rng.choice([
            (rng.randint(185, 232), rng.randint(212, 245), rng.randint(228, 252)),  # ocean blue
            (rng.randint(222, 246), rng.randint(228, 244), rng.randint(196, 224)),  # map land beige/green
            (rng.randint(212, 238), rng.randint(212, 238), rng.randint(216, 242)),  # soft cool gray
        ])
        rgb = np.full((out_size, out_size, 3), base_col, dtype=np.uint8)
        if rng.random() < 0.70:
            # Draw irregular map land blob / grid lines
            poly = np.array(
                [[rng.randint(-20, out_size + 20), rng.randint(-20, out_size + 20)] for _ in range(rng.randint(4, 7))],
                dtype=np.int32,
            )
            land_col = (rng.randint(175, 235), rng.randint(195, 240), rng.randint(170, 225))
            cv2.fillPoly(rgb, [poly], land_col)
            cv2.polylines(rgb, [poly], True, (rng.randint(40, 110),) * 3, 1, cv2.LINE_AA)
        grid_step = rng.choice([32, 48, 64])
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
            ln = rng.uniform(60, 220)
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
    thick = rng.randint(1, 4)
    cx = out_size * 0.5 + rng.uniform(-28.0, 28.0)
    cy = out_size * 0.5 + rng.uniform(-28.0, 28.0)
    tx, ty = cx, cy

    if family == "typhoon_smiley":
        base_r = rng.uniform(32.0, 74.0)
        aspect = rng.uniform(0.86, 1.15)
        rx = int(round(max(24.0, min(84.0, base_r * math.sqrt(aspect)))))
        ry = int(round(max(24.0, min(84.0, base_r / math.sqrt(aspect)))))
        icx = int(round(np.clip(cx, rx + 10, out_size - rx - 10)))
        icy = int(round(np.clip(cy, ry + 10, out_size - ry - 10)))

        # 55% outer concentric forecast ring(s) + trajectory tangent line(s)
        if rng.random() < 0.55:
            n_rings = rng.choice([1, 2])
            for ri in range(1, n_rings + 1):
                rrx = int(rx * (1.28 + 0.32 * ri))
                rry = int(ry * (1.28 + 0.32 * ri))
                rcol = (rng.randint(20, 75),) * 3
                if rng.random() < 0.55:
                    # Dashed forecast circle
                    for a0 in range(0, 360, 18):
                        cv2.ellipse(rgb, (icx, icy), (rrx, rry), 0, a0, a0 + 10, rcol, rng.randint(1, 2), cv2.LINE_AA)
                else:
                    cv2.ellipse(rgb, (icx, icy), (rrx, rry), 0, 0, 360, rcol, rng.randint(1, 2), cv2.LINE_AA)
            # Tangent / forecast track curve exiting the ring
            track_ang = rng.uniform(-math.pi, math.pi)
            p_start = (int(icx + math.cos(track_ang) * rx * 0.9), int(icy + math.sin(track_ang) * ry * 0.9))
            p_end = (int(icx + math.cos(track_ang) * rx * 2.8), int(icy + math.sin(track_ang) * ry * 2.8))
            cv2.line(rgb, p_start, p_end, (rng.randint(15, 65),) * 3, rng.randint(1, 2), cv2.LINE_AA)
            if rng.random() < 0.60:
                # Secondary tangent on opposite side
                opp = track_ang + math.pi + rng.uniform(-0.35, 0.35)
                p2 = (int(icx + math.cos(opp) * rx * 2.6), int(icy + math.sin(opp) * ry * 2.6))
                cv2.line(rgb, (icx, icy), p2, (rng.randint(25, 85),) * 3, 1, cv2.LINE_AA)

        # Draw closed round white head
        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, fill_col, -1, cv2.LINE_AA)

        # 75% black jagged hair bangs along upper semicircular arc
        if rng.random() < 0.75:
            bang_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(bang_mask, (icx, icy), (rx, ry), 0, 0, 360, 1, -1)
            n_teeth = rng.randint(4, 8)
            poly_pts = [[icx - rx - 4, icy - ry - 4], [icx + rx + 4, icy - ry - 4]]
            for ti in range(n_teeth, -1, -1):
                frac = ti / float(n_teeth)
                px_b = int(round(icx - rx + frac * (2.0 * rx)))
                depth = rng.uniform(0.32, 0.56) if (ti % 2 == 1) else rng.uniform(0.14, 0.28)
                py_b = int(round(icy - ry + depth * ry))
                poly_pts.append([px_b, py_b])
            hair_poly = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.fillPoly(hair_poly, [np.array(poly_pts, dtype=np.int32)], 1)
            hair_col = (rng.randint(6, 36),) * 3
            rgb[(bang_mask > 0) & (hair_poly > 0)] = hair_col

        # Symmetric left & right eyes (3 styles)
        eye_dx = max(6, int(round(rx * rng.uniform(0.30, 0.44))))
        eye_y = int(round(icy + ry * rng.uniform(-0.08, 0.08)))
        eye_r = max(3, int(round(min(rx, ry) * rng.uniform(0.11, 0.20))))
        eye_style = rng.choice(["concentric", "glossy_pupil", "happy_arc"])
        for side in (-1, 1):
            ex = icx + side * eye_dx
            if eye_style == "concentric":
                cv2.circle(rgb, (ex, eye_y), eye_r, border_col, max(1, thick - 1), cv2.LINE_AA)
                cv2.circle(rgb, (ex, eye_y), max(2, eye_r // 2), border_col, -1, cv2.LINE_AA)
                if eye_r >= 5:
                    cv2.circle(rgb, (ex - max(1, eye_r // 4), eye_y - max(1, eye_r // 4)), max(1, eye_r // 5), (255, 255, 255), -1)
            elif eye_style == "glossy_pupil":
                cv2.circle(rgb, (ex, eye_y), eye_r, border_col, -1, cv2.LINE_AA)
                cv2.circle(rgb, (ex - max(1, eye_r // 3), eye_y - max(1, eye_r // 3)), max(1, eye_r // 3), (255, 255, 255), -1, cv2.LINE_AA)
            else:
                # Smiling arc ^ ^ or closed curve
                if rng.random() < 0.5:
                    cv2.ellipse(rgb, (ex, eye_y + eye_r // 2), (eye_r, max(2, int(eye_r * 0.75))), 0, 200, 340, border_col, max(1, thick), cv2.LINE_AA)
                else:
                    cv2.ellipse(rgb, (ex, eye_y - eye_r // 3), (eye_r, max(2, int(eye_r * 0.75))), 0, 20, 160, border_col, max(1, thick), cv2.LINE_AA)

        # Optional nose dot & blush ticks
        if rng.random() < 0.50:
            cv2.circle(rgb, (icx, int(round(icy + ry * 0.16))), max(1, thick // 2), border_col, -1)
        if rng.random() < 0.35:
            blush_y = int(round(eye_y + eye_r * 1.15))
            for side in (-1, 1):
                bx_c = icx + side * int(round(eye_dx * 1.25))
                for dk in (-3, 0, 3):
                    cv2.line(rgb, (bx_c + dk, blush_y + 3), (bx_c + dk + 2, blush_y - 3), (rng.randint(90, 160),) * 3, 1)

        # Curved grin / small oval mouth
        mouth_y = int(round(icy + ry * rng.uniform(0.28, 0.44)))
        mw = max(4, int(round(rx * rng.uniform(0.16, 0.34))))
        mh = max(3, int(round(ry * rng.uniform(0.10, 0.22))))
        if rng.random() < 0.65:
            cv2.ellipse(rgb, (icx, mouth_y - mh // 2), (mw, mh), 0, 15, 165, border_col, max(1, thick), cv2.LINE_AA)
        else:
            cv2.ellipse(rgb, (icx, mouth_y), (max(3, mw // 2), mh), 0, 0, 360, border_col, max(1, thick - 1), cv2.LINE_AA)

        # Crisp closed circular outer contour drawn last
        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, border_col, thick, cv2.LINE_AA)
        tx = float(icx + rng.uniform(-0.45, 0.45) * rx)
        ty = float(icy + rng.uniform(-0.35, 0.45) * ry)

    elif family == "clock_gauge":
        base_r = rng.uniform(34.0, 80.0)
        aspect = rng.uniform(0.90, 1.10)
        rx = int(round(max(26.0, min(88.0, base_r * math.sqrt(aspect)))))
        ry = int(round(max(26.0, min(88.0, base_r / math.sqrt(aspect)))))
        icx = int(round(np.clip(cx, rx + 10, out_size - rx - 10)))
        icy = int(round(np.clip(cy, ry + 10, out_size - ry - 10)))

        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, fill_col, -1, cv2.LINE_AA)
        cv2.ellipse(rgb, (icx, icy), (rx, ry), 0, 0, 360, border_col, thick, cv2.LINE_AA)
        if rng.random() < 0.45:
            cv2.ellipse(rgb, (icx, icy), (rx + thick + 3, ry + thick + 3), 0, 0, 360, border_col, max(1, thick - 1), cv2.LINE_AA)

        # 12 dial tick marks
        for ti in range(12):
            ang = (ti / 12.0) * 2.0 * math.pi
            is_major = (ti % 3 == 0)
            in_frac = 0.74 if is_major else 0.84
            p0 = (int(round(icx + math.cos(ang) * rx * in_frac)), int(round(icy + math.sin(ang) * ry * in_frac)))
            p1 = (int(round(icx + math.cos(ang) * rx * 0.94)), int(round(icy + math.sin(ang) * ry * 0.94)))
            cv2.line(rgb, p0, p1, border_col, 2 if is_major else 1, cv2.LINE_AA)

        # Hour & minute hands + center pivot
        a_hr = rng.uniform(0, 2 * math.pi)
        a_min = a_hr + rng.uniform(0.55, 2.55)
        cv2.line(
            rgb,
            (icx, icy),
            (int(round(icx + math.cos(a_hr) * rx * 0.50)), int(round(icy + math.sin(a_hr) * ry * 0.50))),
            border_col,
            max(2, thick),
            cv2.LINE_AA,
        )
        cv2.line(
            rgb,
            (icx, icy),
            (int(round(icx + math.cos(a_min) * rx * 0.74)), int(round(icy + math.sin(a_min) * ry * 0.74))),
            border_col,
            max(1, thick - 1),
            cv2.LINE_AA,
        )
        cv2.circle(rgb, (icx, icy), max(2, thick + 1), border_col, -1, cv2.LINE_AA)
        tx = float(icx + rng.uniform(-0.45, 0.45) * rx)
        ty = float(icy + rng.uniform(-0.45, 0.45) * ry)

    else:
        # N3: 50% high-closure anime big sclera eye close-up, 50% white V-neck collar with buttons
        if rng.random() < 0.50:
            ew = int(round(rng.uniform(44.0, 86.0)))
            eh = int(round(rng.uniform(28.0, 58.0)))
            icx = int(round(np.clip(cx, ew + 10, out_size - ew - 10)))
            icy = int(round(np.clip(cy, eh + 10, out_size - eh - 10)))
            eye_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            cv2.ellipse(eye_mask, (icx, icy), (ew, eh), 0, 0, 360, 1, -1)
            rgb[eye_mask > 0] = fill_col

            # Iris + pupil + specular highlights inside sclera
            ir = max(10, int(round(min(ew, eh) * rng.uniform(0.55, 0.82))))
            ix_off = int(round(rng.uniform(-0.18, 0.18) * ew))
            iris_col = (rng.randint(35, 125),) * 3
            iris_layer = rgb.copy()
            cv2.circle(iris_layer, (icx + ix_off, icy), ir, iris_col, -1, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off, icy), ir, border_col, 2, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off, icy), max(4, ir // 2), (rng.randint(4, 24),) * 3, -1, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off - ir // 3, icy - ir // 3), max(2, ir // 4), (255, 255, 255), -1, cv2.LINE_AA)
            cv2.circle(iris_layer, (icx + ix_off + ir // 3, icy + ir // 4), max(1, ir // 6), (255, 255, 255), -1, cv2.LINE_AA)
            rgb[eye_mask > 0] = iris_layer[eye_mask > 0]

            # Thick upper arched eyelid + thin lower lid
            cv2.ellipse(rgb, (icx, icy), (ew, eh), 0, 185, 355, border_col, max(3, thick + 2), cv2.LINE_AA)
            cv2.ellipse(rgb, (icx, icy), (ew, eh), 0, 5, 175, border_col, max(1, thick), cv2.LINE_AA)
            # Eyelash crease above upper lid
            cv2.ellipse(rgb, (icx, icy - max(4, eh // 5)), (int(ew * 0.95), eh), 0, 200, 340, border_col, 1, cv2.LINE_AA)
            tx = float(icx + rng.uniform(-0.42, 0.42) * ew)
            ty = float(icy + rng.uniform(-0.35, 0.35) * eh)
        else:
            # Closed white V-neck collar & vertical buttons surrounded by dark blazer/sweater
            jacket_col = (rng.randint(20, 95),) * 3
            cw = int(round(rng.uniform(46.0, 82.0)))
            ch = int(round(rng.uniform(68.0, 118.0)))
            icx = int(round(np.clip(cx, cw + 14, out_size - cw - 14)))
            top_y = int(round(np.clip(cy - ch * 0.45, 14, out_size - ch - 14)))
            bot_y = min(out_size - 12, top_y + ch)
            # Dark shoulders/jacket enclosing the V-neck
            cv2.rectangle(rgb, (max(0, icx - cw - 36), top_y - 6), (min(out_size - 1, icx + cw + 36), min(out_size - 1, bot_y + 30)), jacket_col, -1)
            v_poly = np.array([[icx - cw, top_y], [icx + cw, top_y], [icx, bot_y]], dtype=np.int32)
            cv2.fillPoly(rgb, [v_poly], fill_col)
            cv2.polylines(rgb, [v_poly], True, border_col, max(2, thick), cv2.LINE_AA)
            # Collar lapels & vertical button placket
            cv2.line(rgb, (icx, top_y + 4), (icx, bot_y - 4), (rng.randint(45, 105),) * 3, 1, cv2.LINE_AA)
            n_btn = rng.randint(2, 4)
            for bi in range(n_btn):
                by = int(round(top_y + (bi + 1) * (ch / float(n_btn + 1.4))))
                br = rng.randint(3, 6)
                cv2.circle(rgb, (icx, by), br, border_col, 1, cv2.LINE_AA)
                cv2.circle(rgb, (icx - 1, by), 1, border_col, -1)
                cv2.circle(rgb, (icx + 1, by), 1, border_col, -1)
            tx = float(icx + rng.uniform(-0.28, 0.28) * cw)
            ty = float(top_y + rng.uniform(0.18, 0.58) * (bot_y - top_y))

    tx = float(np.clip(tx, 8.0, out_size - 9.0))
    ty = float(np.clip(ty, 8.0, out_size - 9.0))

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


# ------------------------------------------------------------------------------
# 6. Training & Validation Datasets (Positive + 18% Hard Negative Mix)
# ------------------------------------------------------------------------------

def sample_two_extreme_taps(
    crop_gt: np.ndarray,
    tap_text_mask: np.ndarray,
    rng: random.Random,
    out_size: int = OUT_SIZE,
) -> Tuple[Tuple[float, float], Tuple[float, float]]:
    """
    Sample two opposite extreme tap coordinates inside `crop_gt` via 2-pass farthest-point sampling:
      - Ensures multi-chamber / elongated bubbles receive clicks in opposite chambers (e.g. Chamber 1 vs Chamber 3),
        preferring text-stroke pixels near each extreme when available.
    """
    eroded_fg = cv2.erode(crop_gt, np.ones((5, 5), np.uint8))
    fg_mask = eroded_fg if int(eroded_fg.sum()) >= 32 else crop_gt
    ys, xs = np.where(fg_mask > 0)
    if len(xs) < 2:
        c = out_size * 0.5
        return (c, c), (c, c)

    # Subsample up to 256 foreground points for <0.05ms 2-pass farthest-point search
    step = max(1, len(xs) // 256)
    pts_x = xs[::step].astype(np.float32)
    pts_y = ys[::step].astype(np.float32)
    n_pts = len(pts_x)
    if n_pts < 2:
        return (float(xs[0]), float(ys[0])), (float(xs[-1]), float(ys[-1]))

    # Pass 1: farthest from random anchor (or centroid) -> extreme A
    anc = rng.randint(0, n_pts - 1)
    d2_0 = (pts_x - pts_x[anc]) ** 2 + (pts_y - pts_y[anc]) ** 2
    k_top = max(1, int(n_pts * 0.14))
    top_a = np.argpartition(d2_0, -k_top)[-k_top:]
    idx_a = int(top_a[rng.randint(0, len(top_a) - 1)])
    ax, ay = float(pts_x[idx_a]), float(pts_y[idx_a])

    # Pass 2: farthest from extreme A -> extreme B
    d2_a = (pts_x - ax) ** 2 + (pts_y - ay) ** 2
    top_b = np.argpartition(d2_a, -k_top)[-k_top:]
    idx_b = int(top_b[rng.randint(0, len(top_b) - 1)])
    bx, by = float(pts_x[idx_b]), float(pts_y[idx_b])

    # Snap optionally toward nearby text strokes within 22px (60% chance) so taps mirror realistic reading clicks
    if tap_text_mask.any() and rng.random() < 0.60:
        tys, txs = np.where((tap_text_mask > 0) & (fg_mask > 0))
        if len(txs) > 0:
            t_step = max(1, len(txs) // 128)
            txs_f = txs[::t_step].astype(np.float32)
            tys_f = tys[::t_step].astype(np.float32)
            da = (txs_f - ax) ** 2 + (tys_f - ay) ** 2
            ia = int(np.argmin(da))
            if float(da[ia]) <= 22.0 * 22.0:
                ax, ay = float(txs_f[ia]), float(tys_f[ia])
            db = (txs_f - bx) ** 2 + (tys_f - by) ** 2
            ib = int(np.argmin(db))
            if float(db[ib]) <= 22.0 * 22.0:
                bx, by = float(txs_f[ib]), float(tys_f[ib])

    ax = float(np.clip(ax, 4.0, out_size - 5.0))
    ay = float(np.clip(ay, 4.0, out_size - 5.0))
    bx = float(np.clip(bx, 4.0, out_size - 5.0))
    by = float(np.clip(by, 4.0, out_size - 5.0))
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
        out_size: int = OUT_SIZE,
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
        self.epoch_length = epoch_length if epoch_length is not None else (300 if only_ood_neg else (len(pages) if self.only_neg else len(samples)))
        self.force_zh_prob = force_zh_prob
        self.force_hard_prob = force_hard_prob
        self.out_size = out_size
        yy, xx = np.meshgrid(
            np.arange(out_size, dtype=np.float32),
            np.arange(out_size, dtype=np.float32),
            indexing="ij",
        )
        self.grid_x = xx
        self.grid_y = yy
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

    def _build_hard_negative_crop(self, idx: int, rng: random.Random) -> Tuple[np.ndarray, np.ndarray, np.ndarray, float, float]:
        """
        Sample a hard-negative non-bubble click (GT = all zeros):
        - When `only_ood_neg=True` or during train (`OOD_EMBLEM_RATIO_OF_NEG=0.28`): synthesizes closed
          white-interior geometric OOD emblems (N1 typhoon smiley, N2 clock/gauge, N3 anime eye/collar).
        - Otherwise uses precomputed safe MS92 coordinates outside 36px `balloon | text` exclusion zone:
          52% of all train negatives on character (`face` + `body`), 20% on background/screentone
          (with 18% clean-white hatching distractor to prevent scanned-page domain shortcut).
        """
        zero = np.zeros((self.out_size, self.out_size), dtype=np.uint8)
        if self.only_ood_neg or (self.is_train and rng.random() < OOD_EMBLEM_RATIO_OF_NEG):
            crop_rgb, tx, ty = synthesize_ood_emblem_negative_256(rng, self.out_size, apply_domain_aug=True)
            return crop_rgb, zero, zero, tx, ty

        page = self.pages[rng.randint(0, len(self.pages) - 1)] if self.is_train else self.pages[idx % len(self.pages)]
        rgb = self._read_page_rgb(page["image_path"])
        h_img, w_img = rgb.shape[:2]

        char_pts = page["char_pts"]
        bg_pts = page["bg_pts"]
        # Among non-OOD negatives (72% of neg), 52/72 = 0.7222 -> 52% char, 20% bg of total negatives
        char_prob = 52.0 / 72.0 if self.is_train else 0.70
        if len(char_pts) > 0 and rng.random() < char_prob:
            pick = rng.randint(0, len(char_pts) - 1)
            px, py = int(char_pts[pick, 0]), int(char_pts[pick, 1])
        else:
            pick = rng.randint(0, len(bg_pts) - 1)
            px, py = int(bg_pts[pick, 0]), int(bg_pts[pick, 1])
        min_side = float(min(w_img, h_img))
        span = max(64, int(round(rng.uniform(min_side / 6.0, min_side * 0.55))))
        # Place tap near center with realistic jitter inside [0.22, 0.78] of crop
        cx = px + rng.uniform(-0.24, 0.24) * span
        cy = py + rng.uniform(-0.24, 0.24) * span
        rx0 = int(round(cx - span * 0.5))
        ry0 = int(round(cy - span * 0.5))
        rx1, ry1 = rx0 + span, ry0 + span

        crop_rgb = np.full((span, span, 3), 255, dtype=np.uint8)
        sx0, sy0 = max(0, rx0), max(0, ry0)
        sx1, sy1 = min(w_img, rx1), min(h_img, ry1)
        if sx1 > sx0 and sy1 > sy0:
            crop_rgb[sy0 - ry0:sy1 - ry0, sx0 - rx0:sx1 - rx0] = rgb[sy0:sy1, sx0:sx1]

        crop_rgb = cv2.resize(crop_rgb, (self.out_size, self.out_size), interpolation=cv2.INTER_AREA)
        tx = float(np.clip((px - rx0) * (self.out_size / float(span)), 8.0, self.out_size - 9.0))
        ty = float(np.clip((py - ry0) * (self.out_size / float(span)), 8.0, self.out_size - 9.0))

        if self.is_train:
            # 18% clean-white non-bubble distractor (breaks domain shortcut vs whited-out ZH scanlations)
            if rng.random() < 0.18:
                itx, ity = int(round(tx)), int(round(ty))
                if rng.random() < 0.5:
                    # Bright clean-white background/gutter strip with panel frame edge (NO speech text!)
                    bw_d, bh_d = rng.randint(50, 140), rng.randint(50, 140)
                    x0d = max(0, itx - bw_d // 2)
                    y0d = max(0, ity - bh_d // 2)
                    x1d = min(self.out_size, x0d + bw_d)
                    y1d = min(self.out_size, y0d + bh_d)
                    crop_rgb[y0d:y1d, x0d:x1d] = rng.randint(245, 255)
                    # Draw subtle comic hatching/linework across it so it's clearly illustration/background
                    for _ in range(rng.randint(3, 8)):
                        lx0 = rng.randint(x0d, max(x0d, x1d - 1))
                        ly0 = rng.randint(y0d, max(y0d, y1d - 1))
                        lx1 = rng.randint(0, self.out_size - 1)
                        ly1 = rng.randint(0, self.out_size - 1)
                        cv2.line(crop_rgb, (lx0, ly0), (lx1, ly1), (rng.randint(30, 110),) * 3, rng.randint(1, 2))
                else:
                    # Lift bright highlights gently like clean digital manga pages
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

        zero = np.zeros((self.out_size, self.out_size), dtype=np.uint8)
        return crop_rgb, zero, zero, tx, ty

    def _build_real_crop(self, item: dict, rng: random.Random) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
        rgb = self._read_page_rgb(item["image_path"])
        h_img, w_img = rgb.shape[:2]

        inst_mask = decode_coco_rle(item["balloon_seg"], h_img, w_img)
        if inst_mask.shape != (h_img, w_img):
            inst_mask = cv2.resize(inst_mask, (w_img, h_img), interpolation=cv2.INTER_NEAREST)

        # v2.2: Merge MS92 open white-neck sister chambers (up to 3 hops; black-wall-safe)
        inst_mask, merged_indices, rel_text_segs, non_merged_other_segs = merge_ms92_open_neck_siblings(
            rgb, inst_mask, item, h_img, w_img
        )

        if len(merged_indices) > 1:
            ys, xs = np.where(inst_mask > 0)
            if len(xs) < 16:
                return synthesize_procedural_extreme_sample(self.sc_fonts, self.tc_fonts, rng, self.out_size)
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
                    return synthesize_procedural_extreme_sample(self.sc_fonts, self.tc_fonts, rng, self.out_size)
                x0, x1 = int(xs.min()), int(xs.max()) + 1
                y0, y1 = int(ys.min()), int(ys.max()) + 1
            else:
                x0, x1 = sx_b0 + int(xs.min()), sx_b0 + int(xs.max()) + 1
                y0, y1 = sy_b0 + int(ys.min()), sy_b0 + int(ys.max()) + 1
        bw, bh = max(8, x1 - x0), max(8, y1 - y0)

        # 1. Adaptive framing jitter tuned to Stage-1/Stage-2 runtime crop distribution ([1.15, 2.35], +-0.25)
        scale_mul = rng.uniform(1.15, 2.35) if self.is_train else 1.48
        span = max(32, int(max(bw, bh) * scale_mul))
        cx = (x0 + x1) * 0.5 + (rng.uniform(-0.25, 0.25) * bw if self.is_train else 0.0)
        cy = (y0 + y1) * 0.5 + (rng.uniform(-0.25, 0.25) * bh if self.is_train else 0.0)
        rx0, ry0 = int(round(cx - span * 0.5)), int(round(cy - span * 0.5))
        rx1, ry1 = rx0 + span, ry0 + span

        # 2. v2 Thin-shell GT tightly bounded around target balloon (+-16px; 9x faster morph than full crop!)
        pad_gt = 16
        gx0, gy0 = max(0, x0 - pad_gt), max(0, y0 - pad_gt)
        gx1, gy1 = min(w_img, x1 + pad_gt), min(h_img, y1 + pad_gt)
        sub_gray = cv2.cvtColor(rgb[gy0:gy1, gx0:gx1], cv2.COLOR_RGB2GRAY)
        sub_inst = inst_mask[gy0:gy1, gx0:gx1]

        sub_other = np.zeros((gy1 - gy0, gx1 - gx0), dtype=np.uint8)
        for oseg in non_merged_other_segs:
            om = decode_coco_rle(oseg, h_img, w_img)
            if om.shape == (h_img, w_img):
                sub_other |= om[gy0:gy1, gx0:gx1]
        sub_other &= (1 - sub_inst)

        k3 = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (3, 3))
        k5 = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (5, 5))
        k7 = cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (7, 7))
        ext_dark = ((sub_gray < 145) & (sub_inst == 0)).astype(np.uint8)
        thick_dark_mass = cv2.dilate(cv2.erode(ext_dark, k5), k3)

        dark_ink = (sub_gray < 148).astype(np.uint8)
        dil7 = cv2.dilate(sub_inst, k7)
        dil3 = cv2.dilate(sub_inst, k3)
        # Snap cleanly to outer edge of own black border (k7) on clear sides; tighten to 1px (k3) along thick dark hair; exclude sibling balloons
        own_rim = (((dil7 & (1 - thick_dark_mass)) | dil3) & dark_ink & (1 - sub_other)).astype(np.uint8)
        sub_sticker_gt = np.clip(sub_inst | own_rim, 0, 1).astype(np.uint8)

        dil_own = cv2.dilate(sub_sticker_gt, k5)
        dil_other = cv2.dilate(sub_other, k5) if sub_other.any() else sub_other
        sub_barrier = (((dil_own & dil_other) | (dil_own & thick_dark_mass)) & (1 - sub_sticker_gt)).astype(np.uint8)

        sub_txt = np.zeros((gy1 - gy0, gx1 - gx0), dtype=np.uint8)
        for tseg in rel_text_segs:
            tm = decode_coco_rle(tseg, h_img, w_img)
            if tm.shape == (h_img, w_img):
                sub_txt |= tm[gy0:gy1, gx0:gx1]
        sub_txt &= sub_inst

        crop_rgb = np.full((span, span, 3), 255, dtype=np.uint8)
        crop_gt = np.zeros((span, span), dtype=np.uint8)
        crop_txt = np.zeros((span, span), dtype=np.uint8)
        crop_bar = np.zeros((span, span), dtype=np.uint8)

        sx0, sy0 = max(0, rx0), max(0, ry0)
        sx1, sy1 = min(w_img, rx1), min(h_img, ry1)
        if sx1 > sx0 and sy1 > sy0:
            crop_rgb[sy0 - ry0:sy1 - ry0, sx0 - rx0:sx1 - rx0] = rgb[sy0:sy1, sx0:sx1]
        ix0, iy0 = max(gx0, rx0), max(gy0, ry0)
        ix1, iy1 = min(gx1, rx1), min(gy1, ry1)
        if ix1 > ix0 and iy1 > iy0:
            crop_gt[iy0 - ry0:iy1 - ry0, ix0 - rx0:ix1 - rx0] = sub_sticker_gt[iy0 - gy0:iy1 - gy0, ix0 - gx0:ix1 - gx0]
            crop_txt[iy0 - ry0:iy1 - ry0, ix0 - rx0:ix1 - rx0] = sub_txt[iy0 - gy0:iy1 - gy0, ix0 - gx0:ix1 - gx0]
            crop_bar[iy0 - ry0:iy1 - ry0, ix0 - rx0:ix1 - rx0] = sub_barrier[iy0 - gy0:iy1 - gy0, ix0 - gx0:ix1 - gx0]

        crop_rgb = cv2.resize(crop_rgb, (self.out_size, self.out_size), interpolation=cv2.INTER_AREA)
        crop_gt = (cv2.resize(crop_gt.astype(np.float32), (self.out_size, self.out_size), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
        crop_txt = (cv2.resize(crop_txt.astype(np.float32), (self.out_size, self.out_size), interpolation=cv2.INTER_LINEAR) >= 0.35).astype(np.uint8)
        crop_bar = (cv2.resize(crop_bar.astype(np.float32), (self.out_size, self.out_size), interpolation=cv2.INTER_LINEAR) >= 0.25).astype(np.uint8)
        crop_bar &= (1 - crop_gt)

        # 3. Balanced Chinese scanlation white-out & vertical/horizontal SC/TC re-typesetting (keeps >=42% real JP positives)
        zh_prob = self.force_zh_prob if self.force_zh_prob is not None else (ZH_SCANLATION_RATIO if self.is_train else 0.0)
        if rng.random() < zh_prob:
            crop_rgb, rendered_zh_mask = render_chinese_scanlation_in_crop(
                crop_rgb, crop_gt, crop_txt, self.sc_fonts, self.tc_fonts, rng
            )
            tap_text_mask = rendered_zh_mask if rendered_zh_mask.any() else crop_txt
        else:
            tap_text_mask = crop_txt

        # 4. Hard-case domain augmentations
        apply_hard = self.is_train or (self.force_hard_prob is not None and self.force_hard_prob > 0)
        if apply_hard:
            p_break = self.force_hard_prob if self.force_hard_prob is not None else 0.45
            p_color = self.force_hard_prob if self.force_hard_prob is not None else 0.40

            # 4a. Artist line-break erasure (45%)
            if rng.random() < p_break:
                contours, _ = cv2.findContours(crop_gt, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_NONE)
                if contours:
                    cnt = max(contours, key=len)
                    if len(cnt) > 24:
                        for _ in range(rng.randint(1, 3)):
                            idx_pt = rng.randint(0, len(cnt) - 1)
                            px, py = int(cnt[idx_pt][0][0]), int(cnt[idx_pt][0][1])
                            r_erase = rng.randint(4, 18)
                            col = (rng.randint(238, 255),) * 3
                            cv2.circle(crop_rgb, (px, py), r_erase, col, -1)

            # 4b. Color tint & translucent colored gutter bar crossing (40%)
            if rng.random() < p_color:
                tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(190, 250)], dtype=np.float32)
                crop_rgb = np.clip(crop_rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
                if rng.random() < 0.70:
                    bar_y = rng.randint(20, self.out_size - 48)
                    bar_h = rng.randint(12, 38)
                    bar_col = np.array([rng.randint(140, 235), rng.randint(25, 110), rng.randint(25, 115)], dtype=np.float32)
                    alpha_b = rng.uniform(0.28, 0.56)
                    region = crop_rgb[bar_y:bar_y + bar_h].astype(np.float32)
                    crop_rgb[bar_y:bar_y + bar_h] = np.clip(region * (1.0 - alpha_b) + bar_col * alpha_b, 0, 255).astype(np.uint8)

            # 4c. v2 FIX: Inverted dark thought-bubble ONLY inside eroded interior (keeps white page outside white!)
            if self.is_train and rng.random() < 0.15:
                inner_inv = cv2.erode(crop_gt, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (3, 3)))
                if inner_inv.any():
                    crop_rgb = np.where(inner_inv[:, :, None] > 0, (255 - crop_rgb), crop_rgb)

            # 4d. JPEG Q40..Q75 compression artifacts (40% train)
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
                tap_text_mask = np.fliplr(tap_text_mask).copy()
                crop_bar = np.fliplr(crop_bar).copy()

        return crop_rgb, crop_gt, tap_text_mask, crop_bar

    def get_sample_components(self, idx: int) -> Tuple[np.ndarray, np.ndarray, np.ndarray, float, float, bool]:
        """Returns (rgb, gt, inter_barrier, tx, ty, is_neg)."""
        crop_rgb, crop_gt, crop_bar, tx, ty, _tx2, _ty2, _has_pair, is_neg = self._get_sample_with_optional_pair(idx, allow_pair=False)
        return crop_rgb, crop_gt, crop_bar, tx, ty, is_neg

    def _get_sample_with_optional_pair(
        self, idx: int, allow_pair: bool
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, float, float, float, float, bool, bool]:
        """Returns (rgb, gt, inter_barrier, tx, ty, tx2, ty2, has_pair, is_neg)."""
        rng = random if self.is_train else random.Random(SEED * 1009 + idx)

        if self.only_neg or (self.neg_ratio > 0.0 and (self.pages or self.only_ood_neg) and rng.random() < self.neg_ratio):
            rgb, zero_gt, zero_bar, tx, ty = self._build_hard_negative_crop(idx, rng)
            return rgb, zero_gt, zero_bar, tx, ty, tx, ty, False, True

        if self.is_train and rng.random() < PROCEDURAL_RATIO_OF_POS:
            crop_rgb, crop_gt, tap_text_mask, crop_bar = synthesize_procedural_extreme_sample(
                self.sc_fonts, self.tc_fonts, rng, self.out_size
            )
        else:
            item = self.samples[rng.randint(0, len(self.samples) - 1)] if self.is_train else self.samples[idx % len(self.samples)]
            crop_rgb, crop_gt, tap_text_mask, crop_bar = self._build_real_crop(item, rng)

        if allow_pair and self.dual_tap_pair_ratio > 0.0 and rng.random() < self.dual_tap_pair_ratio:
            (tx, ty), (tx2, ty2) = sample_two_extreme_taps(crop_gt, tap_text_mask, rng, self.out_size)
            return crop_rgb, crop_gt, crop_bar, tx, ty, tx2, ty2, True, False

        eroded_fg = cv2.erode(crop_gt, np.ones((5, 5), np.uint8))
        fg_mask = eroded_fg if eroded_fg.any() else crop_gt
        text_inside = (tap_text_mask > 0) & (fg_mask > 0)

        if text_inside.any() and rng.random() < 0.70:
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

        return crop_rgb, crop_gt, crop_bar, tx, ty, tx, ty, False, False

    def __getitem__(self, idx: int) -> Any:
        want_pair = (self.dual_tap_pair_ratio > 0.0)
        crop_rgb, crop_gt, crop_bar, tx, ty, tx2, ty2, has_pair, is_neg = self._get_sample_with_optional_pair(
            idx, allow_pair=want_pair
        )
        rgb_chw = crop_rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        tap_map = compute_hybrid_cavity_tap_map_256(crop_rgb, tx, ty, self.grid_x, self.grid_y)
        inp = np.empty((4, self.out_size, self.out_size), dtype=np.float32)
        inp[0:3] = rgb_chw
        inp[3] = tap_map
        target = crop_gt[None, :, :].astype(np.float32)
        barrier = crop_bar[None, :, :].astype(np.float32)
        neg_flag = np.float32(1.0 if is_neg else 0.0)

        if want_pair:
            if has_pair:
                tap_map_b = compute_hybrid_cavity_tap_map_256(crop_rgb, tx2, ty2, self.grid_x, self.grid_y)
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
                torch.from_numpy(barrier),
                torch.tensor(neg_flag, dtype=torch.float32),
            )

        if self.return_tap_xy:
            return (
                torch.from_numpy(inp),
                torch.from_numpy(target),
                torch.from_numpy(barrier),
                torch.tensor(neg_flag, dtype=torch.float32),
                torch.tensor([tx, ty], dtype=torch.float32),
            )

        return (
            torch.from_numpy(inp),
            torch.from_numpy(target),
            torch.from_numpy(barrier),
            torch.tensor(neg_flag, dtype=torch.float32),
        )


class TapConsistencyValDataset(Dataset):
    """
    200-sample deterministic validation benchmark for extreme opposite-end tap invariance:
      - First 100 samples: real Manga109/MS92 val balloons prioritized by large span / multi-chamber merges.
      - Next 100 samples: synthetic 2-4 chamber `conjoined_chain` bubbles (55% with 1-2px touching distractor).
    """
    def __init__(
        self,
        val_samples: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        n_real: int = 100,
        n_synth: int = 100,
        out_size: int = OUT_SIZE,
    ):
        self.sc_fonts = sc_fonts
        self.tc_fonts = tc_fonts
        self.out_size = out_size
        # Prioritize larger / multi-chamber candidate balloons from val_samples
        ranked = sorted(
            val_samples,
            key=lambda it: (max(float(it["bbox"][2]), float(it["bbox"][3])) * (1.3 if len(it.get("other_balloon_segs", [])) > 0 else 1.0)),
            reverse=True,
        )
        # Stride across top 40% large/adjacent balloons for diverse book coverage
        top_pool = ranked[: max(n_real, min(len(ranked), n_real * 4))]
        stride = max(1, len(top_pool) // max(1, n_real))
        self.real_items = top_pool[::stride][:n_real] if top_pool else []
        self.n_real = len(self.real_items)
        self.n_synth = n_synth
        self.helper_ds = MangaBubbleV2Dataset(
            self.real_items, [], sc_fonts, tc_fonts, is_train=False, force_zh_prob=0.35, force_hard_prob=0.20, neg_ratio=0.0, out_size=out_size
        )

    def __len__(self) -> int:
        return self.n_real + self.n_synth

    def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
        rng = random.Random(SEED * 3001 + idx)
        if idx < self.n_real:
            crop_rgb, crop_gt, tap_text_mask, _crop_bar = self.helper_ds._build_real_crop(self.real_items[idx], rng)
        else:
            crop_rgb, crop_gt, tap_text_mask, _crop_bar = synthesize_procedural_extreme_sample(
                self.sc_fonts, self.tc_fonts, rng, self.out_size, force_style="conjoined_chain"
            )
        (tx_a, ty_a), (tx_b, ty_b) = sample_two_extreme_taps(crop_gt, tap_text_mask, rng, self.out_size)
        rgb_chw = crop_rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        tap_a = compute_hybrid_cavity_tap_map_256(crop_rgb, tx_a, ty_a, _GRID_X_256, _GRID_Y_256)
        tap_b = compute_hybrid_cavity_tap_map_256(crop_rgb, tx_b, ty_b, _GRID_X_256, _GRID_Y_256)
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


# ------------------------------------------------------------------------------
# 7. Multi-Task v2 Loss + Classic Flood Baseline + Fast Guided Filter
# ------------------------------------------------------------------------------

def bubble_v2_multitask_loss_per_sample(
    logits: torch.Tensor,
    aux_boundary_logits: torch.Tensor,
    targets: torch.Tensor,
    inter_barrier: torch.Tensor,
    is_neg: torch.Tensor,
) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
    """
    Returns (per_sample_main_loss [B], per_sample_neg_peak [B], probs [B,1,H,W]):
      - Main loss per sample: 0.35 * weighted_BCE + pos_mask * (0.35 * SoftDice + 0.16 * MainBoundaryDice + 0.04 * AuxDice) + 0.04 * AuxBCE
      - Smooth negative peak error per sample: 0.6 * max^2 + 0.4 * top32_mean^2
    """
    with torch.no_grad():
        dil = F.max_pool2d(targets, kernel_size=3, stride=1, padding=1)
        ero = -F.max_pool2d(-targets, kernel_size=3, stride=1, padding=1)
        boundary_3x3 = (dil - ero).clamp(0.0, 1.0)
        neg_4d = is_neg.view(-1, 1, 1, 1)
        weights = 1.0 + 3.0 * boundary_3x3 + 6.0 * inter_barrier + 0.8 * neg_4d

    bce_map = F.binary_cross_entropy_with_logits(logits, targets, weight=weights, reduction="none")
    bce_per = bce_map.mean(dim=(1, 2, 3))
    probs = torch.sigmoid(logits)

    pos_mask = 1.0 - is_neg
    inter = (probs * targets).sum(dim=(1, 2, 3))
    denom = probs.sum(dim=(1, 2, 3)) + targets.sum(dim=(1, 2, 3)) + 1.0
    dice_per = 1.0 - (2.0 * inter + 1.0) / denom

    pred_bd = (F.max_pool2d(probs, 3, 1, 1) - (-F.max_pool2d(-probs, 3, 1, 1))).clamp(0.0, 1.0)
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

    flat_probs = probs.flatten(1)
    peak_max = flat_probs.amax(dim=1)
    top32_mean = flat_probs.topk(32, dim=1).values.mean(dim=1)
    neg_err_per = 0.6 * (peak_max ** 2) + 0.4 * (top32_mean ** 2)
    return main_per, neg_err_per, probs


def bubble_v2_multitask_loss(
    logits: torch.Tensor,
    aux_boundary_logits: torch.Tensor,
    targets: torch.Tensor,
    inter_barrier: torch.Tensor,
    is_neg: torch.Tensor,
    neg_peak_weight: float = 0.085,
) -> torch.Tensor:
    main_per, neg_err_per, _ = bubble_v2_multitask_loss_per_sample(
        logits, aux_boundary_logits, targets, inter_barrier, is_neg
    )
    neg_count = is_neg.sum()
    neg_peak_penalty = (is_neg * neg_err_per).sum() / neg_count.clamp_min(1.0) if neg_count > 0 else neg_err_per.mean() * 0.0
    return main_per.mean() + float(neg_peak_weight) * neg_peak_penalty


def bubble_v2_dual_view_loss(
    logits_a: torch.Tensor,
    aux_a: torch.Tensor,
    logits_b_pair: Optional[torch.Tensor],
    aux_b_pair: Optional[torch.Tensor],
    pair_idx: torch.Tensor,
    targets: torch.Tensor,
    inter_barrier: torch.Tensor,
    is_neg: torch.Tensor,
    neg_peak_weight: float = 0.085,
) -> torch.Tensor:
    """
    v2.2 Dual-View Extreme-Tap Consistency Loss:
      - Unpaired samples: L_a
      - Paired positive samples (55% of positives):
        0.5 * (L_a + L_b) + 0.25 * SoftDice(P_a, P_b) + 0.10 * L1(P_a, P_b)
      - Plus batch-wide smooth negative peak penalty on negative samples.
    """
    main_a, neg_err_a, probs_a = bubble_v2_multitask_loss_per_sample(
        logits_a, aux_a, targets, inter_barrier, is_neg
    )
    combined = main_a.float().clone()
    if logits_b_pair is not None and aux_b_pair is not None and pair_idx.numel() > 0:
        main_b, _neg_b, probs_b = bubble_v2_multitask_loss_per_sample(
            logits_b_pair,
            aux_b_pair,
            targets[pair_idx],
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
        combined[pair_idx] = pair_loss

    neg_count = is_neg.sum().float()
    neg_peak_penalty = (is_neg.float() * neg_err_a.float()).sum() / neg_count.clamp_min(1.0) if neg_count > 0 else neg_err_a.float().mean() * 0.0
    return combined.mean() + float(neg_peak_weight) * neg_peak_penalty


def classic_flood_baseline(rgb: np.ndarray, tx: float, ty: float) -> np.ndarray:
    gray = cv2.cvtColor(rgb, cv2.COLOR_RGB2GRAY)
    h, w = gray.shape
    bright = (gray >= 175).astype(np.uint8)
    sx, sy = int(np.clip(round(tx), 0, w - 1)), int(np.clip(round(ty), 0, h - 1))
    if bright[sy, sx] == 0:
        found = False
        for rad in range(1, 13):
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
    dil = cv2.dilate(filled, cv2.getStructuringElement(cv2.MORPH_ELLIPSE, (5, 5)))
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
# 8. Exact .mabm v2 Export + Disk Reload + Bit-Exact Reference Forward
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


def load_mabm_v2_from_disk(path: Path) -> Tuple[np.ndarray, np.ndarray, int]:
    raw = path.read_bytes()
    assert len(raw) == MABM_FILE_BYTES, f"Invalid .mabm v2 size: {len(raw)} != {MABM_FILE_BYTES}"
    magic, ver, arch, inp_sz, w_cnt, b_cnt, crc = struct.unpack("<4sIIIIII", raw[:28])
    assert magic == b"MABM" and ver == MABM_VERSION and arch == MABM_ARCH_ID and inp_sz == OUT_SIZE, (
        f"Invalid .mabm v2 header: magic={magic!r} ver={ver} arch={arch} inp={inp_sz}"
    )
    assert w_cnt == MABM_WEIGHT_COUNT and b_cnt == MABM_BIAS_COUNT, (
        f"Unexpected v2 counts: w={w_cnt} b={b_cnt}"
    )
    payload = raw[64:]
    actual_crc = zlib.crc32(payload) & 0xFFFFFFFF
    assert actual_crc == crc, f"CRC mismatch: 0x{actual_crc:08x} != 0x{crc:08x}"
    w_bytes = w_cnt * 2
    weights_u16 = np.frombuffer(payload[:w_bytes], dtype="<u2")
    biases_f32 = np.frombuffer(payload[w_bytes:], dtype="<f4").copy()
    return unpack_fp16_u16_array(weights_u16), biases_f32, crc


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


def run_mabm_v2_disk_reference_forward(mabm_path: Path, inp_4x256x256: np.ndarray) -> np.ndarray:
    """Replays exact 10-stage / 33-conv BubbleMicroUNet v2 strictly from disk-reloaded FP16->FP32 .mabm."""
    weights, biases, _ = load_mabm_v2_from_disk(mabm_path)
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

    # 1. enc0 (256)
    e0w, e0b = take((16, 4, 3, 3), 16)
    s0 = ds_res(ref_conv2d(inp_4x256x256, e0w, e0b, stride=1, pad=1, groups=1, act="silu"), 16, dilation=1)
    # 2. enc1 (128)
    s1 = ds_res(ds_conv(s0, 16, 24, stride=2), 24, dilation=1)
    # 3. enc2 (64)
    s2 = ds_res(ds_conv(s1, 24, 48, stride=2), 48, dilation=1)
    # 4. enc3 (32)
    s3 = ds_res(ds_conv(s2, 48, 96, stride=2), 96, dilation=1)
    # 5. bot (16): dilation=(2, 4)
    b = ds_res(ds_res(ds_conv(s3, 96, 128, stride=2), 128, dilation=BOT_DILATION_1), 128, dilation=BOT_DILATION_2)
    # 6..8. decoder
    u3 = ds_conv(np.concatenate([ref_bilinear_up2x(b), s3], axis=0), 224, 96, stride=1)
    u2 = ds_conv(np.concatenate([ref_bilinear_up2x(u3), s2], axis=0), 144, 48, stride=1)
    u1 = ds_conv(np.concatenate([ref_bilinear_up2x(u2), s1], axis=0), 72, 24, stride=1)
    # 9. refine256
    up0 = ref_bilinear_up2x(u1)
    rpw, rpb = take((24, 44, 1, 1), 24)
    r = ref_conv2d(np.concatenate([up0, s0, inp_4x256x256], axis=0), rpw, rpb, stride=1, pad=0, groups=1, act="silu")
    feat256 = ds_res(ds_res(r, 24, dilation=1), 24, dilation=1)
    # 10. head
    hw, hb = take((1, 24, 1, 1), 1)
    prob = ref_conv2d(feat256, hw, hb, stride=1, pad=0, groups=1, act="sigmoid")
    assert wi == len(weights) and bi == len(biases), f"Cursor mismatch: {wi}/{len(weights)}, {bi}/{len(biases)}"
    return prob[0]


def build_analytic_golden_input_v2() -> np.ndarray:
    """
    Pure analytic 256x256x4 v2.2 fixture (ZERO OpenCV antialiasing dependency!)
    with hybrid cavity-aware tap prior (`compute_hybrid_cavity_tap_map_256`: luma>=192,
    1px whiteCore pre-erosion, 4-conn BFS, 5x5 dilation cavHint, centroid pull 0.45)
    so Python / C++17 / TS reconstruct the exact same input tensor bit-for-bit.
    """
    yy, xx = np.meshgrid(np.arange(256, dtype=np.float32), np.arange(256, dtype=np.float32), indexing="ij")
    canvas = np.full((256, 256, 3), 255, dtype=np.uint8)
    dist2 = ((xx - 128.0) / 72.0) ** 2 + ((yy - 124.0) / 92.0) ** 2
    ring = (dist2 >= 0.94) & (dist2 <= 1.06)
    canvas[ring] = (0, 0, 0)
    strokes = (
        (((xx >= 106) & (xx <= 114)) | ((xx >= 138) & (xx <= 146)))
        & (yy >= 74) & (yy <= 172)
        & (((yy.astype(np.int32) - 74) % 14) < 10)
    )
    canvas[strokes] = (20, 20, 20)
    tap = compute_hybrid_cavity_tap_map_256(canvas, 128.0, 124.0, xx, yy)
    inp = np.zeros((4, 256, 256), dtype=np.float32)
    inp[0:3] = canvas.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
    inp[3] = tap
    return inp


def export_mabm_v2_and_golden(model: BubbleMicroUNetV2, out_mabm: Path, out_golden: Path) -> Dict[str, Any]:
    raw = model.module if hasattr(model, "module") else model
    raw.eval()

    w_list: List[np.ndarray] = []
    b_list: List[np.ndarray] = []

    def emit_conv_bn(conv: nn.Conv2d, bn: nn.BatchNorm2d) -> None:
        wf, bf = fold_conv_bn(conv, bn)
        w_list.append(wf.astype(np.float16).ravel())
        b_list.append(bf.astype(np.float32).ravel())

    def emit_ds(blk: nn.Module) -> None:
        emit_conv_bn(blk.dw, blk.dw_bn)
        emit_conv_bn(blk.pw, blk.pw_bn)

    # Exact sequential order matching run_mabm_v2_disk_reference_forward / C++17 / TS:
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
    emit_ds(raw.bot1_res)
    emit_ds(raw.bot2_res)
    # 6..8. decoder
    emit_ds(raw.dec3)
    emit_ds(raw.dec2)
    emit_ds(raw.dec1)
    # 9. refine256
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
    assert all_w_fp16.size == MABM_WEIGHT_COUNT, f"Unexpected weight count: {all_w_fp16.size} != {MABM_WEIGHT_COUNT}"
    assert all_b_fp32.size == MABM_BIAS_COUNT, f"Unexpected bias count: {all_b_fp32.size} != {MABM_BIAS_COUNT}"

    payload = all_w_fp16.astype("<f2").tobytes() + all_b_fp32.astype("<f4").tobytes()
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    header = struct.pack(
        "<4sIIIIII36x",
        b"MABM",
        MABM_VERSION,
        MABM_ARCH_ID,
        OUT_SIZE,
        all_w_fp16.size,
        all_b_fp32.size,
        crc,
    )
    assert len(header) == 64
    out_mabm.write_bytes(header + payload)
    assert out_mabm.stat().st_size == MABM_FILE_BYTES, f"Size mismatch: {out_mabm.stat().st_size} != {MABM_FILE_BYTES}"
    print(f"[OK] Wrote {out_mabm} ({out_mabm.stat().st_size:,} bytes, v{MABM_VERSION}/arch{MABM_ARCH_ID}, CRC32=0x{crc:08x})", flush=True)

    # Disk-reload bit-exact reference forward
    analytic_inp = build_analytic_golden_input_v2()
    prob_disk_ref = run_mabm_v2_disk_reference_forward(out_mabm, analytic_inp)

    with torch.no_grad():
        dev = next(raw.parameters()).device
        prob_pt = torch.sigmoid(raw(torch.from_numpy(analytic_inp[None]).to(dev)))[0, 0].cpu().numpy()
    max_fp16_drift = float(np.max(np.abs(prob_disk_ref - prob_pt)))
    mean_fp16_drift = float(np.mean(np.abs(prob_disk_ref - prob_pt)))
    print(f"[CHECK] FP16 disk-reload vs PyTorch FP32: max_abs={max_fp16_drift:.6f}, mean_abs={mean_fp16_drift:.6f}", flush=True)

    grid16 = np.floor(prob_disk_ref[8::16, 8::16] * 255.0 + 0.5).astype(int).tolist()

    gy, gx = np.meshgrid(np.arange(64, dtype=np.float32), np.arange(64, dtype=np.float32), indexing="ij")
    gf_dist2 = ((gx - 32.0) / 18.0) ** 2 + ((gy - 32.0) / 22.0) ** 2
    gf_guide = np.where((gf_dist2 >= 0.85) & (gf_dist2 <= 1.15), 0.05, 0.96).astype(np.float32)
    gf_prob = np.clip(1.0 - (gf_dist2 - 0.75) * 1.1, 0.0, 1.0).astype(np.float32)
    gf_out = fast_guided_filter_ref(gf_guide, gf_prob, r=4, eps=1e-3)
    gf_grid8 = gf_out[4::8, 4::8].astype(int).tolist()

    golden = {
        "schemaVersion": 2,
        "modelFile": out_mabm.name,
        "modelBytes": MABM_FILE_BYTES,
        "version": MABM_VERSION,
        "arch": MABM_ARCH_ID,
        "weightCount": MABM_WEIGHT_COUNT,
        "biasCount": MABM_BIAS_COUNT,
        "crc32Hex": f"{crc:08x}",
        "upsampleRule": "src = clamp((dst + 0.5) * 0.5 - 0.5, 0, H - 1)",
        "botDilations": [BOT_DILATION_1, BOT_DILATION_2],
        "tapRule": "0.28*exp(-d2Tap/(2*14^2)) + 0.42*exp(-d2Eff/(2*56^2)) + 0.30*cavHint(luma>=192,1pxErode,5x5Dilate,pull=0.45)",
        "fp16ReloadMaxAbsDriftVsFp32": round(max_fp16_drift, 6),
        "fixture": {
            "kind": "analytic_oval_strokes_v2_2",
            "inputSize": 256,
            "ellipseCenter": [128, 124],
            "ellipseAxes": [72, 92],
            "ringDist2Range": [0.94, 1.06],
            "strokeColumns": [[106, 114], [138, 146]],
            "strokeYRange": [74, 172],
            "strokeDashPeriod": 14,
            "strokeDashOn": 10,
            "strokeValue": 20,
            "tapSeed": [128.0, 124.0],
            "sigmaNear": TAP_SIGMA_NEAR,
            "sigmaFar": TAP_SIGMA_FAR,
            "weightNear": TAP_WEIGHT_NEAR,
            "weightFar": TAP_WEIGHT_FAR,
            "weightCav": TAP_WEIGHT_CAV,
            "cavPullAlpha": CAV_PULL_ALPHA,
            "cavWhiteLumaMin": CAV_WHITE_LUMA_MIN,
            "expectedGrid16x16U8": grid16,
            "expectedForegroundArea": int((prob_disk_ref >= 0.5).sum()),
        },
        "guidedFilterFixture": {
            "size": 64,
            "r": 4,
            "eps": 1e-3,
            "expectedGrid8x8U8": gf_grid8,
        },
    }
    out_golden.write_text(json.dumps(golden, indent=2) + "\n", encoding="utf-8")
    print(f"[OK] Wrote bit-exact FP16-reloaded v2 golden vector {out_golden}", flush=True)
    return {
        "crc32Hex": f"{crc:08x}",
        "fp16_max_abs_drift": max_fp16_drift,
        "fp16_mean_abs_drift": mean_fp16_drift,
        "golden_fg_area": int((prob_disk_ref >= 0.5).sum()),
    }


def run_preflight_architecture_selftest(device: torch.device) -> None:
    """2-second preflight check before downloading 3.3 GB datasets: verifies v2.2 topology, 221,508 B export, anti-leakage ch4 & R5 Stage-3."""
    print("==> [PREFLIGHT] Verifying BubbleMicroUNetV2.2 33-op (bot d=2,4) & 221,508 B export/reload...", flush=True)
    m = BubbleMicroUNetV2().to(device)
    x = torch.randn(2, 4, 256, 256, device=device)
    xb = torch.randn(1, 4, 256, 256, device=device)
    logits, aux = m(x, return_aux=True)
    logits_b, aux_b = m(xb, return_aux=True)
    assert logits.shape == (2, 1, 256, 256) and aux.shape == (2, 1, 256, 256)
    tgt = (torch.rand(2, 1, 256, 256, device=device) > 0.5).float()
    bar = (torch.rand(2, 1, 256, 256, device=device) > 0.9).float()
    neg = torch.tensor([0.0, 1.0], device=device)
    pair_idx = torch.tensor([0], dtype=torch.long, device=device)
    loss = bubble_v2_dual_view_loss(logits, aux, logits_b, aux_b, pair_idx, tgt, bar, neg)
    loss.backward()
    tmp_m = TMP_DIR / "_preflight_test.mabm"
    tmp_g = TMP_DIR / "_preflight_test.json"
    info = export_mabm_v2_and_golden(m, tmp_m, tmp_g)
    tmp_m.unlink(missing_ok=True)
    tmp_g.unlink(missing_ok=True)
    assert info["fp16_max_abs_drift"] < 0.02, f"Unexpected FP16 preflight drift: {info}"

    # Verify Channel-4 Patch #2: 45-deg diagonal tight pair separated by 2px antialiased black line MUST NOT leak cavHint!
    diag_rgb = np.full((OUT_SIZE, OUT_SIZE, 3), 230, dtype=np.uint8)
    b1_m = np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)
    b2_m = np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)
    cv2.ellipse(b1_m, (158, 98), (52, 52), 0, 0, 360, 1, -1)
    cv2.ellipse(b2_m, (98, 158), (52, 52), 0, 0, 360, 1, -1)
    diag_rgb[b2_m > 0] = (255, 255, 255)
    cv2.ellipse(diag_rgb, (98, 158), (52, 52), 0, 0, 360, (10, 10, 10), 2, cv2.LINE_AA)
    diag_rgb[b1_m > 0] = (255, 255, 255)
    cv2.ellipse(diag_rgb, (158, 98), (52, 52), 0, 0, 360, (10, 10, 10), 2, cv2.LINE_AA)
    _ch4, valid_c, cav_h, _ce_x, _ce_y = compute_hybrid_cavity_tap_map_256(diag_rgb, 158.0, 98.0, return_debug=True)
    assert valid_c is True, "Primary bubble cavity should be valid"
    # Check deep interior of second bubble (bottom-left) has ZERO cavHint leakage!
    b2_inner = cv2.erode(b2_m & (1 - b1_m), np.ones((9, 9), dtype=np.uint8))
    leak_px = int((cav_h & b2_inner).sum())
    assert leak_px == 0, f"Channel-4 cavHint leaked {leak_px} px across 2px 45-deg black wall!"

    # Verify merge_ms92_open_neck_siblings: merges open white neck, NEVER merges across 2px black border!
    m_open = np.full((256, 256, 3), 255, dtype=np.uint8)
    m_a = np.zeros((256, 256), dtype=np.uint8)
    m_b = np.zeros((256, 256), dtype=np.uint8)
    m_c = np.zeros((256, 256), dtype=np.uint8)
    m_a[60:140, 40:110] = 1
    m_b[60:140, 111:180] = 1  # open white neck touching m_a
    m_c[60:140, 182:240] = 1  # separated by 2px black wall at x=180..181
    m_open[:, 180:182] = (10, 10, 10)
    def _to_poly_seg(mask_bin: np.ndarray) -> List[List[float]]:
        cnts, _ = cv2.findContours(mask_bin, cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_SIMPLE)
        return [cnts[0].reshape(-1).astype(float).tolist()]
    fake_balloons = [
        {"bbox": [40.0, 60.0, 70.0, 80.0], "segmentation": _to_poly_seg(m_a)},
        {"bbox": [111.0, 60.0, 69.0, 80.0], "segmentation": _to_poly_seg(m_b)},
        {"bbox": [182.0, 60.0, 58.0, 80.0], "segmentation": _to_poly_seg(m_c)},
    ]
    fake_item = {"balloon_idx": 0, "page_balloons": fake_balloons, "page_texts": [], "text_segs": [], "other_balloon_segs": []}
    merged_m, merged_ids, _rt, _ro = merge_ms92_open_neck_siblings(m_open, m_a, fake_item, 256, 256)
    assert merged_ids == {0, 1}, f"Expected open-neck merge {{0, 1}} excluding black-wall 2, got {merged_ids}"
    assert len(_ro) == 1, f"Expected non-merged neighbor [2] kept as barrier, got {len(_ro)}"

    # Verify OOD emblem synthesizer (N1/N2/N3), R5 Stage-3 6-gate checker & evaluate_neg_ood_loader before 3.3 GB download
    pf_rng = random.Random(SEED + 77)
    for fam in ("typhoon_smiley", "clock_gauge", "eye_or_collar"):
        img_e, tx_e, ty_e = synthesize_ood_emblem_negative_256(pf_rng, OUT_SIZE, force_family=fam, apply_domain_aug=True)
        assert img_e.shape == (OUT_SIZE, OUT_SIZE, 3) and img_e.dtype == np.uint8
        assert 8.0 <= tx_e <= OUT_SIZE - 9.0 and 8.0 <= ty_e <= OUT_SIZE - 9.0
    yy, xx = np.mgrid[0:OUT_SIZE, 0:OUT_SIZE]
    disc = (((xx - 128.0) ** 2 + (yy - 128.0) ** 2) <= 42.0 ** 2).astype(np.float32) * 0.92
    assert passes_stage3_six_gates(disc, 128.0, 128.0) is True
    assert passes_stage3_six_gates(np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.float32), 128.0, 128.0) is False
    d2 = (xx - 128.0) ** 2 + (yy - 128.0) ** 2
    ring = ((d2 <= 42.0 ** 2) & (d2 >= 36.0 ** 2)).astype(np.float32) * 0.92
    assert passes_stage3_six_gates(ring, 128.0, 89.0) is False

    # Verify R5 spiky burst exemption: realistic 24-spike manga burst (raw compactness ~0.10 < 0.12,
    # r=3 shaved core compactness ~0.74 >= 0.22) passes, while thin sieve mesh fails!
    burst_bin = np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)
    cv2.ellipse(burst_bin, (128, 128), (44, 52), 0, 0, 360, 1, -1)
    for si in range(24):
        ang = (si / 24.0) * 2.0 * math.pi
        ca, sa = math.cos(ang), math.sin(ang)
        bx_s, by_s = 128.0 + ca * 42.0, 128.0 + sa * 50.0
        tx_s, ty_s = 128.0 + ca * 66.0, 128.0 + sa * 74.0
        px_p, py_p = -sa * 2.5, ca * 2.5
        tri = np.array([
            [int(round(bx_s + px_p)), int(round(by_s + py_p))],
            [int(round(bx_s - px_p)), int(round(by_s - py_p))],
            [int(round(tx_s)), int(round(ty_s))],
        ], dtype=np.int32)
        cv2.fillPoly(burst_bin, [tri], 1)
    assert passes_stage3_six_gates(burst_bin.astype(np.float32) * 0.92, 128.0, 128.0) is True, "R5 spiky burst should pass!"
    # Open thin comb (2px spine + 2px prongs: preFillSolidity=1.0, compactness<0.08, r=3 shave -> 0px) MUST fail R5!
    sieve_bin = np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)
    sieve_bin[88:168, 127:129] = 1
    for sy_i in range(88, 168, 6):
        sieve_bin[sy_i:sy_i + 2, 88:168] = 1
    assert passes_stage3_six_gates(sieve_bin.astype(np.float32) * 0.92, 128.0, 128.0) is False, "Thin open comb/sieve must fail R5!"

    pf_ood_ds = MangaBubbleV2Dataset([], [], [], [], is_train=False, epoch_length=4, only_ood_neg=True, return_tap_xy=True)
    pf_ood_loader = DataLoader(pf_ood_ds, batch_size=4, shuffle=False, num_workers=0)
    pf_ood_max, pf_ood_fp05, pf_ood_s3 = evaluate_neg_ood_loader(m, pf_ood_loader, device)
    assert 0.0 <= pf_ood_max <= 1.0 and 0.0 <= pf_ood_fp05 <= 1.0 and 0.0 <= pf_ood_s3 <= 1.0
    print(f"    [OK] Preflight passed! exact {MABM_FILE_BYTES:,} B, drift={info['fp16_max_abs_drift']:.6f}, 45-deg anti-leak + MS92 merge + R5 burst verified", flush=True)


# ------------------------------------------------------------------------------
# 9. Evaluation (Pos mIoU + 3x3 Boundary F1 + Hard-Neg Peak Prob) & 24-Row Gallery
# ------------------------------------------------------------------------------

@torch.no_grad()
def evaluate_pos_loader(model: nn.Module, loader: DataLoader, device: torch.device) -> Tuple[float, float, float]:
    """Returns (mean_iou, mean_3x3_bf1, empty_collapse_rate)."""
    model.eval()
    ious: List[float] = []
    bf1s: List[float] = []
    empties: List[float] = []
    for inp, tgt, _bar, _neg in loader:
        inp = inp.to(device, non_blocking=True)
        tgt = tgt.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)
        probs = (torch.sigmoid(logits) >= 0.5).float()
        pred_area = probs.sum(dim=(1, 2, 3))
        empties.extend((pred_area < 32.0).float().cpu().tolist())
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
            m.momentum = None  # exact cumulative average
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
    """Returns (mean_max_prob_neg, fp_rate_at_0.5)."""
    model.eval()
    max_probs: List[float] = []
    for inp, _tgt, _bar, _neg in loader:
        inp = inp.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp)
        probs = torch.sigmoid(logits)
        peaks = probs.amax(dim=(1, 2, 3))
        max_probs.extend(peaks.cpu().tolist())
    arr = np.array(max_probs, dtype=np.float32)
    return float(arr.mean()), float((arr >= 0.5).mean())


def passes_stage3_six_gates(prob_256: np.ndarray, tx: float, ty: float) -> bool:
    """
    Exact Python twin of C++17 (`extractTightBubbleBoundsWithBarrier256`) and Web TS Stage-3 six-gate check (v4.4.2 R5):
      - prob >= 0.5, find nearest foreground pixel within 22px of (tx, ty)
      - 4-connected component -> fillHoles (4-connected exterior flood)
      - Gate 1: filledArea >= 320
      - Gate 2: preFillSolidity = rawPreFillArea / filledArea >= 0.68
      - Gate 3: meanProb >= 0.62
      - Gate 4: highConfRatio (prob >= 0.75) >= 0.40
      - Gate 5: fillToBox >= minFillToBox (0.24 if filledArea>=2400 && meanProb>=0.70 && preFillSolidity>=0.76 else 0.34)
      - Gate 6: compactness >= 0.12 OR spiky-burst r=3 shaved core exemption
                (filledArea>=640 && preFillSolidity>=0.75 && meanProb>=0.68 && shavedArea>=240 && coreCompactness>=0.22)
    """
    h, w = prob_256.shape
    bin50 = (prob_256 >= 0.5).astype(np.uint8)
    if not bin50.any():
        return False

    itx = max(0, min(w - 1, int(math.floor(float(tx) + 0.5))))
    ity = max(0, min(h - 1, int(math.floor(float(ty) + 0.5))))
    y0 = max(0, ity - 22)
    y1 = min(h, ity + 23)
    x0 = max(0, itx - 22)
    x1 = min(w, itx + 23)
    sub = bin50[y0:y1, x0:x1]
    sy, sx = np.where(sub > 0)
    if len(sx) == 0:
        return False
    dy = (sy + y0) - ity
    dx = (sx + x0) - itx
    d2 = dx * dx + dy * dy
    best_i = int(np.argmin(d2))
    if int(d2[best_i]) > 22 * 22:
        return False
    seed_x = int(sx[best_i] + x0)
    seed_y = int(sy[best_i] + y0)

    num_labels, labels = cv2.connectedComponents(bin50, connectivity=4)
    seed_lbl = int(labels[seed_y, seed_x])
    if seed_lbl <= 0:
        return False
    comp = (labels == seed_lbl).astype(np.uint8)
    raw_pre_fill_area = int(comp.sum())
    if raw_pre_fill_area < 320:
        return False

    inv = (1 - comp).astype(np.uint8)
    pad_inv = np.pad(inv, ((1, 1), (1, 1)), mode="constant", constant_values=1)
    _, ext_labels = cv2.connectedComponents(pad_inv, connectivity=4)
    ext_lbl = int(ext_labels[0, 0])
    filled = (ext_labels[1:-1, 1:-1] != ext_lbl).astype(np.uint8)

    filled_area = int(filled.sum())
    if filled_area < 320:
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
    probs_in = prob_256[filled > 0]
    mean_prob = float(probs_in.mean())
    high_conf_ratio = float((probs_in >= 0.75).mean())
    fill_to_box = float(filled_area) / float(max(1, box_w * box_h))
    compactness = (4.0 * math.pi * float(filled_area)) / float(perim * perim)

    if pre_fill_solidity < 0.68 or mean_prob < 0.62 or high_conf_ratio < 0.40:
        return False

    min_fill_to_box = 0.24 if (filled_area >= 2400 and mean_prob >= 0.70 and pre_fill_solidity >= 0.76) else 0.34
    if fill_to_box < min_fill_to_box:
        return False

    if compactness >= 0.12:
        return True

    # R5 spiky-burst r=3 (dist2Ext >= 9.0) shaved-core compactness exemption
    if filled_area >= 640 and pre_fill_solidity >= 0.75 and mean_prob >= 0.68:
        pad_f = np.pad(filled, ((1, 1), (1, 1)), mode="constant", constant_values=0)
        dist_ext = cv2.distanceTransform(pad_f, cv2.DIST_L2, cv2.DIST_MASK_PRECISE)[1:-1, 1:-1]
        # Exact integer squared distance >= 9.0 corresponds to Euclidean distance >= 3.0 (next lower is sqrt(8)=2.8284)
        shaved = ((filled > 0) & (dist_ext >= 2.95)).astype(np.uint8)
        shaved_area = int(shaved.sum())
        if shaved_area >= 240:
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
        tap_xy = batch[4].numpy() if len(batch) >= 5 else None
        tap_maps = inp[:, 3].numpy()
        inp_dev = inp.to(device, non_blocking=True)
        with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
            logits = model(inp_dev)
        probs = torch.sigmoid(logits)[:, 0].cpu().numpy()
        for bi in range(probs.shape[0]):
            p256 = probs[bi]
            max_probs.append(float(p256.max()))
            if tap_xy is not None:
                tx, ty = float(tap_xy[bi, 0]), float(tap_xy[bi, 1])
            else:
                flat_idx = int(np.argmax(tap_maps[bi]))
                ty_i, tx_i = divmod(flat_idx, p256.shape[1])
                tx, ty = float(tx_i), float(ty_i)
            stage3_fps.append(1.0 if passes_stage3_six_gates(p256, tx, ty) else 0.0)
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
            la = model(inp_a)
            lb = model(inp_b)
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


def generate_val_cutout_gallery_v2(
    mabm_path: Path,
    val_jp_ds: MangaBubbleV2Dataset,
    val_zh_ds: MangaBubbleV2Dataset,
    val_hard_ds: MangaBubbleV2Dataset,
    val_neg_ds: MangaBubbleV2Dataset,
    sc_fonts: List[Path],
    tc_fonts: List[Path],
    out_png: Path,
) -> Dict[str, float]:
    """
    26-row visual inspection gallery using ACTUAL disk-reloaded bubble_micro_unet_v2.mabm weights:
      - 6 real JP val balloons
      - 4 hard JP/dark-hair/gap/color balloons
      - 6 ZH scanlation val balloons
      - 4 synthetic targeted stress rows (rect narration, touching pair, black bg, wedge corner)
      - 4 hard negative character face/hair/clothes rejection rows
      - 2 OOD emblem negative rows (N1 typhoon chibi smiley + N2/N3 clock/anime-eye)
    """
    rows: List[Tuple[str, np.ndarray, np.ndarray, float, float, bool]] = []
    for i in range(6):
        rgb, gt, _bar, tx, ty, is_neg = val_jp_ds.get_sample_components(i * 37 + 3)
        rows.append((f"JP-{i+1:02d}", rgb, gt, tx, ty, is_neg))
    for i in range(4):
        rgb, gt, _bar, tx, ty, is_neg = val_hard_ds.get_sample_components(i * 41 + 11)
        rows.append((f"JP-Hard-{i+1:02d}", rgb, gt, tx, ty, is_neg))
    for i in range(6):
        rgb, gt, _bar, tx, ty, is_neg = val_zh_ds.get_sample_components(i * 29 + 5)
        rows.append((f"ZH-Scan-{i+1:02d}", rgb, gt, tx, ty, is_neg))

    synth_rng = random.Random(SEED + 2026)
    # 2 paired tap-invariance rows on the SAME conjoined multi-chamber bubble
    conj_rgb, conj_gt, conj_txt, _conj_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, synth_rng, OUT_SIZE, force_style="conjoined_chain", force_bg="halftone"
    )
    (c_txa, c_tya), (c_txb, c_tyb) = sample_two_extreme_taps(conj_gt, conj_txt, synth_rng, OUT_SIZE)
    rows.append(("Synth-Conj-TapA", conj_rgb, conj_gt, c_txa, c_tya, False))
    rows.append(("Synth-Conj-TapB", conj_rgb, conj_gt, c_txb, c_tyb, False))

    for tag, st, bg in (
        ("Synth-Rect", "rect_narration", "halftone"),
        ("Synth-Touch", "touching_pair", "speedlines"),
        ("Synth-BlackBg", "thin_tail", "pure_black"),
        ("Synth-Wedge", "wedge_corner", "halftone"),
    ):
        rgb, gt, txt, _bar = synthesize_procedural_extreme_sample(sc_fonts, tc_fonts, synth_rng, OUT_SIZE, force_style=st, force_bg=bg)
        ys, xs = np.where((txt > 0) & (gt > 0))
        if len(xs) == 0:
            ys, xs = np.where(gt > 0)
        tx, ty = float(xs.mean()) if len(xs) else 128.0, float(ys.mean()) if len(ys) else 128.0
        rows.append((tag, rgb, gt, tx, ty, False))

    for i in range(4):
        rgb, gt, _bar, tx, ty, is_neg = val_neg_ds.get_sample_components(i * 17 + 2)
        rows.append((f"NEG-Char-{i+1:02d}", rgb, gt, tx, ty, True))

    ood_rng = random.Random(SEED + 4410)
    zero_gt = np.zeros((OUT_SIZE, OUT_SIZE), dtype=np.uint8)
    for tag, fam in (("NEG-Emblem-01", "typhoon_smiley"), ("NEG-Emblem-02", "clock_gauge")):
        rgb_e, tx_e, ty_e = synthesize_ood_emblem_negative_256(ood_rng, OUT_SIZE, force_family=fam, apply_domain_aug=True)
        rows.append((tag, rgb_e, zero_gt, tx_e, ty_e, True))

    yy, xx = np.meshgrid(np.arange(OUT_SIZE, dtype=np.float32), np.arange(OUT_SIZE, dtype=np.float32), indexing="ij")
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
        "3. BubbleMicroUNet v2 (.mabm)",
        "4. Guided-Filter Cutout",
    ]
    for ci, title in enumerate(col_titles):
        x = pad + ci * (tile_sz + pad) + 4
        cv2.putText(canvas, title, (x, 23), cv2.FONT_HERSHEY_SIMPLEX, 0.50, (25, 25, 30), 1, cv2.LINE_AA)

    classic_ious: List[float] = []
    unet_ious: List[float] = []
    neg_peaks: List[float] = []

    for r_idx, (tag, rgb, gt, tx, ty, is_neg) in enumerate(rows):
        tap_map = compute_hybrid_cavity_tap_map_256(rgb, tx, ty, xx, yy)
        inp = np.zeros((4, OUT_SIZE, OUT_SIZE), dtype=np.float32)
        inp[0:3] = rgb.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
        inp[3] = tap_map

        prob = run_mabm_v2_disk_reference_forward(mabm_path, inp)
        # BT.709 guide luma matching v2 C++ & TS
        guide = (0.2126 * rgb[:, :, 0] + 0.7152 * rgb[:, :, 1] + 0.0722 * rgb[:, :, 2]).astype(np.float32) / 255.0
        snapped_u8 = fast_guided_filter_ref(guide, prob, r=4, eps=1e-3)
        classic_bin = classic_flood_baseline(rgb, tx, ty)

        c1 = rgb.copy()
        itx, ity = int(round(tx)), int(round(ty))
        cv2.drawMarker(c1, (itx, ity), (235, 30, 30), cv2.MARKER_CROSS, 18, 2, cv2.LINE_AA)
        c2 = composite_on_checker(rgb, classic_bin * 255)
        heat = cv2.applyColorMap(np.clip(prob * 255.0, 0, 255).astype(np.uint8), cv2.COLORMAP_TURBO)
        c3 = cv2.cvtColor(heat, cv2.COLOR_BGR2RGB)
        c4 = composite_on_checker(rgb, snapped_u8)

        if is_neg:
            pk = float(prob.max())
            neg_peaks.append(pk)
            label_txt = f"{tag} | NEG REJECT max_prob={pk:.4f} (cutout_px={(snapped_u8 >= 128).sum()})"
            label_col = (20, 120, 40) if pk < 0.25 else (195, 30, 30)
        else:
            pred_bin = (snapped_u8 >= 128).astype(np.uint8)
            u_iou = float((pred_bin & gt).sum()) / float(max(1, (pred_bin | gt).sum()))
            c_iou = float((classic_bin & gt).sum()) / float(max(1, (classic_bin | gt).sum()))
            unet_ious.append(u_iou)
            classic_ious.append(c_iou)
            label_txt = f"{tag} | Classic IoU={c_iou:.3f} -> UNet-v2+GF IoU={u_iou:.3f}"
            label_col = (20, 20, 24)

        y_top = header_h + r_idx * (tile_sz + 24 + pad)
        cv2.putText(canvas, label_txt, (pad + 2, y_top + 16), cv2.FONT_HERSHEY_SIMPLEX, 0.48, label_col, 1, cv2.LINE_AA)
        for ci, img_tile in enumerate((c1, c2, c3, c4)):
            x_left = pad + ci * (tile_sz + pad)
            resized = cv2.resize(img_tile, (tile_sz, tile_sz), interpolation=cv2.INTER_AREA)
            canvas[y_top + 22:y_top + 22 + tile_sz, x_left:x_left + tile_sz] = resized
            cv2.rectangle(canvas, (x_left, y_top + 22), (x_left + tile_sz - 1, y_top + 22 + tile_sz - 1), (180, 182, 190), 1)

    cv2.imwrite(str(out_png), cv2.cvtColor(canvas, cv2.COLOR_RGB2BGR))
    print(
        f"[OK] Saved {n_rows}-row v2 inspection gallery {out_png} ({out_png.stat().st_size:,} B) | "
        f"pos Classic={np.mean(classic_ious):.4f} -> UNet-v2+GF={np.mean(unet_ious):.4f} | "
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
# 10. Main Training Orchestrator (L4/A100/T4 Auto-Batch + AMP + Warmup + EMA)
# ------------------------------------------------------------------------------

def seed_worker(worker_id: int) -> None:
    cv2.setNumThreads(1)
    wseed = (torch.initial_seed() + worker_id * 9973) % (2**32)
    random.seed(wseed)
    np.random.seed(wseed)


def resolve_batch_size(device: torch.device) -> int:
    env_bs = os.environ.get("MA_BATCH_SIZE", "").strip()
    if env_bs:
        return int(env_bs)
    if device.type == "cuda":
        vram_gb = torch.cuda.get_device_properties(0).total_memory / (1024 ** 3)
        if vram_gb >= 35.0:
            return 96  # A100 40GB sweet spot for dual-view 256x256 consistency training
        if vram_gb >= 20.0:
            return 64  # NVIDIA L4 24GB safe budget for dual-view (~1.45x activations)
        return 48      # Safe for T4 16GB VRAM
    return 32


def maybe_load_init_weights(base_model: BubbleMicroUNetV2, device: torch.device) -> Optional[str]:
    """Optional warm-start hook via MA_INIT_PT or MA_INIT_MABM (empty by default -> clean from-scratch training)."""
    init_pt = os.environ.get("MA_INIT_PT", "").strip()
    if init_pt:
        p = Path(init_pt)
        if not p.is_file():
            raise FileNotFoundError(f"MA_INIT_PT not found: {p}")
        state = torch.load(p, map_location=device, weights_only=True)
        base_model.load_state_dict(state, strict=True)
        print(f"==> [INIT-WARM] Loaded MA_INIT_PT state_dict from {p}", flush=True)
        return f"pt:{p.name}"
    init_mabm = os.environ.get("MA_INIT_MABM", "").strip()
    if init_mabm:
        p = Path(init_mabm)
        if not p.is_file():
            raise FileNotFoundError(f"MA_INIT_MABM not found: {p}")
        raw = p.read_bytes()
        if len(raw) != MABM_FILE_BYTES:
            raise ValueError(f"Invalid MA_INIT_MABM size: {len(raw)} != {MABM_FILE_BYTES}")
        magic, ver, arch, inp_sz, w_cnt, b_cnt, _crc = struct.unpack("<4sIIIIII", raw[:28])
        if magic != b"MABM" or ver != MABM_VERSION or arch != MABM_ARCH_ID or w_cnt != MABM_WEIGHT_COUNT or b_cnt != MABM_BIAS_COUNT:
            raise ValueError(f"Incompatible MA_INIT_MABM header: {magic!r} v{ver}/a{arch}")
        w_all = np.frombuffer(raw[64:64 + w_cnt * 2], dtype="<f2").astype(np.float32)
        b_all = np.frombuffer(raw[64 + w_cnt * 2:], dtype="<f4")
        w_off = 0
        b_off = 0
        with torch.no_grad():
            for name, mod in base_model.named_modules():
                if isinstance(mod, nn.Conv2d):
                    if name == "aux_head":
                        continue
                    w_n = mod.weight.numel()
                    b_n = mod.out_channels
                    mod.weight.copy_(torch.from_numpy(w_all[w_off:w_off + w_n]).view_as(mod.weight).to(device))
                    w_off += w_n
                    if mod.bias is not None:
                        mod.bias.copy_(torch.from_numpy(b_all[b_off:b_off + b_n]).to(device))
                        b_off += b_n
                    else:
                        # Store fused bias into paired BatchNorm immediately following this conv
                        pass
                elif isinstance(mod, nn.BatchNorm2d):
                    b_n = mod.num_features
                    mod.weight.fill_(1.0)
                    mod.bias.copy_(torch.from_numpy(b_all[b_off:b_off + b_n]).to(device))
                    mod.running_mean.zero_()
                    mod.running_var.fill_(1.0)
                    b_off += b_n
        assert w_off == w_cnt and b_off == b_cnt, f"MA_INIT_MABM offset mismatch: w={w_off}/{w_cnt}, b={b_off}/{b_cnt}"
        print(f"==> [INIT-WARM] Loaded fused conv/BN weights from MA_INIT_MABM {p}", flush=True)
        return f"mabm:{p.name}"
    return None


def run_local_selftest_only() -> int:
    """Fast (<5s) local CPU verification of topology, OOD emblem synthesizer, short exclamation & Stage-3 6-gate."""
    device = torch.device("cpu")
    run_preflight_architecture_selftest(device)

    rng = random.Random(SEED + 77)
    for fam in ("typhoon_smiley", "clock_gauge", "eye_or_collar"):
        img, tx, ty = synthesize_ood_emblem_negative_256(rng, OUT_SIZE, force_family=fam, apply_domain_aug=True)
        assert img.shape == (OUT_SIZE, OUT_SIZE, 3) and img.dtype == np.uint8
        assert 8.0 <= tx <= OUT_SIZE - 9.0 and 8.0 <= ty <= OUT_SIZE - 9.0

    # Verify short_round_exclamation works with any available local system CJK font or graceful fallback
    sys_fonts: List[Path] = []
    for root in (Path("/usr/share/fonts"), Path("/usr/local/share/fonts")):
        if root.exists():
            for ext in ("*.otf", "*.ttf", "*.ttc"):
                for p in root.rglob(ext):
                    sys_fonts.append(p)
                    if len(sys_fonts) >= 2:
                        break
    if sys_fonts:
        rgb_s, gt_s, txt_s, bar_s = synthesize_procedural_extreme_sample(
            sys_fonts, sys_fonts, rng, OUT_SIZE, force_style="short_round_exclamation", force_bg="halftone"
        )
        assert rgb_s.shape == (OUT_SIZE, OUT_SIZE, 3) and gt_s.sum() > 2000
        rgb_c, gt_c, txt_c, bar_c = synthesize_procedural_extreme_sample(
            sys_fonts, sys_fonts, rng, OUT_SIZE, force_style="conjoined_chain", force_bg="halftone"
        )
        assert rgb_c.shape == (OUT_SIZE, OUT_SIZE, 3) and gt_c.sum() > 2000
        (ta_x, ta_y), (tb_x, tb_y) = sample_two_extreme_taps(gt_c, txt_c, rng, OUT_SIZE)
        assert math.hypot(ta_x - tb_x, ta_y - tb_y) > 20.0, "Extreme taps should separate across conjoined chain"

    # Verify dataset only_ood_neg mode yields deterministic 300-sample OOD batches with exact tap_xy
    ood_ds = MangaBubbleV2Dataset([], [], sys_fonts, sys_fonts, is_train=False, epoch_length=8, only_ood_neg=True, return_tap_xy=True)
    inp0, tgt0, bar0, neg0, xy0 = ood_ds[0]
    assert inp0.shape == (4, OUT_SIZE, OUT_SIZE) and float(tgt0.sum()) == 0.0 and float(neg0.item()) == 1.0 and xy0.shape == (2,)
    print("[OK] Local selftest passed (v2.2 preflight + 45-deg anti-leak + MS92 open-neck + conjoined_chain + R5 Stage-3)!", flush=True)
    return 0


def main() -> int:
    if "--selftest-only" in sys.argv[1:]:
        return run_local_selftest_only()
    t_all = time.time()
    n_gpu = torch.cuda.device_count()
    device = torch.device("cuda" if n_gpu > 0 else "cpu")
    batch_size = resolve_batch_size(device)
    print(f"==> [INIT] BubbleMicroUNet v2 Trainer | PyTorch {torch.__version__}, GPUs={n_gpu}, device={device}, batch={batch_size}", flush=True)
    for gi in range(n_gpu):
        props = torch.cuda.get_device_properties(gi)
        print(f"    GPU[{gi}]: {props.name} ({props.total_memory / (1024**3):.1f} GiB VRAM)", flush=True)

    # 2-second preflight check BEFORE spending time downloading datasets
    run_preflight_architecture_selftest(device)

    hf_token = load_hf_token()
    sc_fonts, tc_fonts = prepare_verified_chinese_fonts()
    # Quick font-backed check of paired short_round_exclamation synthesizer before 3.3 GB dataset download
    _pf_sr_rng = random.Random(SEED + 314)
    _sr_rgb, _sr_gt, _sr_txt, _sr_bar = synthesize_procedural_extreme_sample(
        sc_fonts, tc_fonts, _pf_sr_rng, OUT_SIZE, force_style="short_round_exclamation", force_bg="halftone"
    )
    assert _sr_rgb.shape == (OUT_SIZE, OUT_SIZE, 3) and int(_sr_gt.sum()) > 1500 and int(_sr_txt.sum()) > 10, (
        f"short_round_exclamation preflight failed: gt={int(_sr_gt.sum())}, txt={int(_sr_txt.sum())}"
    )
    print(f"    [OK] short_round_exclamation preflight passed (gt={int(_sr_gt.sum())}px, txt={int(_sr_txt.sum())}px)", flush=True)
    train_samples, val_samples, train_pages, val_pages, data_stats = prepare_manga109_and_ms92(hf_token)

    train_ds = MangaBubbleV2Dataset(
        train_samples, train_pages, sc_fonts, tc_fonts,
        is_train=True, epoch_length=SAMPLES_PER_EPOCH, neg_ratio=NEG_SAMPLE_RATIO,
        dual_tap_pair_ratio=DUAL_TAP_PAIR_RATIO,
    )
    val_jp_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(800, len(val_samples)), force_zh_prob=0.0, force_hard_prob=0.0, neg_ratio=0.0,
    )
    val_zh_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(800, len(val_samples)), force_zh_prob=1.0, force_hard_prob=0.35, neg_ratio=0.0,
    )
    val_hard_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(600, len(val_samples)), force_zh_prob=0.5, force_hard_prob=0.90, neg_ratio=0.0,
    )
    val_neg_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=min(500, max(200, len(val_pages) * 2)), only_neg=True,
    )
    val_neg_ood_ds = MangaBubbleV2Dataset(
        val_samples, val_pages, sc_fonts, tc_fonts,
        is_train=False, epoch_length=300, only_neg=True, only_ood_neg=True, return_tap_xy=True,
    )
    val_tap_cons_ds = TapConsistencyValDataset(
        val_samples, sc_fonts, tc_fonts, n_real=100, n_synth=100, out_size=OUT_SIZE,
    )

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

    base_model = BubbleMicroUNetV2().to(device)
    init_source = maybe_load_init_weights(base_model, device)
    ema_model = copy.deepcopy(base_model).eval()
    for p in ema_model.parameters():
        p.requires_grad_(False)

    model: nn.Module = nn.DataParallel(base_model) if n_gpu > 1 else base_model
    optimizer = torch.optim.AdamW(model.parameters(), lr=LR, weight_decay=1e-4)
    total_steps = EPOCHS * len(train_loader)
    warmup_steps = max(1, len(train_loader))  # 1-epoch linear warmup for 33-op residual U-Net

    def lr_lambda(step: int) -> float:
        if step < warmup_steps:
            return float(step + 1) / float(warmup_steps)
        prog = float(step - warmup_steps) / float(max(1, total_steps - warmup_steps))
        return 0.02 + 0.98 * 0.5 * (1.0 + math.cos(math.pi * min(1.0, prog)))

    scheduler = torch.optim.lr_scheduler.LambdaLR(optimizer, lr_lambda)
    scaler = torch.amp.GradScaler("cuda", enabled=(device.type == "cuda"))

    best_score = -1.0
    best_state: Optional[dict] = None
    best_metrics_rec: Dict[str, Any] = {}
    history: List[dict] = []
    global_step = 0

    print(
        f"==> [TRAIN] Starting v2.2 clean from-scratch {EPOCHS} epochs x {SAMPLES_PER_EPOCH:,} samples "
        f"(batch={batch_size}, lr={LR}, neg={NEG_SAMPLE_RATIO:.0%}, dual_tap={DUAL_TAP_PAIR_RATIO:.0%}, bot_d=({BOT_DILATION_1},{BOT_DILATION_2}))...",
        flush=True,
    )
    for epoch in range(1, EPOCHS + 1):
        t_ep = time.time()
        model.train()
        running_loss = 0.0
        steps = 0
        # Curriculum negative peak ramp: 0.015 (ep1) -> 0.085 (ep5..32)
        neg_peak_w = 0.085 * min(1.0, max(0.18, (epoch - 1) / 4.0))
        for inp_a, inp_b, has_pair, tgt, bar, neg_flag in train_loader:
            inp_a = inp_a.to(device, non_blocking=True)
            tgt = tgt.to(device, non_blocking=True)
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
                loss = bubble_v2_dual_view_loss(
                    logits_a, aux_a, logits_b, aux_b, pair_idx_dev, tgt, bar, neg_flag, neg_peak_weight=neg_peak_w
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

        if epoch % 2 == 0 or epoch == EPOCHS or epoch == 1:
            jp_iou, jp_bf1, jp_empty = evaluate_pos_loader(ema_model, val_jp_loader, device)
            zh_iou, zh_bf1, zh_empty = evaluate_pos_loader(ema_model, val_zh_loader, device)
            hd_iou, hd_bf1, hd_empty = evaluate_pos_loader(ema_model, val_hard_loader, device)
            neg_mean_max, neg_fp05 = evaluate_neg_loader(ema_model, val_neg_loader, device)
            neg_ood_max, neg_ood_fp05, neg_ood_s3_fp = evaluate_neg_ood_loader(ema_model, val_neg_ood_loader, device)
            tap_cons_iou, tap_cons_gt_iou = evaluate_tap_consistency_loader(ema_model, val_tap_cons_loader, device)

            pos_miou = 0.45 * jp_iou + 0.40 * zh_iou + 0.15 * hd_iou
            pos_bf1 = 0.45 * jp_bf1 + 0.40 * zh_bf1 + 0.15 * hd_bf1
            score = (
                0.36 * pos_miou
                + 0.24 * pos_bf1
                + 0.16 * tap_cons_iou
                + 0.13 * (1.0 - min(1.0, neg_mean_max))
                + 0.11 * (1.0 - min(1.0, 0.5 * neg_ood_max + 0.5 * neg_ood_s3_fp))
            )
            rec = {
                "epoch": epoch,
                "train_loss": round(avg_loss, 5),
                "lr": round(optimizer.param_groups[0]["lr"], 6),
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
                "weighted_score": round(score, 4),
                "epoch_sec": round(ep_sec, 1),
            }
            history.append(rec)
            print(
                f"  Epoch {epoch:02d}/{EPOCHS} ({ep_sec:.1f}s) loss={avg_loss:.4f} | "
                f"pos_mIoU={pos_miou:.4f} (JP={jp_iou:.4f}/e={jp_empty:.3f} ZH={zh_iou:.4f}/e={zh_empty:.3f} Hard={hd_iou:.4f}) "
                f"bF1={pos_bf1:.4f} tapCons={tap_cons_iou:.4f} neg_max={neg_mean_max:.4f} ood_max={neg_ood_max:.4f} ood_s3_fp={neg_ood_s3_fp:.4f} Score={score:.4f}",
                flush=True,
            )
            if score > best_score:
                best_score = score
                best_metrics_rec = dict(rec)
                best_state = copy.deepcopy(ema_model.state_dict())
                torch.save(best_state, WORK_DIR / "best_ema_v2.pt")
        else:
            print(f"  Epoch {epoch:02d}/{EPOCHS} ({ep_sec:.1f}s) loss={avg_loss:.4f}", flush=True)

    assert best_state is not None
    ema_model.load_state_dict(best_state)
    print("==> [BN-RECAL] Recalibrating exact EMA BatchNorm stats over 40 train batches...", flush=True)
    recalibrate_bn_stats(ema_model, train_loader, device, max_batches=40)
    r_jp_iou, r_jp_bf1, r_jp_empty = evaluate_pos_loader(ema_model, val_jp_loader, device)
    r_zh_iou, r_zh_bf1, r_zh_empty = evaluate_pos_loader(ema_model, val_zh_loader, device)
    r_hd_iou, r_hd_bf1, r_hd_empty = evaluate_pos_loader(ema_model, val_hard_loader, device)
    r_neg_max, r_neg_fp05 = evaluate_neg_loader(ema_model, val_neg_loader, device)
    r_ood_max, r_ood_fp05, r_ood_s3_fp = evaluate_neg_ood_loader(ema_model, val_neg_ood_loader, device)
    r_tap_cons, r_tap_cons_gt = evaluate_tap_consistency_loader(ema_model, val_tap_cons_loader, device)
    r_pos_miou = 0.45 * r_jp_iou + 0.40 * r_zh_iou + 0.15 * r_hd_iou
    r_pos_bf1 = 0.45 * r_jp_bf1 + 0.40 * r_zh_bf1 + 0.15 * r_hd_bf1
    r_score = (
        0.36 * r_pos_miou
        + 0.24 * r_pos_bf1
        + 0.16 * r_tap_cons
        + 0.13 * (1.0 - min(1.0, r_neg_max))
        + 0.11 * (1.0 - min(1.0, 0.5 * r_ood_max + 0.5 * r_ood_s3_fp))
    )
    print(
        f"    [BN-RECAL] pos_mIoU={r_pos_miou:.4f} (JP={r_jp_iou:.4f}/e={r_jp_empty:.3f} ZH={r_zh_iou:.4f}/e={r_zh_empty:.3f} Hard={r_hd_iou:.4f}) "
        f"bF1={r_pos_bf1:.4f} tapCons={r_tap_cons:.4f} neg_max={r_neg_max:.4f} ood_max={r_ood_max:.4f} ood_s3_fp={r_ood_s3_fp:.4f} Score={r_score:.4f} (pre-recal={best_score:.4f})",
        flush=True,
    )
    if r_score >= best_score:
        best_score = r_score
        best_metrics_rec = {
            **best_metrics_rec,
            "bn_recalibrated": True,
            "val_jp_miou": round(r_jp_iou, 4),
            "val_jp_bf1": round(r_jp_bf1, 4),
            "val_jp_empty_rate": round(r_jp_empty, 4),
            "val_zh_miou": round(r_zh_iou, 4),
            "val_zh_bf1": round(r_zh_bf1, 4),
            "val_zh_empty_rate": round(r_zh_empty, 4),
            "val_hard_miou": round(r_hd_iou, 4),
            "val_hard_bf1": round(r_hd_bf1, 4),
            "val_hard_empty_rate": round(r_hd_empty, 4),
            "val_pos_miou": round(r_pos_miou, 4),
            "val_pos_bf1": round(r_pos_bf1, 4),
            "val_tap_consistency_iou": round(r_tap_cons, 4),
            "val_tap_consistency_gt_iou": round(r_tap_cons_gt, 4),
            "val_neg_mean_max_prob": round(r_neg_max, 4),
            "val_neg_fp_rate_05": round(r_neg_fp05, 4),
            "val_neg_ood_mean_max_prob": round(r_ood_max, 4),
            "val_neg_ood_fp_rate_05": round(r_ood_fp05, 4),
            "val_neg_ood_stage3_fp_rate": round(r_ood_s3_fp, 4),
            "weighted_score": round(r_score, 4),
        }
        torch.save(ema_model.state_dict(), WORK_DIR / "best_ema_v2.pt")
    else:
        ema_model.load_state_dict(best_state)
    ema_model.eval()

    out_mabm = WORK_DIR / MABM_FILENAME
    out_golden = WORK_DIR / "manga-bubble-mask-golden.json"
    out_gallery = WORK_DIR / "val_cutout_gallery.png"
    out_metrics = WORK_DIR / "train_metrics.json"

    export_info = export_mabm_v2_and_golden(ema_model, out_mabm, out_golden)
    gallery_stats = generate_val_cutout_gallery_v2(
        out_mabm, val_jp_ds, val_zh_ds, val_hard_ds, val_neg_ds, sc_fonts, tc_fonts, out_gallery
    )

    gate_check = {
        "fp16_max_abs_drift_lt_0015": bool(export_info.get("fp16_max_abs_drift", 1.0) < 0.015),
        "pos_miou_ge_0942": bool(best_metrics_rec.get("val_pos_miou", 0.0) >= 0.942),
        "jp_empty_rate_le_0010": bool(best_metrics_rec.get("val_jp_empty_rate", 1.0) <= 0.010),
        "zh_empty_rate_eq_0": bool(best_metrics_rec.get("val_zh_empty_rate", 1.0) == 0.0),
        "tap_consistency_iou_ge_090": bool(best_metrics_rec.get("val_tap_consistency_iou", 0.0) >= 0.90),
        "neg_mean_max_prob_lt_0065": bool(best_metrics_rec.get("val_neg_mean_max_prob", 1.0) < 0.065),
        "neg_ood_stage3_fp_rate_le_0005": bool(best_metrics_rec.get("val_neg_ood_stage3_fp_rate", 1.0) <= 0.005),
    }

    metrics = {
        "model_version": MABM_VERSION,
        "arch_id": MABM_ARCH_ID,
        "mabm_bytes": MABM_FILE_BYTES,
        "completed_at_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "total_elapsed_sec": round(time.time() - t_all, 1),
        "gpus": [torch.cuda.get_device_name(i) for i in range(n_gpu)],
        "init_source": init_source,
        "epochs": EPOCHS,
        "samples_per_epoch": SAMPLES_PER_EPOCH,
        "batch_size": batch_size,
        "neg_sample_ratio": NEG_SAMPLE_RATIO,
        "ood_emblem_ratio_of_neg": OOD_EMBLEM_RATIO_OF_NEG,
        "verified_sc_fonts": [p.name for p in sc_fonts],
        "verified_tc_fonts": [p.name for p in tc_fonts],
        "data_stats": data_stats,
        "best_weighted_score": round(best_score, 4),
        "best_epoch_metrics": best_metrics_rec,
        "gate_check": gate_check,
        "export_info": export_info,
        "gallery_stats": gallery_stats,
        "history": history,
    }
    out_metrics.write_text(json.dumps(metrics, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(
        f"==> [DONE] Total time {metrics['total_elapsed_sec']}s | best={best_metrics_rec} | gates={gate_check}",
        flush=True,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
