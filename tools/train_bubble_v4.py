#!/usr/bin/env python3
"""
MangaAlpha v4.5.0 — BubbleMicroUNet v4 (archId=4, W8A32, S=384, 5-ch Corner-Safe Geodesic,
TinyBottleneckMHSA, 3-Head Sticker + OwnRim + NeckWall) 4-Stage Teacher-Student Distillation
Trainer & Bit-Exact .mabm v2/arch4 Exporter.

Locked 64-byte .mabm header contract (version=2, archId=4, Little-Endian):
  - bytes[0..3]  : b"MABM"
  - bytes[4..7]  : version = 2 (u32 LE)
  - bytes[8..11] : archId = 4 (u32 LE)
  - bytes[12..15]: inputSize = S in {256, 320, 384}, S % 16 == 0 (u32 LE, default 384)
  - bytes[16..19]: weightCount (u32 LE, default 559,148)
  - bytes[20..23]: biasCount (u32 LE, default 4,811)
  - bytes[24..27]: crc32 (IEEE CRC32 over bytes[64..EOF), u32 LE)
  - bytes[28..43]: 8 x u16 LE: c0, c1, c2, c3, cb, nBot, cr, outChannels
                   (default: 20, 32, 64, 128, 320, 3, 24, 3)
  - bytes[44..51]: 4 x u16 LE: inChannels=5, dAttn=64, numHeads=4, quantMode=1
  - bytes[52..55]: scaleCount (u32 LE: biasCount when quantMode==1, 0 when quantMode==0)
  - bytes[56..63]: 8 strictly zero reserved bytes
  - Payload (quantMode==1 W8A32):
      [scales: scaleCount * u16 FP16 LE][weights: weightCount * int8][biases: biasCount * f32 LE]
      Default exact file size: 64 + 4811*2 + 559148*1 + 4811*4 = 588,078 bytes (574.3 KiB).
  - Payload (quantMode==0 FP16):
      [weights: weightCount * u16 FP16 LE][biases: biasCount * f32 LE]

Cleanly imports reusable data, font, synthetic, and metric utilities from
`tools/kaggle_train_bubble_micro_unet.py` without modifying it.
"""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import copy
import ctypes
import functools
import gc
import hashlib
import json
import math
import os
import random
import shutil
import struct
import subprocess
import sys
import tempfile
import time
import zlib
from collections import OrderedDict, deque
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Tuple

os.environ.setdefault("PYTORCH_CUDA_ALLOC_CONF", "expandable_segments:True")

# Ensure sibling module `kaggle_train_bubble_micro_unet` is importable both locally (tools/) and on Colab (/content/).
_THIS_DIR = Path(__file__).resolve().parent
if str(_THIS_DIR) not in sys.path:
    sys.path.insert(0, str(_THIS_DIR))

try:
    import cv2
    import numpy as np
    from PIL import Image
    import torch
    import torch.nn as nn
    import torch.nn.functional as F
    from torch.utils.data import DataLoader, Dataset
    import kaggle_train_bubble_micro_unet as v3

    HAS_ML_DEPS = True
except ImportError as _ml_exc:  # pragma: no cover - stdlib-only controller host path
    HAS_ML_DEPS = False
    _ML_IMPORT_ERROR: Optional[Exception] = _ml_exc
    cv2 = None  # type: ignore[assignment]
    np = None  # type: ignore[assignment]
    Image = None  # type: ignore[assignment]
    torch = None  # type: ignore[assignment]
    nn = None  # type: ignore[assignment]
    F = None  # type: ignore[assignment]
    DataLoader = Any  # type: ignore[misc,assignment]
    Dataset = object  # type: ignore[misc,assignment]
    v3 = None  # type: ignore[assignment]
else:
    _ML_IMPORT_ERROR = None


# ------------------------------------------------------------------------------
# 0. Locked v4 Architecture Constants, Spec & Pure-Python Binary Contract
# ------------------------------------------------------------------------------

SEED = 42
GOLD_VAL_SEED = 20261214

MABM_V4_FILENAME = "bubble_micro_unet_v4.mabm"
MABM_VERSION = 2
MABM_ARCH4_ID = 4
MABM_HEADER_BYTES = 64

ALLOWED_V4_INPUT_SIZES = (256, 320, 384)
ALLOWED_V4_N_BOT = (1, 2, 3, 4)
ALLOWED_V4_OUT_CHANNELS = (1, 2, 3)
ALLOWED_V4_IN_CHANNELS = (5,)
ALLOWED_V4_NUM_HEADS = (1, 2, 4, 8)
ALLOWED_V4_QUANT_MODES = (0, 1)

DEFAULT_V4_INPUT_SIZE = 384
DEFAULT_V4_CHANNELS = (20, 32, 64, 128, 320)
DEFAULT_V4_N_BOT = 3
DEFAULT_V4_CR = 24
DEFAULT_V4_OUT_CHANNELS = 3
DEFAULT_V4_IN_CHANNELS = 5
DEFAULT_V4_D_ATTN = 64
DEFAULT_V4_NUM_HEADS = 4
DEFAULT_V4_QUANT_MODE = 1

DEFAULT_V4_WEIGHT_COUNT = 559148
DEFAULT_V4_BIAS_COUNT = 4811
DEFAULT_V4_SCALE_COUNT = 4811
DEFAULT_V4_FILE_BYTES = 588078

DEFAULT_TEACHER_SIZE = 512
DEFAULT_TEACHER_EPOCHS = 10
DEFAULT_TEACHER_SAMPLES_PER_EPOCH = 6000
DEFAULT_STUDENT_EPOCHS = 36
DEFAULT_QAT_EPOCHS = 4
DEFAULT_STUDENT_SAMPLES_PER_EPOCH = 16000

# 3-Gate Anti-Hallucination Constants
GATE_A_MIN_IOU = 0.82
GATE_A_MIN_AREA_RATIO = 0.78
GATE_A_MAX_AREA_RATIO = 1.28
GATE_A_IGNORE_BAND_RADIUS = 3
GATE_B_MIN_PAIRWISE_IOU = 0.96
GATE_B_SPREAD_THRESH = 0.25
GATE_B_SOFT_WEIGHT_U8 = 51  # round(0.2 * 255) = 51
GATE_C_RIM_PROB_THRESH = 0.60
GATE_C_INK_GRAD_RADIUS = 2

# Gold Val Procedural Quotas (30 + 30 + 30 + 30 = 120)
GOLD_VAL_REAL_PAGES = 16
GOLD_VAL_PROCEDURAL_QUOTAS = (
    ("touch45_aa", 30),
    ("explosion_24spike", 30),
    ("black_bg_uniflash", 30),
    ("open_comb_gap", 30),
)


def _default_v4_work_and_tmp_dirs() -> Tuple[Path, Path]:
    if Path("/kaggle/working").exists():
        return Path("/kaggle/working"), Path("/tmp/mangaalpha_bubble_train_v4")
    if Path("/content").exists():
        return Path("/content/bubble_v4_out"), Path("/content/tmp_ma_bubble_v4")
    return Path("./bubble_v4_out"), Path("/tmp/mangaalpha_bubble_train_v4")


WORK_DIR, TMP_DIR = _default_v4_work_and_tmp_dirs()


def round_half_up(val: float) -> int:
    """Bit-exact C++/Python parity half-up rounding: int(floor(val + 0.5))."""
    return int(math.floor(float(val) + 0.5))


def bot_dilations_for_n_bot_v4(n_bot: int) -> Tuple[int, ...]:
    """Locked v4 bottleneck dilation schedule: (1, 2, 4, 6)[:nBot]."""
    if n_bot not in ALLOWED_V4_N_BOT:
        raise ValueError(f"Unsupported arch4 n_bot={n_bot}; allowed={ALLOWED_V4_N_BOT}")
    return (1, 2, 4, 6)[: int(n_bot)]


def _is_strict_int(val: Any) -> bool:
    return isinstance(val, int) and not isinstance(val, bool)


def validate_arch4_spec(
    input_size: int,
    c0: int,
    c1: int,
    c2: int,
    c3: int,
    cb: int,
    n_bot: int,
    cr: int,
    out_channels: int,
    in_channels: int = DEFAULT_V4_IN_CHANNELS,
    d_attn: int = DEFAULT_V4_D_ATTN,
    num_heads: int = DEFAULT_V4_NUM_HEADS,
    quant_mode: int = DEFAULT_V4_QUANT_MODE,
) -> None:
    if not _is_strict_int(input_size) or input_size not in ALLOWED_V4_INPUT_SIZES or (input_size % 16) != 0:
        raise ValueError(f"Invalid arch4 input_size={input_size}; allowed={ALLOWED_V4_INPUT_SIZES}")
    for name, val in (("c0", c0), ("c1", c1), ("c2", c2), ("c3", c3), ("cb", cb)):
        if not _is_strict_int(val) or val < 8 or val > 768 or (val % 4) != 0:
            raise ValueError(f"Invalid arch4 channel {name}={val}; must be a multiple of 4 in [8, 768]")
    if not _is_strict_int(cr) or cr < 8 or cr > 128 or (cr % 4) != 0:
        raise ValueError(f"Invalid arch4 channel cr={cr}; must be a multiple of 4 in [8, 128]")
    if not _is_strict_int(n_bot) or n_bot not in ALLOWED_V4_N_BOT:
        raise ValueError(f"Invalid arch4 n_bot={n_bot}; allowed={ALLOWED_V4_N_BOT}")
    if not _is_strict_int(out_channels) or out_channels not in ALLOWED_V4_OUT_CHANNELS:
        raise ValueError(f"Invalid arch4 out_channels={out_channels}; allowed={ALLOWED_V4_OUT_CHANNELS}")
    if not _is_strict_int(in_channels) or in_channels not in ALLOWED_V4_IN_CHANNELS:
        raise ValueError(f"Invalid arch4 in_channels={in_channels}; allowed={ALLOWED_V4_IN_CHANNELS}")
    if not _is_strict_int(d_attn) or d_attn < 0:
        raise ValueError(f"Invalid arch4 d_attn={d_attn}")
    if not _is_strict_int(num_heads):
        raise ValueError(f"Invalid arch4 num_heads={num_heads}")
    if d_attn == 0:
        if num_heads != 0:
            raise ValueError(f"Invalid arch4 num_heads={num_heads}; must be 0 when d_attn=0")
    else:
        if d_attn < 16 or d_attn > 128 or (d_attn % 4) != 0:
            raise ValueError(f"Invalid arch4 d_attn={d_attn}; must be 0 or a multiple of 4 in [16, 128]")
        if num_heads not in ALLOWED_V4_NUM_HEADS or (d_attn % num_heads) != 0:
            raise ValueError(
                f"Invalid arch4 num_heads={num_heads} for d_attn={d_attn}; allowed={ALLOWED_V4_NUM_HEADS} dividing d_attn"
            )
    if not _is_strict_int(quant_mode) or quant_mode not in ALLOWED_V4_QUANT_MODES:
        raise ValueError(f"Invalid arch4 quant_mode={quant_mode}; allowed={ALLOWED_V4_QUANT_MODES}")


def compute_arch4_param_counts(
    c0: int = DEFAULT_V4_CHANNELS[0],
    c1: int = DEFAULT_V4_CHANNELS[1],
    c2: int = DEFAULT_V4_CHANNELS[2],
    c3: int = DEFAULT_V4_CHANNELS[3],
    cb: int = DEFAULT_V4_CHANNELS[4],
    n_bot: int = DEFAULT_V4_N_BOT,
    cr: int = DEFAULT_V4_CR,
    out_channels: int = DEFAULT_V4_OUT_CHANNELS,
    in_channels: int = DEFAULT_V4_IN_CHANNELS,
    d_attn: int = DEFAULT_V4_D_ATTN,
    num_heads: int = DEFAULT_V4_NUM_HEADS,
    quant_mode: int = DEFAULT_V4_QUANT_MODE,
) -> Tuple[int, int, int, int]:
    """
    Exact dynamic (weightCount, biasCount, scaleCount, totalFileBytes) for BubbleMicroUNetV4 (version=2, archId=4).
    Default (20,32,64,128,320, nBot=3, cr=24, outCh=3, inCh=5, dAttn=64, heads=4, quant=1)
      => (559148, 4811, 4811, 588078).
    """
    validate_arch4_spec(
        DEFAULT_V4_INPUT_SIZE,
        c0,
        c1,
        c2,
        c3,
        cb,
        n_bot,
        cr,
        out_channels,
        in_channels=in_channels,
        d_attn=d_attn,
        num_heads=num_heads,
        quant_mode=quant_mode,
    )

    def ds_conv_wb(ic: int, oc: int) -> Tuple[int, int]:
        return ic * (9 + oc), ic + oc

    def ds_res_wb(ch: int) -> Tuple[int, int]:
        return ch * (9 + ch), 2 * ch

    w = 0
    b = 0

    # 1. enc0_conv: Conv3x3(inChannels -> c0) + enc0_res: DSRes(c0, d=1)
    w += in_channels * c0 * 9
    b += c0
    dw, db = ds_res_wb(c0)
    w += dw
    b += db

    # 2..4. down1..3 + enc1..3_res
    for ic, oc in ((c0, c1), (c1, c2), (c2, c3)):
        dw, db = ds_conv_wb(ic, oc)
        w += dw
        b += db
        dw, db = ds_res_wb(oc)
        w += dw
        b += db

    # 5. down4 + n_bot * DSRes(cb)
    dw, db = ds_conv_wb(c3, cb)
    w += dw
    b += db
    dw, db = ds_res_wb(cb)
    w += n_bot * dw
    b += n_bot * db

    # 6. TinyBottleneckMHSA (when d_attn > 0): qkv Conv1x1(cb -> 3*d_attn) + proj Conv1x1(d_attn -> cb)
    if d_attn > 0:
        w += cb * (3 * d_attn)
        b += 3 * d_attn
        w += d_attn * cb
        b += cb

    # 7..9. decoder: dec3, dec2, dec1
    for ic, oc in ((cb + c3, c3), (c3 + c2, c2), (c2 + c1, c1)):
        dw, db = ds_conv_wb(ic, oc)
        w += dw
        b += db

    # 10. refine: Conv1x1(c1 + c0 + inChannels -> cr) + DSRes(cr, d=1) + DSRes(cr, d=2)
    w += (c1 + c0 + in_channels) * cr
    b += cr
    dw, db = ds_res_wb(cr)
    w += 2 * dw
    b += 2 * db

    # 11. head: Conv1x1(cr -> outChannels, bias=True)
    w += cr * out_channels
    b += out_channels

    scale_count = b if quant_mode == 1 else 0
    if quant_mode == 1:
        file_bytes = MABM_HEADER_BYTES + scale_count * 2 + w * 1 + b * 4
    else:
        file_bytes = MABM_HEADER_BYTES + w * 2 + b * 4
    return w, b, scale_count, file_bytes


@dataclass(frozen=True)
class Arch4Spec:
    input_size: int = DEFAULT_V4_INPUT_SIZE
    c0: int = DEFAULT_V4_CHANNELS[0]
    c1: int = DEFAULT_V4_CHANNELS[1]
    c2: int = DEFAULT_V4_CHANNELS[2]
    c3: int = DEFAULT_V4_CHANNELS[3]
    cb: int = DEFAULT_V4_CHANNELS[4]
    n_bot: int = DEFAULT_V4_N_BOT
    cr: int = DEFAULT_V4_CR
    out_channels: int = DEFAULT_V4_OUT_CHANNELS
    in_channels: int = DEFAULT_V4_IN_CHANNELS
    d_attn: int = DEFAULT_V4_D_ATTN
    num_heads: int = DEFAULT_V4_NUM_HEADS
    quant_mode: int = DEFAULT_V4_QUANT_MODE

    def __post_init__(self) -> None:
        validate_arch4_spec(
            self.input_size,
            self.c0,
            self.c1,
            self.c2,
            self.c3,
            self.cb,
            self.n_bot,
            self.cr,
            self.out_channels,
            in_channels=self.in_channels,
            d_attn=self.d_attn,
            num_heads=self.num_heads,
            quant_mode=self.quant_mode,
        )

    @property
    def channels(self) -> Tuple[int, int, int, int, int]:
        return (self.c0, self.c1, self.c2, self.c3, self.cb)

    @property
    def bot_dilations(self) -> Tuple[int, ...]:
        return bot_dilations_for_n_bot_v4(self.n_bot)

    @property
    def s_ratio(self) -> float:
        return float(self.input_size) / 256.0

    @property
    def layer_count(self) -> int:
        # 1 (enc0) + 2 (enc0_res) + 3*(2+2) (enc1..3) + 2 (down4) + 2*n_bot + (2 if d_attn>0 else 0)
        # + 3*2 (dec3..1) + 1 (refine_proj) + 4 (refine_res1..2) + 1 (head)
        return 29 + 2 * self.n_bot + (2 if self.d_attn > 0 else 0)

    def param_counts(self) -> Tuple[int, int, int, int]:
        return compute_arch4_param_counts(
            self.c0,
            self.c1,
            self.c2,
            self.c3,
            self.cb,
            self.n_bot,
            self.cr,
            self.out_channels,
            in_channels=self.in_channels,
            d_attn=self.d_attn,
            num_heads=self.num_heads,
            quant_mode=self.quant_mode,
        )

    def to_header_dict(self) -> Dict[str, int]:
        _w, _b, sc, _fb = self.param_counts()
        return {
            "c0": int(self.c0),
            "c1": int(self.c1),
            "c2": int(self.c2),
            "c3": int(self.c3),
            "cb": int(self.cb),
            "nBot": int(self.n_bot),
            "cr": int(self.cr),
            "outChannels": int(self.out_channels),
            "inChannels": int(self.in_channels),
            "dAttn": int(self.d_attn),
            "numHeads": int(self.num_heads),
            "quantMode": int(self.quant_mode),
            "scaleCount": int(sc),
        }


def parse_channels_csv_v4(spec_str: str) -> Tuple[int, int, int, int, int]:
    parts = [p.strip() for p in spec_str.split(",") if p.strip()]
    if len(parts) != 5:
        raise ValueError(f"--channels must have 5 comma-separated multiples of 4 in [8, 768], got: {spec_str!r}")
    vals = tuple(int(p) for p in parts)
    for v in vals:
        if v < 8 or v > 768 or (v % 4) != 0:
            raise ValueError(f"Every channel in --channels must be a multiple of 4 in [8, 768], got: {vals}")
    return vals  # type: ignore[return-value]


def pack_mabm_v4_header(spec: Arch4Spec, weight_count: int, bias_count: int, scale_count: int, crc32_val: int) -> bytes:
    """Pack exact 64-byte Little-Endian .mabm v2/arch4 header with 8 trailing zero bytes."""
    hdr = struct.pack(
        "<4sIIIIII8H4HI8x",
        b"MABM",
        MABM_VERSION,
        MABM_ARCH4_ID,
        int(spec.input_size),
        int(weight_count),
        int(bias_count),
        int(crc32_val) & 0xFFFFFFFF,
        int(spec.c0),
        int(spec.c1),
        int(spec.c2),
        int(spec.c3),
        int(spec.cb),
        int(spec.n_bot),
        int(spec.cr),
        int(spec.out_channels),
        int(spec.in_channels),
        int(spec.d_attn),
        int(spec.num_heads),
        int(spec.quant_mode),
        int(scale_count),
    )
    assert len(hdr) == MABM_HEADER_BYTES
    return hdr


def parse_mabm_v4_header(raw: bytes) -> Tuple[Arch4Spec, int, int, int, int, int]:
    """
    Strictly parse and validate a 64-byte v2/arch4 .mabm header (and verify total length + CRC32 if full file passed).
    Returns: (spec, weight_count, bias_count, scale_count, crc32_val, expected_file_bytes).
    """
    if len(raw) < MABM_HEADER_BYTES:
        raise ValueError(f"Truncated .mabm v4 file: {len(raw)} < {MABM_HEADER_BYTES} bytes")
    magic, ver, arch, inp_sz, w_cnt, b_cnt, crc = struct.unpack("<4sIIIIII", raw[:28])
    if magic != b"MABM" or ver != MABM_VERSION or arch != MABM_ARCH4_ID:
        raise ValueError(f"Invalid .mabm v4 header: magic={magic!r} ver={ver} arch={arch}")
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = struct.unpack("<8H", raw[28:44])
    in_ch, d_attn, num_heads, quant_mode = struct.unpack("<4H", raw[44:52])
    (scale_cnt,) = struct.unpack("<I", raw[52:56])
    if raw[56:64] != b"\x00" * 8:
        raise ValueError("Non-zero reserved bytes in .mabm arch4 header[56..63]")

    spec = Arch4Spec(
        input_size=int(inp_sz),
        c0=int(c0),
        c1=int(c1),
        c2=int(c2),
        c3=int(c3),
        cb=int(cb),
        n_bot=int(n_bot),
        cr=int(cr),
        out_channels=int(out_ch),
        in_channels=int(in_ch),
        d_attn=int(d_attn),
        num_heads=int(num_heads),
        quant_mode=int(quant_mode),
    )
    exp_w, exp_b, exp_sc, exp_bytes = spec.param_counts()
    if w_cnt != exp_w or b_cnt != exp_b or scale_cnt != exp_sc:
        raise ValueError(
            f"Arch4 header count mismatch: got w={w_cnt} b={b_cnt} sc={scale_cnt}, "
            f"expected w={exp_w} b={exp_b} sc={exp_sc}"
        )
    if len(raw) != MABM_HEADER_BYTES:
        if len(raw) != exp_bytes:
            raise ValueError(f"Arch4 file byte mismatch: got {len(raw)}, expected {exp_bytes}")
        actual_crc = zlib.crc32(raw[MABM_HEADER_BYTES:]) & 0xFFFFFFFF
        if actual_crc != crc:
            raise ValueError(f"Arch4 CRC32 mismatch: 0x{actual_crc:08x} != 0x{crc:08x}")
    return spec, exp_w, exp_b, exp_sc, crc, exp_bytes


def pack_fp16_u16_scalar(val: float) -> int:
    """Pack a finite float into IEEE-754 binary16 uint16."""
    clamped = max(-65504.0, min(65504.0, float(val)))
    return struct.unpack("<H", struct.pack("<e", clamped))[0]


def unpack_fp16_u16_scalar(u16: int) -> float:
    """Unpack an IEEE-754 binary16 uint16 to Python float."""
    return struct.unpack("<e", struct.pack("<H", int(u16) & 0xFFFF))[0]


def quantize_per_channel_w8a32_py(rows: Sequence[Sequence[float]]) -> Tuple[List[int], List[List[int]]]:
    """
    Pure-Python reference of exact per-output-channel symmetric W8A32 quantization:
      max_abs = max(max(|row|), 1e-6)
      scale_f16 = max(float16(max_abs / 127.0), float16(1e-6))
      w_q = clip(round(row / float32(scale_f16)), -127, 127)
    Returns (scales_u16, quantized_rows_int8).
    """
    min_scale_u16 = pack_fp16_u16_scalar(1e-6)
    min_scale_f = unpack_fp16_u16_scalar(min_scale_u16)
    scales_u16: List[int] = []
    q_rows: List[List[int]] = []
    for row in rows:
        max_abs = max([abs(float(v)) for v in row] + [1e-6])
        raw_scale = min(65504.0, max_abs / 127.0)
        sc_u16 = pack_fp16_u16_scalar(raw_scale)
        sc_f = unpack_fp16_u16_scalar(sc_u16)
        if not math.isfinite(sc_f) or sc_f < min_scale_f:
            sc_u16 = min_scale_u16
            sc_f = min_scale_f
        scales_u16.append(sc_u16)
        q_row = [max(-127, min(127, int(round(float(v) / sc_f)))) for v in row]
        q_rows.append(q_row)
    return scales_u16, q_rows


def build_2d_sincos_posembed_py(h: int, w: int, d_attn: int) -> List[List[float]]:
    """
    Pure-Python deterministic 2D SinCos PosEmbed [d_attn][h*w] matching C++17 & TinyBottleneckMHSA bit-for-bit:
      qDim = d_attn // 4
      invFreq[k] = exp(-9.21034037 * k / qDim)
      py = y * (24.0 / H), px = x * (24.0 / W)
      [0..qDim)=sin(py*f), [qDim..2*qDim)=cos(py*f), [2*qDim..3*qDim)=sin(px*f), [3*qDim..4*qDim)=cos(px*f)
    """
    if d_attn <= 0 or (d_attn % 4) != 0:
        raise ValueError(f"d_attn must be positive multiple of 4, got {d_attn}")
    q_dim = d_attn // 4
    inv_freq = [math.exp(-9.21034037 * float(k) / float(q_dim)) for k in range(q_dim)]
    n = h * w
    pe: List[List[float]] = [[0.0] * n for _ in range(d_attn)]
    sy = 24.0 / float(h)
    sx = 24.0 / float(w)
    for y in range(h):
        py = float(y) * sy
        for x in range(w):
            px = float(x) * sx
            pos = y * w + x
            for k in range(q_dim):
                f = inv_freq[k]
                pe[k][pos] = math.sin(py * f)
                pe[q_dim + k][pos] = math.cos(py * f)
                pe[2 * q_dim + k][pos] = math.sin(px * f)
                pe[3 * q_dim + k][pos] = math.cos(px * f)
    return pe


def ref_mhsa_attention_py(
    q_in: Sequence[Sequence[float]],
    k_in: Sequence[Sequence[float]],
    v_in: Sequence[Sequence[float]],
    h: int,
    w: int,
    num_heads: int = DEFAULT_V4_NUM_HEADS,
) -> List[List[float]]:
    """
    Pure-Python reference of TinyBottleneckMHSA core attention:
      Q = Q_in + pe, K = K_in + pe, V = V_in (untouched)
      attn = softmax(Q_h^T @ K_h * (1/sqrt(hd)), dim=-1)
      out_h = V_h @ attn^T
    Input/Output layout: [d_attn][h*w].
    """
    d_attn = len(q_in)
    n = h * w
    if d_attn % num_heads != 0 or d_attn % 4 != 0:
        raise ValueError(f"Invalid d_attn={d_attn} / num_heads={num_heads}")
    hd = d_attn // num_heads
    scale = 1.0 / math.sqrt(float(hd))
    pe = build_2d_sincos_posembed_py(h, w, d_attn)
    q = [[float(q_in[c][i]) + pe[c][i] for i in range(n)] for c in range(d_attn)]
    k = [[float(k_in[c][i]) + pe[c][i] for i in range(n)] for c in range(d_attn)]
    v = [[float(v_in[c][i]) for i in range(n)] for c in range(d_attn)]
    out: List[List[float]] = [[0.0] * n for _ in range(d_attn)]
    for hi in range(num_heads):
        c0 = hi * hd
        # scores[i][j] = dot(Q_h[:, i], K_h[:, j]) * scale
        attn_rows: List[List[float]] = []
        for i in range(n):
            row = [sum(q[c0 + d][i] * k[c0 + d][j] for d in range(hd)) * scale for j in range(n)]
            mx = max(row)
            exps = [math.exp(val - mx) for val in row]
            s = sum(exps)
            attn_rows.append([e / s for e in exps])
        # out_h[d][i] = sum_j V_h[d][j] * attn[i][j]
        for d in range(hd):
            vc = v[c0 + d]
            out[c0 + d] = [sum(vc[j] * attn_rows[i][j] for j in range(n)) for i in range(n)]
    return out


def compute_v4_selection_score(
    gold_val_miou: float,
    coarse_val_miou: float,
    val_explosion_rim_recall: float,
    val_black_bg_uniflash_iou: float,
    val_45deg_touching_1to2px_leak: float,
    val_explosion_touching_hair_leak: float,
    val_tap_consistency_iou: float,
    val_neg_ood_stage3_fp_rate: float,
) -> float:
    """
    Composite checkpoint ranking score for `best_ema_v4.pt`:
      - Prioritizes Gold Val mIoU, Coarse Val mIoU, expRim, blkUni, tapCons
      - Penalizes leak45 (px) and hairLeak (fraction)
      - Applies hard step + steep slope penalty whenever val_neg_ood_stage3_fp_rate > 0.005 (0.5%).
    """
    base = (
        0.34 * float(gold_val_miou)
        + 0.14 * float(coarse_val_miou)
        + 0.18 * float(val_explosion_rim_recall)
        + 0.18 * float(val_black_bg_uniflash_iou)
        + 0.16 * float(val_tap_consistency_iou)
    )
    leak45_pen = min(0.25, max(0.0, float(val_45deg_touching_1to2px_leak)) * 0.004)
    hair_pen = min(0.20, max(0.0, float(val_explosion_touching_hair_leak)) * 0.80)
    ood_excess = max(0.0, float(val_neg_ood_stage3_fp_rate) - 0.005)
    ood_pen = (0.15 + 4.0 * ood_excess) if ood_excess > 0.0 else 0.0
    return float(base - leak45_pen - hair_pen - ood_pen)


# ------------------------------------------------------------------------------
# 0b. Channel-0..4 v4 Input Builder + Color-Page Chroma Barrier (`P95(cMag) >= 28`)
#     (Real C++17 Core / Inline C++17 ctypes + Pure-Python Parity)
# ------------------------------------------------------------------------------

_GEODESIC_CH4_CPP_SOURCE = r"""
#if defined(__clang__)
#pragma clang fp contract(off)
#elif defined(__GNUC__)
#pragma GCC optimize("fp-contract=off")
#else
#pragma STDC FP_CONTRACT OFF
#endif

#include <algorithm>
#include <climits>
#include <cmath>
#include <cstdint>
#include <cstring>
#include <vector>

namespace {

constexpr float kPiF = 3.14159265358979323846f;
constexpr float kTapSigmaNear = 14.0f;
constexpr float kTapSigmaFar = 56.0f;
constexpr float kTapWeightNear = 0.28f;
constexpr float kTapWeightFar = 0.42f;
constexpr float kTapWeightCav = 0.30f;
constexpr float kCavPullAlpha = 0.45f;
constexpr int32_t kCavWhiteLumaMin = 192;
constexpr int32_t kColorPageP95ChromaMin = 28;

inline int clampIdx(int v, int lo, int hi) noexcept {
    return (v < lo) ? lo : ((v > hi) ? hi : v);
}

inline float clampF(float v, float lo, float hi) noexcept {
    return (v < lo) ? lo : ((v > hi) ? hi : v);
}

inline int32_t absI32(int32_t v) noexcept {
    return (v < 0) ? -v : v;
}

inline int32_t roundHalfUp(float x) noexcept {
    if (!std::isfinite(x)) return 0;
    if (x <= -2147483520.0f) return INT32_MIN;
    if (x >= 2147483520.0f) return INT32_MAX;
    return static_cast<int32_t>(std::floor(x + 0.5f));
}

inline uint32_t packXY(int32_t x, int32_t y) noexcept {
    return (static_cast<uint32_t>(y) << 16) | static_cast<uint32_t>(x & 0xFFFF);
}
inline int32_t unpackX(uint32_t p) noexcept { return static_cast<int32_t>(p & 0xFFFFu); }
inline int32_t unpackY(uint32_t p) noexcept { return static_cast<int32_t>(p >> 16); }

struct ScratchBuffers {
    std::vector<uint8_t> lumaBuf;
    std::vector<uint8_t> rawDark;
    std::vector<uint8_t> dilBuf;
    std::vector<uint8_t> closedDark;
    std::vector<float> dist;
    std::vector<uint8_t> white;
    std::vector<uint8_t> whiteCore;
    std::vector<uint8_t> compCore;
    std::vector<uint8_t> cavHint;
    std::vector<uint8_t> seen;
    std::vector<uint8_t> candMask;
    std::vector<uint32_t> queue;
    std::vector<int16_t> co;
    std::vector<int16_t> cg;
    std::vector<uint8_t> chromaWall;
    std::vector<uint8_t> rgbaTmp;
};

static void computeFromLumaImpl(
    const uint8_t* luma,
    int S,
    float tapX,
    float tapY,
    float* outCh4,
    ScratchBuffers& sc) {
    const size_t n = static_cast<size_t>(S) * static_cast<size_t>(S);
    sc.rawDark.resize(n);
    sc.dilBuf.resize(n);
    sc.closedDark.resize(n);
    sc.dist.resize(n);

    uint8_t* rawDark = sc.rawDark.data();
    uint8_t* dilBuf = sc.dilBuf.data();
    uint8_t* closedDark = sc.closedDark.data();
    float* dist = sc.dist.data();

    for (size_t i = 0; i < n; ++i) {
        rawDark[i] = static_cast<uint8_t>(255u - luma[i]);
    }

    // Step 1a: 3x3 max-dilate (clamp border) -> dedicated dilBuf (NO float* aliasing!)
    for (int y = 0; y < S; ++y) {
        const int y0 = (y > 0) ? (y - 1) : 0;
        const int y2 = (y + 1 < S) ? (y + 1) : (S - 1);
        const uint8_t* r0 = rawDark + static_cast<size_t>(y0) * S;
        const uint8_t* r1 = rawDark + static_cast<size_t>(y) * S;
        const uint8_t* r2 = rawDark + static_cast<size_t>(y2) * S;
        uint8_t* dstRow = dilBuf + static_cast<size_t>(y) * S;
        for (int x = 0; x < S; ++x) {
            const int x0 = (x > 0) ? (x - 1) : 0;
            const int x2 = (x + 1 < S) ? (x + 1) : (S - 1);
            uint8_t mx = r0[x0];
            mx = std::max(mx, r0[x]);
            mx = std::max(mx, r0[x2]);
            mx = std::max(mx, r1[x0]);
            mx = std::max(mx, r1[x]);
            mx = std::max(mx, r1[x2]);
            mx = std::max(mx, r2[x0]);
            mx = std::max(mx, r2[x]);
            mx = std::max(mx, r2[x2]);
            dstRow[x] = mx;
        }
    }

    // Step 1b: 3x3 min-erode (clamp border) -> mn, blended into closedDark
    for (int y = 0; y < S; ++y) {
        const int y0 = (y > 0) ? (y - 1) : 0;
        const int y2 = (y + 1 < S) ? (y + 1) : (S - 1);
        const uint8_t* d0 = dilBuf + static_cast<size_t>(y0) * S;
        const uint8_t* d1 = dilBuf + static_cast<size_t>(y) * S;
        const uint8_t* d2 = dilBuf + static_cast<size_t>(y2) * S;
        const uint8_t* rdRow = rawDark + static_cast<size_t>(y) * S;
        uint8_t* cdRow = closedDark + static_cast<size_t>(y) * S;
        for (int x = 0; x < S; ++x) {
            const int x0 = (x > 0) ? (x - 1) : 0;
            const int x2 = (x + 1 < S) ? (x + 1) : (S - 1);
            uint8_t mn = d0[x0];
            mn = std::min(mn, d0[x]);
            mn = std::min(mn, d0[x2]);
            mn = std::min(mn, d1[x0]);
            mn = std::min(mn, d1[x]);
            mn = std::min(mn, d1[x2]);
            mn = std::min(mn, d2[x0]);
            mn = std::min(mn, d2[x]);
            mn = std::min(mn, d2[x2]);
            const uint8_t rd = rdRow[x];
            cdRow[x] = (rd > mn)
                ? rd
                : static_cast<uint8_t>((static_cast<uint32_t>(rd) * 179u + static_cast<uint32_t>(mn) * 77u) >> 8);
        }
    }

    // Step 2: Init geodesic distance
    std::fill(dist, dist + n, 1.0e9f);
    const int tx = clampIdx(roundHalfUp(tapX), 0, S - 1);
    const int ty = clampIdx(roundHalfUp(tapY), 0, S - 1);
    dist[static_cast<size_t>(ty) * S + tx] = 0.0f;

    // Step 3: 2 bidirectional passes (TL->BR then BR->TL) with corner-safe diagonal flanks
    constexpr float kBarrierScale = 24.0f / (255.0f * 255.0f);
    constexpr float kDiag = 1.41421356f;
    for (int pass = 0; pass < 2; ++pass) {
        // Forward TL -> BR
        for (int y = 0; y < S; ++y) {
            const size_t row = static_cast<size_t>(y) * S;
            const size_t rowUp = (y > 0) ? (static_cast<size_t>(y - 1) * S) : 0;
            for (int x = 0; x < S; ++x) {
                const size_t idx = row + x;
                const float dCur = static_cast<float>(closedDark[idx]);
                const float wOrtho = 1.0f + dCur * dCur * kBarrierScale;
                float cur = dist[idx];
                if (x > 0) {
                    const float c = dist[idx - 1] + wOrtho;
                    if (c < cur) cur = c;
                }
                if (y > 0) {
                    const float c = dist[rowUp + x] + wOrtho;
                    if (c < cur) cur = c;
                    if (x > 0) {
                        const float flank = static_cast<float>(std::max(closedDark[idx - 1], closedDark[rowUp + x]));
                        const float m = std::max(dCur, flank);
                        const float wCorner = std::min(36.0f, m * m * kBarrierScale);
                        const float c = dist[rowUp + (x - 1)] + kDiag + wCorner;
                        if (c < cur) cur = c;
                    }
                    if (x + 1 < S) {
                        const float flank = static_cast<float>(std::max(closedDark[idx + 1], closedDark[rowUp + x]));
                        const float m = std::max(dCur, flank);
                        const float wCorner = std::min(36.0f, m * m * kBarrierScale);
                        const float c = dist[rowUp + (x + 1)] + kDiag + wCorner;
                        if (c < cur) cur = c;
                    }
                }
                dist[idx] = cur;
            }
        }
        // Backward BR -> TL
        for (int y = S - 1; y >= 0; --y) {
            const size_t row = static_cast<size_t>(y) * S;
            const size_t rowDn = (y + 1 < S) ? (static_cast<size_t>(y + 1) * S) : 0;
            for (int x = S - 1; x >= 0; --x) {
                const size_t idx = row + x;
                const float dCur = static_cast<float>(closedDark[idx]);
                const float wOrtho = 1.0f + dCur * dCur * kBarrierScale;
                float cur = dist[idx];
                if (x + 1 < S) {
                    const float c = dist[idx + 1] + wOrtho;
                    if (c < cur) cur = c;
                }
                if (y + 1 < S) {
                    const float c = dist[rowDn + x] + wOrtho;
                    if (c < cur) cur = c;
                    if (x + 1 < S) {
                        const float flank = static_cast<float>(std::max(closedDark[idx + 1], closedDark[rowDn + x]));
                        const float m = std::max(dCur, flank);
                        const float wCorner = std::min(36.0f, m * m * kBarrierScale);
                        const float c = dist[rowDn + (x + 1)] + kDiag + wCorner;
                        if (c < cur) cur = c;
                    }
                    if (x > 0) {
                        const float flank = static_cast<float>(std::max(closedDark[idx - 1], closedDark[rowDn + x]));
                        const float m = std::max(dCur, flank);
                        const float wCorner = std::min(36.0f, m * m * kBarrierScale);
                        const float c = dist[rowDn + (x - 1)] + kDiag + wCorner;
                        if (c < cur) cur = c;
                    }
                }
                dist[idx] = cur;
            }
        }
    }

    // Step 4: Smooth decay mapping
    const float invTau = 1.0f / (0.38f * static_cast<float>(S));
    for (size_t i = 0; i < n; ++i) {
        const float u = std::min(16.0f, dist[i] * invTau);
        outCh4[i] = 1.0f / (1.0f + u + 0.48f * u * u + 0.10f * u * u * u);
    }
}

static int buildV4InputRgbaImpl(
    const uint8_t* rgba,
    int strideBytes,
    int size,
    int inChannels,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput,
    ScratchBuffers& sc) {
    if (!rgba || !outInput || size < 16 || strideBytes < size * 4 ||
        (inChannels != 4 && inChannels != 5)) {
        return -1;
    }
    const float halfS = 0.5f * static_cast<float>(size);
    const float maxCoord = static_cast<float>(size - 1);
    if (!std::isfinite(tapX) || !std::isfinite(tapY)) {
        tapX = halfS;
        tapY = halfS;
    } else {
        tapX = clampF(tapX, 0.0f, maxCoord);
        tapY = clampF(tapY, 0.0f, maxCoord);
    }

    const size_t w = static_cast<size_t>(size);
    const size_t planeN = w * w;
    const float sRatio = static_cast<float>(size) * (1.0f / 256.0f);
    const float sRatio2 = sRatio * sRatio;
    const int32_t last = size - 1;
    const float inv255 = 1.0f / 255.0f;

    float* chR = outInput + 0u * planeN;
    float* chG = outInput + 1u * planeN;
    float* chB = outInput + 2u * planeN;
    float* chT = outInput + 3u * planeN;

    sc.white.resize(planeN);
    sc.whiteCore.resize(planeN);
    sc.compCore.assign(planeN, 0u);
    sc.cavHint.resize(planeN);
    sc.queue.resize(planeN);
    sc.lumaBuf.resize(planeN);

    uint8_t* white = sc.white.data();
    uint8_t* lumaU8 = sc.lumaBuf.data();

    uint32_t cHist[512];
    std::memset(cHist, 0, sizeof(cHist));

    for (int32_t y = 0; y < size; ++y) {
        const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const uint8_t* px = row + static_cast<size_t>(x) * 4u;
            const uint8_t a = px[3];
            int32_t r = 255;
            int32_t g = 255;
            int32_t b = 255;
            if (a == 255u) {
                r = px[0];
                g = px[1];
                b = px[2];
            } else if (a > 0u) {
                const int32_t invA = 255 - static_cast<int32_t>(a);
                r = std::min(255, static_cast<int32_t>(px[0]) + invA);
                g = std::min(255, static_cast<int32_t>(px[1]) + invA);
                b = std::min(255, static_cast<int32_t>(px[2]) + invA);
            }
            if (invertLuma) {
                r = 255 - r;
                g = 255 - g;
                b = 255 - b;
            }
            const size_t idx = rowOff + static_cast<size_t>(x);
            chR[idx] = static_cast<float>(r) * inv255;
            chG[idx] = static_cast<float>(g) * inv255;
            chB[idx] = static_cast<float>(b) * inv255;
            const int32_t luma = (54 * r + 183 * g + 19 * b + 128) >> 8;
            white[idx] = (luma >= kCavWhiteLumaMin) ? 1u : 0u;
            lumaU8[idx] = static_cast<uint8_t>(luma);
            const int32_t coVal = r - b;
            const int32_t cgVal = 2 * g - r - b;
            const int32_t cMag = std::max(absI32(coVal), absI32(cgVal));
            ++cHist[static_cast<uint32_t>(cMag)];
        }
    }

    const uint32_t target95 = static_cast<uint32_t>((planeN * 95u + 99u) / 100u);
    uint32_t cAcc = 0u;
    int32_t p95Chroma = 0;
    for (int32_t bin = 0; bin < 512; ++bin) {
        cAcc += cHist[bin];
        if (cAcc >= target95) {
            p95Chroma = bin;
            break;
        }
    }
    const bool isColorPage = (p95Chroma >= kColorPageP95ChromaMin);

    const int32_t seedR = roundHalfUp(12.0f * sRatio);
    const int32_t minValidArea = roundHalfUp(48.0f * sRatio2);
    const int32_t maxValidArea = roundHalfUp(44000.0f * sRatio2);
    const int32_t maxEnclosedArea = roundHalfUp(1024.0f * sRatio2);
    const int32_t maxEnclosedDim = roundHalfUp(56.0f * sRatio);
    const int32_t minParentArea = roundHalfUp(96.0f * sRatio2);
    const int32_t escapePad = roundHalfUp(5.0f * sRatio);
    const int32_t dilR = roundHalfUp(2.0f * sRatio);

    uint8_t* chromaWall = nullptr;
    if (isColorPage) {
        sc.co.resize(planeN);
        sc.cg.resize(planeN);
        sc.chromaWall.resize(planeN);
        int16_t* co = sc.co.data();
        int16_t* cg = sc.cg.data();
        chromaWall = sc.chromaWall.data();

        for (int32_t y = 0; y < size; ++y) {
            const uint8_t* row = rgba + static_cast<size_t>(y) * static_cast<size_t>(strideBytes);
            const size_t rowOff = static_cast<size_t>(y) * w;
            for (int32_t x = 0; x < size; ++x) {
                const uint8_t* px = row + static_cast<size_t>(x) * 4u;
                const uint8_t a = px[3];
                int32_t r = 255;
                int32_t g = 255;
                int32_t b = 255;
                if (a == 255u) {
                    r = px[0];
                    g = px[1];
                    b = px[2];
                } else if (a > 0u) {
                    const int32_t invA = 255 - static_cast<int32_t>(a);
                    r = std::min(255, static_cast<int32_t>(px[0]) + invA);
                    g = std::min(255, static_cast<int32_t>(px[1]) + invA);
                    b = std::min(255, static_cast<int32_t>(px[2]) + invA);
                }
                if (invertLuma) {
                    r = 255 - r;
                    g = 255 - g;
                    b = 255 - b;
                }
                const size_t idx = rowOff + static_cast<size_t>(x);
                co[idx] = static_cast<int16_t>(r - b);
                cg[idx] = static_cast<int16_t>(2 * g - r - b);
            }
        }

        for (int32_t y = 0; y < size; ++y) {
            const size_t ym = static_cast<size_t>(y > 0 ? y - 1 : 0) * w;
            const size_t y0 = static_cast<size_t>(y) * w;
            const size_t yp = static_cast<size_t>(y < last ? y + 1 : last) * w;
            for (int32_t x = 0; x < size; ++x) {
                const size_t xm = static_cast<size_t>(x > 0 ? x - 1 : 0);
                const size_t x0 = static_cast<size_t>(x);
                const size_t xp = static_cast<size_t>(x < last ? x + 1 : last);
                const int32_t gxCo =
                    (static_cast<int32_t>(co[ym + xp]) + 2 * static_cast<int32_t>(co[y0 + xp]) + static_cast<int32_t>(co[yp + xp])) -
                    (static_cast<int32_t>(co[ym + xm]) + 2 * static_cast<int32_t>(co[y0 + xm]) + static_cast<int32_t>(co[yp + xm]));
                const int32_t gyCo =
                    (static_cast<int32_t>(co[yp + xm]) + 2 * static_cast<int32_t>(co[yp + x0]) + static_cast<int32_t>(co[yp + xp])) -
                    (static_cast<int32_t>(co[ym + xm]) + 2 * static_cast<int32_t>(co[ym + x0]) + static_cast<int32_t>(co[ym + xp]));
                const int32_t gxCg =
                    (static_cast<int32_t>(cg[ym + xp]) + 2 * static_cast<int32_t>(cg[y0 + xp]) + static_cast<int32_t>(cg[yp + xp])) -
                    (static_cast<int32_t>(cg[ym + xm]) + 2 * static_cast<int32_t>(cg[y0 + xm]) + static_cast<int32_t>(cg[yp + xm]));
                const int32_t gyCg =
                    (static_cast<int32_t>(cg[yp + xm]) + 2 * static_cast<int32_t>(cg[yp + x0]) + static_cast<int32_t>(cg[yp + xp])) -
                    (static_cast<int32_t>(cg[ym + xm]) + 2 * static_cast<int32_t>(cg[ym + x0]) + static_cast<int32_t>(cg[ym + xp]));
                const int32_t gCo = (absI32(gxCo) + absI32(gyCo)) >> 2;
                const int32_t gCg = (absI32(gxCg) + absI32(gyCg)) >> 2;
                const int32_t cGrad = std::max(gCo, gCg);
                chromaWall[y0 + x0] = (cGrad > 24)
                    ? static_cast<uint8_t>(std::min(255, 128 + (cGrad - 24) * 5))
                    : 0u;
            }
        }

        const int32_t itx = clampIdx(roundHalfUp(tapX), 0, last);
        const int32_t ity = clampIdx(roundHalfUp(tapY), 0, last);
        auto isCleanColorPx = [&](int32_t px, int32_t py) noexcept -> bool {
            const size_t idx = static_cast<size_t>(py) * w + static_cast<size_t>(px);
            if (chromaWall[idx] != 0u || lumaU8[idx] < 140u) return false;
            const size_t xl = static_cast<size_t>(px > 0 ? px - 1 : 0);
            const size_t xr = static_cast<size_t>(px < last ? px + 1 : last);
            const size_t yt = static_cast<size_t>(py > 0 ? py - 1 : 0) * w;
            const size_t yb = static_cast<size_t>(py < last ? py + 1 : last) * w;
            const size_t yRow = static_cast<size_t>(py) * w;
            const size_t ux = static_cast<size_t>(px);
            return chromaWall[yRow + xl] == 0u && lumaU8[yRow + xl] >= 140u &&
                   chromaWall[yRow + xr] == 0u && lumaU8[yRow + xr] >= 140u &&
                   chromaWall[yt + ux] == 0u && lumaU8[yt + ux] >= 140u &&
                   chromaWall[yb + ux] == 0u && lumaU8[yb + ux] >= 140u;
        };

        int32_t cSx = -1;
        int32_t cSy = -1;
        int32_t fbSx = -1;
        int32_t fbSy = -1;
        if (isCleanColorPx(itx, ity)) {
            cSx = itx;
            cSy = ity;
        } else {
            const int32_t py0 = std::max(0, ity - seedR);
            const int32_t py1 = std::min(last, ity + seedR);
            const int32_t px0 = std::max(0, itx - seedR);
            const int32_t px1 = std::min(last, itx + seedR);
            int32_t bestCleanD2 = INT32_MAX;
            int32_t bestFbD2 = INT32_MAX;
            for (int32_t py = py0; py <= py1; ++py) {
                const size_t rowOff = static_cast<size_t>(py) * w;
                const int32_t dy = py - ity;
                const int32_t dy2 = dy * dy;
                for (int32_t px = px0; px <= px1; ++px) {
                    const size_t idx = rowOff + static_cast<size_t>(px);
                    if (chromaWall[idx] != 0u || lumaU8[idx] < 140u) continue;
                    const int32_t dx = px - itx;
                    const int32_t d2 = dx * dx + dy2;
                    if (d2 < bestFbD2) {
                        bestFbD2 = d2;
                        fbSx = px;
                        fbSy = py;
                    }
                    if (d2 < bestCleanD2 && isCleanColorPx(px, py)) {
                        bestCleanD2 = d2;
                        cSx = px;
                        cSy = py;
                    }
                }
            }
            if (cSx < 0 && fbSx >= 0) {
                cSx = fbSx;
                cSy = fbSy;
            }
        }

        bool usedColorSimilarity = false;
        if (cSx >= 0) {
            const size_t sIdx = static_cast<size_t>(cSy) * w + static_cast<size_t>(cSx);
            const int32_t sY = static_cast<int32_t>(lumaU8[sIdx]);
            const int32_t sCo = static_cast<int32_t>(co[sIdx]);
            const int32_t sCg = static_cast<int32_t>(cg[sIdx]);
            const int32_t sCmag = std::max(absI32(sCo), absI32(sCg));
            if (sY < kCavWhiteLumaMin || sCmag >= kColorPageP95ChromaMin) {
                usedColorSimilarity = true;
                for (size_t i = 0u; i < planeN; ++i) {
                    const bool sim =
                        (chromaWall[i] == 0u) &&
                        (static_cast<int32_t>(lumaU8[i]) >= 140) &&
                        (absI32(static_cast<int32_t>(lumaU8[i]) - sY) <= 28) &&
                        (absI32(static_cast<int32_t>(co[i]) - sCo) <= 36) &&
                        (absI32(static_cast<int32_t>(cg[i]) - sCg) <= 36);
                    white[i] = sim ? 1u : 0u;
                }
            }
        }
        if (!usedColorSimilarity) {
            for (size_t i = 0u; i < planeN; ++i) {
                if (chromaWall[i] != 0u) {
                    white[i] = 0u;
                }
            }
        }
    }

    bool validCavity = false;
    float cxEff = tapX;
    float cyEff = tapY;
    uint8_t* cavHint = nullptr;

    {
        uint8_t* whiteCore = sc.whiteCore.data();
        std::memcpy(whiteCore, white, w);
        std::memcpy(whiteCore + static_cast<size_t>(last) * w, white + static_cast<size_t>(last) * w, w);
        for (int32_t y = 1; y < last; ++y) {
            const size_t rowOff = static_cast<size_t>(y) * w;
            whiteCore[rowOff] = white[rowOff];
            whiteCore[rowOff + static_cast<size_t>(last)] = white[rowOff + static_cast<size_t>(last)];
            for (int32_t x = 1; x < last; ++x) {
                const size_t idx = rowOff + static_cast<size_t>(x);
                whiteCore[idx] =
                    (white[idx] && white[idx - 1u] && white[idx + 1u] &&
                     white[idx - w] && white[idx + w])
                        ? 1u
                        : 0u;
            }
        }

        const int32_t itx = clampIdx(roundHalfUp(tapX), 0, last);
        const int32_t ity = clampIdx(roundHalfUp(tapY), 0, last);
        bool found = false;
        int32_t sx = itx;
        int32_t sy = ity;
        if (whiteCore[static_cast<size_t>(ity) * w + static_cast<size_t>(itx)] == 1u) {
            found = true;
        } else {
            const int32_t py0 = std::max(0, ity - seedR);
            const int32_t py1 = std::min(last, ity + seedR);
            const int32_t px0 = std::max(0, itx - seedR);
            const int32_t px1 = std::min(last, itx + seedR);
            int32_t bestD2 = INT32_MAX;
            for (int32_t py = py0; py <= py1; ++py) {
                const size_t rowOff = static_cast<size_t>(py) * w;
                const int32_t dy = py - ity;
                const int32_t dy2 = dy * dy;
                for (int32_t px = px0; px <= px1; ++px) {
                    if (whiteCore[rowOff + static_cast<size_t>(px)] == 1u) {
                        const int32_t dx = px - itx;
                        const int32_t d2 = dx * dx + dy2;
                        if (d2 < bestD2) {
                            bestD2 = d2;
                            sx = px;
                            sy = py;
                            found = true;
                        }
                    }
                }
            }
        }

        if (found) {
            uint8_t* compCore = sc.compCore.data();
            uint32_t* q = sc.queue.data();

            auto runBfs8Stats = [&](int32_t seedX, int32_t seedY, uint8_t* markBuf,
                                    int32_t* outArea, int32_t* outMinX, int32_t* outMaxX,
                                    int32_t* outMinY, int32_t* outMaxY,
                                    int64_t* outSumX, int64_t* outSumY) noexcept {
                int32_t head = 0;
                int32_t tail = 0;
                const size_t sIdx = static_cast<size_t>(seedY) * w + static_cast<size_t>(seedX);
                markBuf[sIdx] = 1u;
                q[tail++] = packXY(seedX, seedY);

                int32_t area = 0;
                int32_t bMinX = last, bMaxX = 0, bMinY = last, bMaxY = 0;
                int64_t sX = 0, sY = 0;
                while (head < tail) {
                    const uint32_t packed = q[head++];
                    const int32_t cx = unpackX(packed);
                    const int32_t cy = unpackY(packed);
                    ++area;
                    if (cx < bMinX) bMinX = cx;
                    if (cx > bMaxX) bMaxX = cx;
                    if (cy < bMinY) bMinY = cy;
                    if (cy > bMaxY) bMaxY = cy;
                    sX += static_cast<int64_t>(cx);
                    sY += static_cast<int64_t>(cy);

                    const int32_t ny0 = cy > 0 ? cy - 1 : 0;
                    const int32_t ny1 = cy < last ? cy + 1 : last;
                    const int32_t nx0 = cx > 0 ? cx - 1 : 0;
                    const int32_t nx1 = cx < last ? cx + 1 : last;
                    for (int32_t ny = ny0; ny <= ny1; ++ny) {
                        const size_t rowOff = static_cast<size_t>(ny) * w;
                        for (int32_t nx = nx0; nx <= nx1; ++nx) {
                            const size_t ni = rowOff + static_cast<size_t>(nx);
                            if (whiteCore[ni] && !markBuf[ni]) {
                                markBuf[ni] = 1u;
                                q[tail++] = packXY(nx, ny);
                            }
                        }
                    }
                }
                *outArea = area;
                *outMinX = bMinX;
                *outMaxX = bMaxX;
                *outMinY = bMinY;
                *outMaxY = bMaxY;
                *outSumX = sX;
                *outSumY = sY;
            };

            auto isPanelWideCavityLeak = [&](const uint8_t* mask,
                                             int32_t area,
                                             int32_t bMinX,
                                             int32_t bMaxX,
                                             int32_t bMinY,
                                             int32_t bMaxY) noexcept -> bool {
                const int32_t cavBoxW = bMaxX - bMinX + 1;
                const int32_t cavBoxH = bMaxY - bMinY + 1;
                const float cavFillRatio =
                    static_cast<float>(area) / static_cast<float>(std::max(1, cavBoxW * cavBoxH));
                int32_t cavPerim = 0;
                for (int32_t y = bMinY; y <= bMaxY; ++y) {
                    const size_t rowOff = static_cast<size_t>(y) * w;
                    for (int32_t x = bMinX; x <= bMaxX; ++x) {
                        const size_t idx = rowOff + static_cast<size_t>(x);
                        if (!mask[idx]) continue;
                        const bool isBoundary =
                            (x == 0 || x == last || y == 0 || y == last) ||
                            (!mask[idx - 1u] || !mask[idx + 1u] ||
                             !mask[idx - w] || !mask[idx + w]);
                        if (isBoundary) ++cavPerim;
                    }
                }
                const float cavCompactness =
                    (cavPerim > 0)
                        ? ((4.0f * kPiF * static_cast<float>(area)) /
                           (static_cast<float>(cavPerim) * static_cast<float>(cavPerim)))
                        : 0.0f;
                if (cavBoxW * 100 >= size * 78 && cavBoxH * 100 >= size * 55 && cavFillRatio < 0.52f) {
                    return true;
                }
                if (static_cast<int64_t>(area) * 100 >= static_cast<int64_t>(planeN) * 38 &&
                    cavCompactness < 0.085f) {
                    return true;
                }
                if (cavCompactness < 0.055f) {
                    return true;
                }
                return false;
            };

            int32_t areaCore = 0;
            int32_t minX = last, maxX = 0, minY = last, maxY = 0;
            int64_t sumX = 0, sumY = 0;
            runBfs8Stats(sx, sy, compCore, &areaCore, &minX, &maxX, &minY, &maxY, &sumX, &sumY);

            const int32_t boxW = maxX - minX + 1;
            const int32_t boxH = maxY - minY + 1;
            if (areaCore >= 1 && areaCore <= maxEnclosedArea &&
                boxW <= maxEnclosedDim && boxH <= maxEnclosedDim) {
                sc.seen.resize(planeN);
                sc.candMask.assign(planeN, 0u);
                uint8_t* seen = sc.seen.data();
                uint8_t* candMask = sc.candMask.data();
                std::memcpy(seen, compCore, planeN);
                const int32_t wx0 = std::max(0, minX - escapePad);
                const int32_t wx1 = std::min(last, maxX + escapePad);
                const int32_t wy0 = std::max(0, minY - escapePad);
                const int32_t wy1 = std::min(last, maxY + escapePad);

                int32_t bestParentArea = 0;
                int32_t bestParentSx = -1;
                int32_t bestParentSy = -1;
                for (int32_t py = wy0; py <= wy1; ++py) {
                    const size_t rowOff = static_cast<size_t>(py) * w;
                    for (int32_t px = wx0; px <= wx1; ++px) {
                        const size_t idx = rowOff + static_cast<size_t>(px);
                        if (!whiteCore[idx] || seen[idx]) continue;
                        int32_t pArea = 0;
                        int32_t pMinX = last, pMaxX = 0, pMinY = last, pMaxY = 0;
                        int64_t pSumX = 0, pSumY = 0;
                        runBfs8Stats(px, py, seen, &pArea, &pMinX, &pMaxX, &pMinY, &pMaxY, &pSumX, &pSumY);
                        if (pArea <= areaCore * 2) continue;
                        if (pArea < minParentArea || pArea > maxValidArea) continue;
                        const bool pSpansLR = (pMinX <= 1 && pMaxX >= size - 2);
                        const bool pSpansTB = (pMinY <= 1 && pMaxY >= size - 2);
                        if (pSpansLR || pSpansTB) continue;
                        const int32_t sides =
                            (pMinX < minX ? 1 : 0) +
                            (pMaxX > maxX ? 1 : 0) +
                            (pMinY < minY ? 1 : 0) +
                            (pMaxY > maxY ? 1 : 0);
                        if (sides >= 3 && pArea > bestParentArea) {
                            for (int32_t k = 0; k < pArea; ++k) {
                                const uint32_t pk = q[k];
                                candMask[static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk))] = 1u;
                            }
                            const bool pLeaked = isPanelWideCavityLeak(candMask, pArea, pMinX, pMaxX, pMinY, pMaxY);
                            for (int32_t k = 0; k < pArea; ++k) {
                                const uint32_t pk = q[k];
                                candMask[static_cast<size_t>(unpackY(pk)) * w + static_cast<size_t>(unpackX(pk))] = 0u;
                            }
                            if (pLeaked) continue;
                            bestParentArea = pArea;
                            bestParentSx = px;
                            bestParentSy = py;
                        }
                    }
                }
                if (bestParentArea > 0 && bestParentSx >= 0) {
                    std::memset(compCore, 0, planeN);
                    runBfs8Stats(bestParentSx, bestParentSy, compCore,
                                 &areaCore, &minX, &maxX, &minY, &maxY, &sumX, &sumY);
                }
            }

            const bool spansLR = (minX <= 1 && maxX >= size - 2);
            const bool spansTB = (minY <= 1 && maxY >= size - 2);
            if (areaCore >= minValidArea && areaCore <= maxValidArea &&
                !spansLR && !spansTB &&
                !isPanelWideCavityLeak(compCore, areaCore, minX, maxX, minY, maxY)) {
                validCavity = true;
                const float meanX = static_cast<float>(static_cast<double>(sumX) / static_cast<double>(areaCore));
                const float meanY = static_cast<float>(static_cast<double>(sumY) / static_cast<double>(areaCore));
                cxEff = (1.0f - kCavPullAlpha) * tapX + kCavPullAlpha * meanX;
                cyEff = (1.0f - kCavPullAlpha) * tapY + kCavPullAlpha * meanY;

                uint8_t* tmpH = sc.white.data();
                for (int32_t y = 0; y < size; ++y) {
                    const uint8_t* srcRow = compCore + static_cast<size_t>(y) * w;
                    uint8_t* dstRow = tmpH + static_cast<size_t>(y) * w;
                    for (int32_t x = 0; x < size; ++x) {
                        const int32_t x0 = std::max(0, x - dilR);
                        const int32_t x1 = std::min(last, x + dilR);
                        uint8_t hit = 0u;
                        for (int32_t kx = x0; kx <= x1; ++kx) {
                            if (srcRow[kx]) {
                                hit = 1u;
                                break;
                            }
                        }
                        dstRow[x] = hit;
                    }
                }
                cavHint = sc.cavHint.data();
                for (int32_t y = 0; y < size; ++y) {
                    const int32_t y0 = std::max(0, y - dilR);
                    const int32_t y1 = std::min(last, y + dilR);
                    uint8_t* dstRow = cavHint + static_cast<size_t>(y) * w;
                    for (int32_t x = 0; x < size; ++x) {
                        uint8_t hit = 0u;
                        for (int32_t ky = y0; ky <= y1; ++ky) {
                            if (tmpH[static_cast<size_t>(ky) * w + static_cast<size_t>(x)]) {
                                hit = 1u;
                                break;
                            }
                        }
                        dstRow[x] = hit;
                    }
                }
            }
        }
    }

    const float sigmaNear = kTapSigmaNear * sRatio;
    const float sigmaFar = kTapSigmaFar * sRatio;
    const float denomNear = 2.0f * sigmaNear * sigmaNear;
    const float denomFar = 2.0f * sigmaFar * sigmaFar;
    for (int32_t y = 0; y < size; ++y) {
        const float yf = static_cast<float>(y);
        const float dyTap = yf - tapY;
        const float dyTap2 = dyTap * dyTap;
        const float dyEff = yf - cyEff;
        const float dyEff2 = dyEff * dyEff;
        const size_t rowOff = static_cast<size_t>(y) * w;
        for (int32_t x = 0; x < size; ++x) {
            const float xf = static_cast<float>(x);
            const float dxTap = xf - tapX;
            const float d2Tap = dxTap * dxTap + dyTap2;
            const float dxEff = xf - cxEff;
            const float d2Eff = dxEff * dxEff + dyEff2;
            const size_t idx = rowOff + static_cast<size_t>(x);
            const float cavAdd =
                (validCavity && cavHint != nullptr && cavHint[idx] != 0u) ? kTapWeightCav : 0.0f;
            chT[idx] = kTapWeightNear * std::exp(-d2Tap / denomNear) +
                       kTapWeightFar * std::exp(-d2Eff / denomFar) +
                       cavAdd;
        }
    }

    if (inChannels == 5) {
        if (isColorPage && chromaWall != nullptr) {
            for (size_t i = 0u; i < planeN; ++i) {
                const uint8_t invWall = static_cast<uint8_t>(255u - chromaWall[i]);
                if (invWall < lumaU8[i]) {
                    lumaU8[i] = invWall;
                }
            }
        }
        computeFromLumaImpl(
            lumaU8,
            size,
            static_cast<float>(roundHalfUp(tapX)),
            static_cast<float>(roundHalfUp(tapY)),
            outInput + 4u * planeN,
            sc);
    }
    return 0;
}

}  // namespace

extern "C" int ma_compute_corner_safe_geodesic_ch4_luma(
    const uint8_t* luma,
    int S,
    float tapX,
    float tapY,
    float* outCh4) {
    if (!luma || !outCh4 || S <= 0) return -1;
    thread_local ScratchBuffers sc;
    computeFromLumaImpl(luma, S, tapX, tapY, outCh4, sc);
    return 0;
}

extern "C" int ma_compute_corner_safe_geodesic_ch4_rgb(
    const uint8_t* rgb,
    int S,
    float tapX,
    float tapY,
    float* outCh4) {
    if (!rgb || !outCh4 || S <= 0) return -1;
    thread_local ScratchBuffers sc;
    const size_t n = static_cast<size_t>(S) * static_cast<size_t>(S);
    sc.lumaBuf.resize(n);
    uint8_t* luma = sc.lumaBuf.data();
    for (size_t i = 0; i < n; ++i) {
        const uint32_t r = rgb[i * 3u + 0u];
        const uint32_t g = rgb[i * 3u + 1u];
        const uint32_t b = rgb[i * 3u + 2u];
        luma[i] = static_cast<uint8_t>((54u * r + 183u * g + 19u * b + 128u) >> 8);
    }
    computeFromLumaImpl(luma, S, tapX, tapY, outCh4, sc);
    return 0;
}

extern "C" int ma_build_v4_input_rgba(
    const uint8_t* rgba,
    int strideBytes,
    int size,
    int inChannels,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput) {
    thread_local ScratchBuffers sc;
    return buildV4InputRgbaImpl(rgba, strideBytes, size, inChannels, tapX, tapY, invertLuma, outInput, sc);
}

extern "C" int ma_build_v4_input_rgb(
    const uint8_t* rgb,
    int size,
    int inChannels,
    float tapX,
    float tapY,
    uint8_t invertLuma,
    float* outInput) {
    if (!rgb || !outInput || size < 16) return -1;
    thread_local ScratchBuffers sc;
    const size_t n = static_cast<size_t>(size) * static_cast<size_t>(size);
    sc.rgbaTmp.resize(n * 4u);
    uint8_t* rgba = sc.rgbaTmp.data();
    for (size_t i = 0; i < n; ++i) {
        rgba[i * 4u + 0u] = rgb[i * 3u + 0u];
        rgba[i * 4u + 1u] = rgb[i * 3u + 1u];
        rgba[i * 4u + 2u] = rgb[i * 3u + 2u];
        rgba[i * 4u + 3u] = 255u;
    }
    return buildV4InputRgbaImpl(rgba, size * 4, size, inChannels, tapX, tapY, invertLuma, outInput, sc);
}
"""

_GEODESIC_CPP_LIB: Optional[ctypes.CDLL] = None
_GEODESIC_CPP_LOAD_TRIED = False
_BUBBLE_CORE_V4_CPP_LIB: Optional[ctypes.CDLL] = None
_BUBBLE_CORE_V4_CPP_LOAD_TRIED = False


def _load_bubble_core_v4_cpp_lib(cache_dir: Optional[Path] = None, force_rebuild: bool = False) -> Optional[ctypes.CDLL]:
    """
    Compile & cache real in-repo C++17 `bubble_micro_unet_core.cpp` + `bubble_detector_core.cpp`
    so `build_v4_input_5ch` invokes the exact production `bubbleBuildMicroUNetInputRgbaV4` symbol
    (including `P95(cMag) >= 28` Color-Page Chroma Barrier) whenever the repo JNI sources are present.
    """
    global _BUBBLE_CORE_V4_CPP_LIB, _BUBBLE_CORE_V4_CPP_LOAD_TRIED
    if _BUBBLE_CORE_V4_CPP_LIB is not None and not force_rebuild and cache_dir is None:
        return _BUBBLE_CORE_V4_CPP_LIB
    if _BUBBLE_CORE_V4_CPP_LOAD_TRIED and not force_rebuild and cache_dir is None:
        return None

    jni_dir = _THIS_DIR.parent / "android" / "app" / "src" / "main" / "jni"
    core_files = [
        jni_dir / "bubble_micro_unet_core.cpp",
        jni_dir / "bubble_micro_unet_core.h",
        jni_dir / "bubble_detector_core.cpp",
        jni_dir / "bubble_detector_core.h",
    ]
    if not all(p.is_file() for p in core_files):
        if cache_dir is None:
            _BUBBLE_CORE_V4_CPP_LOAD_TRIED = True
        return None

    target_dir = cache_dir if cache_dir is not None else TMP_DIR
    so_path = target_dir / "libma_bubble_core_v4.so"
    hash_path = target_dir / "libma_bubble_core_v4.sha256"
    h = hashlib.sha256()
    for p in core_files:
        h.update(p.name.encode("utf-8"))
        h.update(p.read_bytes())
    src_hash = h.hexdigest()

    if cache_dir is None:
        _BUBBLE_CORE_V4_CPP_LOAD_TRIED = True

    need_build = force_rebuild or (not so_path.is_file())
    if not need_build:
        try:
            existing_hash = hash_path.read_text(encoding="utf-8").strip() if hash_path.is_file() else ""
            if existing_hash != src_hash:
                need_build = True
        except OSError:
            need_build = True

    if need_build:
        compiler = shutil.which("clang++") or shutil.which("g++")
        if not compiler:
            return None
        try:
            target_dir.mkdir(parents=True, exist_ok=True)
            pid = os.getpid()
            tid = int(time.time_ns()) & 0xFFFFFF
            so_tmp = target_dir / f".libma_bubble_core_v4_{pid}_{tid}.so"
            try:
                proc = subprocess.run(
                    [
                        compiler,
                        "-O3",
                        "-std=c++17",
                        "-ffp-contract=off",
                        "-shared",
                        "-fPIC",
                        f"-I{jni_dir}",
                        str(jni_dir / "bubble_micro_unet_core.cpp"),
                        str(jni_dir / "bubble_detector_core.cpp"),
                        "-o",
                        str(so_tmp),
                        "-lm",
                    ],
                    capture_output=True,
                    text=True,
                    timeout=120,
                )
                if proc.returncode != 0 or not so_tmp.is_file():
                    return None
                os.replace(str(so_tmp), str(so_path))
                hash_tmp = target_dir / f".libma_bubble_core_v4_{pid}_{tid}.sha256"
                hash_tmp.write_text(src_hash + "\n", encoding="utf-8")
                os.replace(str(hash_tmp), str(hash_path))
            finally:
                so_tmp.unlink(missing_ok=True)
        except Exception:
            return None

    try:
        lib = ctypes.CDLL(str(so_path))
        lib.bubbleBuildMicroUNetInputRgbaV4.argtypes = [
            ctypes.POINTER(ctypes.c_uint8),
            ctypes.c_int32,
            ctypes.c_int32,
            ctypes.c_int32,
            ctypes.c_float,
            ctypes.c_float,
            ctypes.c_uint8,
            ctypes.POINTER(ctypes.c_float),
        ]
        lib.bubbleBuildMicroUNetInputRgbaV4.restype = ctypes.c_int
        if cache_dir is None:
            _BUBBLE_CORE_V4_CPP_LIB = lib
        return lib
    except OSError:
        return None


def _load_geodesic_ch4_cpp_lib(cache_dir: Optional[Path] = None, force_rebuild: bool = False) -> Optional[ctypes.CDLL]:
    """Auto-compile and cache `TMP_DIR/libma_geodesic_ch4.so` via `g++ -O3 -std=c++17 -ffp-contract=off -shared -fPIC`."""
    global _GEODESIC_CPP_LIB, _GEODESIC_CPP_LOAD_TRIED
    if _GEODESIC_CPP_LIB is not None and not force_rebuild and cache_dir is None:
        return _GEODESIC_CPP_LIB
    if _GEODESIC_CPP_LOAD_TRIED and not force_rebuild and cache_dir is None:
        return None

    target_dir = cache_dir if cache_dir is not None else TMP_DIR
    so_path = target_dir / "libma_geodesic_ch4.so"
    hash_path = target_dir / "libma_geodesic_ch4.sha256"
    src_hash = hashlib.sha256(_GEODESIC_CH4_CPP_SOURCE.encode("utf-8")).hexdigest()

    if cache_dir is None:
        _GEODESIC_CPP_LOAD_TRIED = True

    need_build = force_rebuild or (not so_path.is_file())
    if not need_build:
        try:
            existing_hash = hash_path.read_text(encoding="utf-8").strip() if hash_path.is_file() else ""
            if existing_hash != src_hash:
                need_build = True
        except OSError:
            need_build = True

    if need_build:
        gxx = shutil.which("g++") or shutil.which("clang++")
        if not gxx:
            return None
        try:
            target_dir.mkdir(parents=True, exist_ok=True)
            pid = os.getpid()
            tid = int(time.time_ns()) & 0xFFFFFF
            cpp_tmp = target_dir / f".ma_geodesic_ch4_{pid}_{tid}.cpp"
            so_tmp = target_dir / f".libma_geodesic_ch4_{pid}_{tid}.so"
            cpp_tmp.write_text(_GEODESIC_CH4_CPP_SOURCE, encoding="utf-8")
            try:
                proc = subprocess.run(
                    [gxx, "-O3", "-std=c++17", "-ffp-contract=off", "-shared", "-fPIC", str(cpp_tmp), "-o", str(so_tmp)],
                    capture_output=True,
                    text=True,
                    timeout=60,
                )
                if proc.returncode != 0 or not so_tmp.is_file():
                    return None
                os.replace(str(so_tmp), str(so_path))
                hash_tmp = target_dir / f".libma_geodesic_ch4_{pid}_{tid}.sha256"
                hash_tmp.write_text(src_hash + "\n", encoding="utf-8")
                os.replace(str(hash_tmp), str(hash_path))
            finally:
                cpp_tmp.unlink(missing_ok=True)
                so_tmp.unlink(missing_ok=True)
        except Exception:
            return None

    try:
        lib = ctypes.CDLL(str(so_path))
        lib.ma_compute_corner_safe_geodesic_ch4_luma.argtypes = [
            ctypes.POINTER(ctypes.c_uint8),
            ctypes.c_int,
            ctypes.c_float,
            ctypes.c_float,
            ctypes.POINTER(ctypes.c_float),
        ]
        lib.ma_compute_corner_safe_geodesic_ch4_luma.restype = ctypes.c_int
        lib.ma_compute_corner_safe_geodesic_ch4_rgb.argtypes = [
            ctypes.POINTER(ctypes.c_uint8),
            ctypes.c_int,
            ctypes.c_float,
            ctypes.c_float,
            ctypes.POINTER(ctypes.c_float),
        ]
        lib.ma_compute_corner_safe_geodesic_ch4_rgb.restype = ctypes.c_int
        lib.ma_build_v4_input_rgba.argtypes = [
            ctypes.POINTER(ctypes.c_uint8),
            ctypes.c_int,
            ctypes.c_int,
            ctypes.c_int,
            ctypes.c_float,
            ctypes.c_float,
            ctypes.c_uint8,
            ctypes.POINTER(ctypes.c_float),
        ]
        lib.ma_build_v4_input_rgba.restype = ctypes.c_int
        lib.ma_build_v4_input_rgb.argtypes = [
            ctypes.POINTER(ctypes.c_uint8),
            ctypes.c_int,
            ctypes.c_int,
            ctypes.c_float,
            ctypes.c_float,
            ctypes.c_uint8,
            ctypes.POINTER(ctypes.c_float),
        ]
        lib.ma_build_v4_input_rgb.restype = ctypes.c_int
        if cache_dir is None:
            _GEODESIC_CPP_LIB = lib
        return lib
    except OSError:
        return None


def _f32_scalar(x: float) -> float:
    return struct.unpack("<f", struct.pack("<f", x))[0]


def _round_half_up_f32(x: float) -> int:
    if not math.isfinite(x):
        return 0
    return int(math.floor(_f32_scalar(x) + 0.5))


def rgb_bytes_to_rgba_bytes(rgb_bytes: bytes, size: int) -> bytes:
    """Pack opaque `(S, S, 3)` RGB bytes into `(S, S, 4)` RGBA bytes (`A = 255`)."""
    n = size * size
    if len(rgb_bytes) != n * 3:
        raise ValueError(f"Expected {n * 3} RGB bytes for {size}x{size}, got {len(rgb_bytes)}")
    out = bytearray(n * 4)
    for i in range(n):
        so = i * 3
        do = i * 4
        out[do] = rgb_bytes[so]
        out[do + 1] = rgb_bytes[so + 1]
        out[do + 2] = rgb_bytes[so + 2]
        out[do + 3] = 255
    return bytes(out)


def build_v4_input_5ch_rgba_py(
    rgba_bytes: bytes,
    S: int,
    tap_x: float,
    tap_y: float,
    in_channels: int = DEFAULT_V4_IN_CHANNELS,
    invert_luma: int = 0,
) -> List[float]:
    """
    Pure-Python bit-exact mirror of C++17 `bubbleBuildMicroUNetInputRgbaV4` (stdlib-only, zero numpy):
      - `P95(cMag) < 28` (B&W): 0-LSB unchanged vs luma-only ch3/ch4.
      - `P95(cMag) >= 28` (color page): exact integer 3x3 Sobel `(Co, Cg)` `chromaWall`,
        local `(Y, Co, Cg)` `ch3` cavity boost (or `chromaWall` masking), and
        `min(lumaU8, 255 - chromaWall)` fused into corner-safe geodesic `ch4`.
    Returns flat `[in_channels * S * S]` float list in planar CHW layout.
    """
    if S < 16 or in_channels not in (4, 5):
        raise ValueError(f"Invalid S={S} or in_channels={in_channels}")
    plane_n = S * S
    if len(rgba_bytes) != plane_n * 4:
        raise ValueError(f"Expected {plane_n * 4} RGBA bytes for {S}x{S}, got {len(rgba_bytes)}")

    last = S - 1
    half_s = _f32_scalar(0.5 * float(S))
    max_coord = _f32_scalar(float(last))
    if not math.isfinite(tap_x) or not math.isfinite(tap_y):
        tx_f = half_s
        ty_f = half_s
    else:
        tx_f = _f32_scalar(min(max_coord, max(0.0, _f32_scalar(float(tap_x)))))
        ty_f = _f32_scalar(min(max_coord, max(0.0, _f32_scalar(float(tap_y)))))

    s_ratio = _f32_scalar(_f32_scalar(float(S)) * _f32_scalar(1.0 / 256.0))
    s_ratio2 = _f32_scalar(s_ratio * s_ratio)
    inv255 = _f32_scalar(1.0 / 255.0)
    inv_flag = bool(invert_luma)

    ch_r = [0.0] * plane_n
    ch_g = [0.0] * plane_n
    ch_b = [0.0] * plane_n
    white = bytearray(plane_n)
    luma_u8 = bytearray(plane_n)
    co_arr = [0] * plane_n
    cg_arr = [0] * plane_n
    c_hist = [0] * 512

    for i in range(plane_n):
        p = i * 4
        a = rgba_bytes[p + 3]
        if a == 255:
            r = rgba_bytes[p]
            g = rgba_bytes[p + 1]
            b = rgba_bytes[p + 2]
        elif a > 0:
            inv_a = 255 - a
            r = min(255, rgba_bytes[p] + inv_a)
            g = min(255, rgba_bytes[p + 1] + inv_a)
            b = min(255, rgba_bytes[p + 2] + inv_a)
        else:
            r = g = b = 255
        if inv_flag:
            r = 255 - r
            g = 255 - g
            b = 255 - b
        ch_r[i] = _f32_scalar(_f32_scalar(float(r)) * inv255)
        ch_g[i] = _f32_scalar(_f32_scalar(float(g)) * inv255)
        ch_b[i] = _f32_scalar(_f32_scalar(float(b)) * inv255)
        luma = (54 * r + 183 * g + 19 * b + 128) >> 8
        luma_u8[i] = luma
        if luma >= 192:
            white[i] = 1
        co_v = r - b
        cg_v = 2 * g - r - b
        co_arr[i] = co_v
        cg_arr[i] = cg_v
        c_mag = max(abs(co_v), abs(cg_v))
        c_hist[c_mag] += 1

    target95 = (plane_n * 95 + 99) // 100
    c_acc = 0
    p95_chroma = 0
    for b_idx in range(512):
        c_acc += c_hist[b_idx]
        if c_acc >= target95:
            p95_chroma = b_idx
            break
    is_color_page = p95_chroma >= 28

    seed_r = _round_half_up_f32(_f32_scalar(12.0 * s_ratio))
    min_valid_area = _round_half_up_f32(_f32_scalar(48.0 * s_ratio2))
    max_valid_area = _round_half_up_f32(_f32_scalar(44000.0 * s_ratio2))
    max_enclosed_area = _round_half_up_f32(_f32_scalar(1024.0 * s_ratio2))
    max_enclosed_dim = _round_half_up_f32(_f32_scalar(56.0 * s_ratio))
    min_parent_area = _round_half_up_f32(_f32_scalar(96.0 * s_ratio2))
    escape_pad = _round_half_up_f32(_f32_scalar(5.0 * s_ratio))
    dil_r = _round_half_up_f32(_f32_scalar(2.0 * s_ratio))

    chroma_wall: Optional[bytearray] = None
    if is_color_page:
        chroma_wall = bytearray(plane_n)
        for y in range(S):
            ym = (y - 1 if y > 0 else 0) * S
            y0 = y * S
            yp = (y + 1 if y < last else last) * S
            for x in range(S):
                xm = x - 1 if x > 0 else 0
                xp = x + 1 if x < last else last
                gx_co = (co_arr[ym + xp] + 2 * co_arr[y0 + xp] + co_arr[yp + xp]) - (
                    co_arr[ym + xm] + 2 * co_arr[y0 + xm] + co_arr[yp + xm]
                )
                gy_co = (co_arr[yp + xm] + 2 * co_arr[yp + x] + co_arr[yp + xp]) - (
                    co_arr[ym + xm] + 2 * co_arr[ym + x] + co_arr[ym + xp]
                )
                gx_cg = (cg_arr[ym + xp] + 2 * cg_arr[y0 + xp] + cg_arr[yp + xp]) - (
                    cg_arr[ym + xm] + 2 * cg_arr[y0 + xm] + cg_arr[yp + xm]
                )
                gy_cg = (cg_arr[yp + xm] + 2 * cg_arr[yp + x] + cg_arr[yp + xp]) - (
                    cg_arr[ym + xm] + 2 * cg_arr[ym + x] + cg_arr[ym + xp]
                )
                g_co = (abs(gx_co) + abs(gy_co)) >> 2
                g_cg = (abs(gx_cg) + abs(gy_cg)) >> 2
                c_grad = g_co if g_co >= g_cg else g_cg
                if c_grad > 24:
                    chroma_wall[y0 + x] = min(255, 128 + (c_grad - 24) * 5)

        itx_c = max(0, min(last, _round_half_up_f32(tx_f)))
        ity_c = max(0, min(last, _round_half_up_f32(ty_f)))

        def _is_clean_color_px(px: int, py: int) -> bool:
            idx = py * S + px
            if chroma_wall[idx] != 0 or luma_u8[idx] < 140:
                return False
            xl = px - 1 if px > 0 else 0
            xr = px + 1 if px < last else last
            yt = (py - 1 if py > 0 else 0) * S
            yb = (py + 1 if py < last else last) * S
            yr = py * S
            return (
                chroma_wall[yr + xl] == 0
                and luma_u8[yr + xl] >= 140
                and chroma_wall[yr + xr] == 0
                and luma_u8[yr + xr] >= 140
                and chroma_wall[yt + px] == 0
                and luma_u8[yt + px] >= 140
                and chroma_wall[yb + px] == 0
                and luma_u8[yb + px] >= 140
            )

        c_sx = -1
        c_sy = -1
        fb_sx = -1
        fb_sy = -1
        if _is_clean_color_px(itx_c, ity_c):
            c_sx, c_sy = itx_c, ity_c
        else:
            py0 = max(0, ity_c - seed_r)
            py1 = min(last, ity_c + seed_r)
            px0 = max(0, itx_c - seed_r)
            px1 = min(last, itx_c + seed_r)
            best_clean_d2 = 1 << 30
            best_fb_d2 = 1 << 30
            for py in range(py0, py1 + 1):
                r_off = py * S
                dy = py - ity_c
                dy2 = dy * dy
                for px in range(px0, px1 + 1):
                    idx = r_off + px
                    if chroma_wall[idx] != 0 or luma_u8[idx] < 140:
                        continue
                    dx = px - itx_c
                    d2 = dx * dx + dy2
                    if d2 < best_fb_d2:
                        best_fb_d2 = d2
                        fb_sx, fb_sy = px, py
                    if d2 < best_clean_d2 and _is_clean_color_px(px, py):
                        best_clean_d2 = d2
                        c_sx, c_sy = px, py
            if c_sx < 0 and fb_sx >= 0:
                c_sx, c_sy = fb_sx, fb_sy

        used_color_sim = False
        if c_sx >= 0:
            s_idx = c_sy * S + c_sx
            s_y = luma_u8[s_idx]
            s_co = co_arr[s_idx]
            s_cg = cg_arr[s_idx]
            if s_y < 192 or max(abs(s_co), abs(s_cg)) >= 28:
                used_color_sim = True
                for i in range(plane_n):
                    white[i] = (
                        1
                        if (
                            chroma_wall[i] == 0
                            and luma_u8[i] >= 140
                            and abs(luma_u8[i] - s_y) <= 28
                            and abs(co_arr[i] - s_co) <= 36
                            and abs(cg_arr[i] - s_cg) <= 36
                        )
                        else 0
                    )
        if not used_color_sim:
            for i in range(plane_n):
                if chroma_wall[i] != 0:
                    white[i] = 0

    white_core = bytearray(white)
    for y in range(1, last):
        r_off = y * S
        for x in range(1, last):
            idx = r_off + x
            white_core[idx] = (
                1
                if (white[idx] and white[idx - 1] and white[idx + 1] and white[idx - S] and white[idx + S])
                else 0
            )

    itx = max(0, min(last, _round_half_up_f32(tx_f)))
    ity = max(0, min(last, _round_half_up_f32(ty_f)))
    found = False
    sx, sy = itx, ity
    if white_core[ity * S + itx] == 1:
        found = True
    else:
        best_d2 = 1 << 30
        for py in range(max(0, ity - seed_r), min(last, ity + seed_r) + 1):
            r_off = py * S
            dy = py - ity
            dy2 = dy * dy
            for px in range(max(0, itx - seed_r), min(last, itx + seed_r) + 1):
                if white_core[r_off + px] == 1:
                    dx = px - itx
                    d2 = dx * dx + dy2
                    if d2 < best_d2:
                        best_d2 = d2
                        sx, sy = px, py
                        found = True

    def _run_bfs8(seed_x: int, seed_y: int, mark: bytearray) -> Tuple[List[int], int, int, int, int, int, int]:
        s_idx = seed_y * S + seed_x
        mark[s_idx] = 1
        dq: deque[int] = deque([s_idx])
        pixels: List[int] = []
        b_min_x, b_max_x, b_min_y, b_max_y = last, 0, last, 0
        sum_x = 0
        sum_y = 0
        while dq:
            cur = dq.popleft()
            pixels.append(cur)
            cy, cx = divmod(cur, S)
            if cx < b_min_x:
                b_min_x = cx
            if cx > b_max_x:
                b_max_x = cx
            if cy < b_min_y:
                b_min_y = cy
            if cy > b_max_y:
                b_max_y = cy
            sum_x += cx
            sum_y += cy
            ny0 = cy - 1 if cy > 0 else 0
            ny1 = cy + 1 if cy < last else last
            nx0 = cx - 1 if cx > 0 else 0
            nx1 = cx + 1 if cx < last else last
            for ny in range(ny0, ny1 + 1):
                r_off = ny * S
                for nx in range(nx0, nx1 + 1):
                    ni = r_off + nx
                    if white_core[ni] and not mark[ni]:
                        mark[ni] = 1
                        dq.append(ni)
        return pixels, b_min_x, b_max_x, b_min_y, b_max_y, sum_x, sum_y

    def _is_panel_wide_leak(mask: bytearray, area: int, min_x: int, max_x: int, min_y: int, max_y: int) -> bool:
        cav_box_w = max_x - min_x + 1
        cav_box_h = max_y - min_y + 1
        cav_fill = _f32_scalar(_f32_scalar(float(area)) / _f32_scalar(float(max(1, cav_box_w * cav_box_h))))
        cav_perim = 0
        for y in range(min_y, max_y + 1):
            r_off = y * S
            for x in range(min_x, max_x + 1):
                idx = r_off + x
                if not mask[idx]:
                    continue
                if (
                    x == 0
                    or x == last
                    or y == 0
                    or y == last
                    or not mask[idx - 1]
                    or not mask[idx + 1]
                    or not mask[idx - S]
                    or not mask[idx + S]
                ):
                    cav_perim += 1
        if cav_perim > 0:
            pi_f = _f32_scalar(3.14159265358979323846)
            area_f = _f32_scalar(float(area))
            perim_f = _f32_scalar(float(cav_perim))
            cav_compact = _f32_scalar(_f32_scalar(_f32_scalar(4.0) * pi_f * area_f) / _f32_scalar(perim_f * perim_f))
        else:
            cav_compact = 0.0
        if cav_box_w * 100 >= S * 78 and cav_box_h * 100 >= S * 55 and cav_fill < _f32_scalar(0.52):
            return True
        if area * 100 >= plane_n * 38 and cav_compact < _f32_scalar(0.085):
            return True
        if cav_compact < _f32_scalar(0.055):
            return True
        return False

    valid_cavity = False
    cx_eff = tx_f
    cy_eff = ty_f
    cav_hint = bytearray(plane_n)

    if found:
        comp_core = bytearray(plane_n)
        pixels, min_x, max_x, min_y, max_y, sum_x, sum_y = _run_bfs8(sx, sy, comp_core)
        area_core = len(pixels)
        box_w = max_x - min_x + 1
        box_h = max_y - min_y + 1
        if 1 <= area_core <= max_enclosed_area and box_w <= max_enclosed_dim and box_h <= max_enclosed_dim:
            seen = bytearray(comp_core)
            cand_mask = bytearray(plane_n)
            wx0, wx1 = max(0, min_x - escape_pad), min(last, max_x + escape_pad)
            wy0, wy1 = max(0, min_y - escape_pad), min(last, max_y + escape_pad)
            best_parent_area = 0
            best_parent_seed: Optional[Tuple[int, int]] = None
            for py in range(wy0, wy1 + 1):
                r_off = py * S
                for px in range(wx0, wx1 + 1):
                    idx = r_off + px
                    if not white_core[idx] or seen[idx]:
                        continue
                    p_pix, p_min_x, p_max_x, p_min_y, p_max_y, _psx, _psy = _run_bfs8(px, py, seen)
                    p_area = len(p_pix)
                    if p_area <= area_core * 2 or p_area < min_parent_area or p_area > max_valid_area:
                        continue
                    if (p_min_x <= 1 and p_max_x >= S - 2) or (p_min_y <= 1 and p_max_y >= S - 2):
                        continue
                    sides = (
                        int(p_min_x < min_x)
                        + int(p_max_x > max_x)
                        + int(p_min_y < min_y)
                        + int(p_max_y > max_y)
                    )
                    if sides >= 3 and p_area > best_parent_area:
                        for pidx in p_pix:
                            cand_mask[pidx] = 1
                        p_leaked = _is_panel_wide_leak(cand_mask, p_area, p_min_x, p_max_x, p_min_y, p_max_y)
                        for pidx in p_pix:
                            cand_mask[pidx] = 0
                        if p_leaked:
                            continue
                        best_parent_area = p_area
                        best_parent_seed = (px, py)
            if best_parent_area > 0 and best_parent_seed is not None:
                comp_core = bytearray(plane_n)
                pixels, min_x, max_x, min_y, max_y, sum_x, sum_y = _run_bfs8(
                    best_parent_seed[0], best_parent_seed[1], comp_core
                )
                area_core = len(pixels)

        spans_lr = min_x <= 1 and max_x >= S - 2
        spans_tb = min_y <= 1 and max_y >= S - 2
        if (
            min_valid_area <= area_core <= max_valid_area
            and not spans_lr
            and not spans_tb
            and not _is_panel_wide_leak(comp_core, area_core, min_x, max_x, min_y, max_y)
        ):
            valid_cavity = True
            mean_x = _f32_scalar(float(sum_x) / float(area_core))
            mean_y = _f32_scalar(float(sum_y) / float(area_core))
            cx_eff = _f32_scalar(_f32_scalar(_f32_scalar(1.0 - 0.45) * tx_f) + _f32_scalar(_f32_scalar(0.45) * mean_x))
            cy_eff = _f32_scalar(_f32_scalar(_f32_scalar(1.0 - 0.45) * ty_f) + _f32_scalar(_f32_scalar(0.45) * mean_y))
            tmp_h = bytearray(plane_n)
            for y in range(S):
                r_off = y * S
                for x in range(S):
                    x0, x1 = max(0, x - dil_r), min(last, x + dil_r)
                    for kx in range(x0, x1 + 1):
                        if comp_core[r_off + kx]:
                            tmp_h[r_off + x] = 1
                            break
            for y in range(S):
                y0, y1 = max(0, y - dil_r), min(last, y + dil_r)
                r_off = y * S
                for x in range(S):
                    for ky in range(y0, y1 + 1):
                        if tmp_h[ky * S + x]:
                            cav_hint[r_off + x] = 1
                            break

    sigma_near = _f32_scalar(_f32_scalar(14.0) * s_ratio)
    sigma_far = _f32_scalar(_f32_scalar(56.0) * s_ratio)
    denom_near = _f32_scalar(_f32_scalar(2.0) * _f32_scalar(sigma_near * sigma_near))
    denom_far = _f32_scalar(_f32_scalar(2.0) * _f32_scalar(sigma_far * sigma_far))
    w_near = _f32_scalar(0.28)
    w_far = _f32_scalar(0.42)
    w_cav = _f32_scalar(0.30)

    ch_t = [0.0] * plane_n
    for y in range(S):
        yf = _f32_scalar(float(y))
        dy_t = _f32_scalar(yf - ty_f)
        dy_t2 = _f32_scalar(dy_t * dy_t)
        dy_e = _f32_scalar(yf - cy_eff)
        dy_e2 = _f32_scalar(dy_e * dy_e)
        r_off = y * S
        for x in range(S):
            xf = _f32_scalar(float(x))
            dx_t = _f32_scalar(xf - tx_f)
            d2_t = _f32_scalar(_f32_scalar(dx_t * dx_t) + dy_t2)
            dx_e = _f32_scalar(xf - cx_eff)
            d2_e = _f32_scalar(_f32_scalar(dx_e * dx_e) + dy_e2)
            idx = r_off + x
            cav_add = w_cav if (valid_cavity and cav_hint[idx]) else 0.0
            ch_t[idx] = _f32_scalar(
                _f32_scalar(w_near * _f32_scalar(math.exp(-d2_t / denom_near)))
                + _f32_scalar(w_far * _f32_scalar(math.exp(-d2_e / denom_far)))
                + cav_add
            )

    out = ch_r + ch_g + ch_b + ch_t
    if in_channels == 5:
        if is_color_page and chroma_wall is not None:
            for i in range(plane_n):
                inv_w = 255 - chroma_wall[i]
                if inv_w < luma_u8[i]:
                    luma_u8[i] = inv_w
        ch4 = compute_corner_safe_geodesic_ch4_luma_py(
            bytes(luma_u8),
            S,
            float(_round_half_up_f32(tx_f)),
            float(_round_half_up_f32(ty_f)),
        )
        out.extend(ch4)
    return out


def build_v4_input_5ch_rgba_cpp(
    rgba_bytes: bytes,
    S: int,
    tap_x: float,
    tap_y: float,
    in_channels: int = DEFAULT_V4_IN_CHANNELS,
    invert_luma: int = 0,
    *,
    prefer_repo_core: bool = True,
    cache_dir: Optional[Path] = None,
) -> Optional[List[float]]:
    """
    Invoke compiled C++17 `bubbleBuildMicroUNetInputRgbaV4` (preferred when repo JNI sources exist and
    `S in {256, 320, 384}`) or inline `ma_build_v4_input_rgba` on raw RGBA bytes (works without numpy).
    """
    if S < 16 or in_channels not in (4, 5):
        raise ValueError(f"Invalid S={S} or in_channels={in_channels}")
    plane_n = S * S
    if len(rgba_bytes) != plane_n * 4:
        raise ValueError(f"Expected {plane_n * 4} RGBA bytes for {S}x{S}, got {len(rgba_bytes)}")

    in_buf = (ctypes.c_uint8 * (plane_n * 4)).from_buffer_copy(rgba_bytes)
    out_buf = (ctypes.c_float * (in_channels * plane_n))()

    if prefer_repo_core and S in (256, 320, 384):
        core_lib = _load_bubble_core_v4_cpp_lib(cache_dir=cache_dir)
        if core_lib is not None:
            rc = core_lib.bubbleBuildMicroUNetInputRgbaV4(
                in_buf,
                S * 4,
                int(S),
                int(in_channels),
                ctypes.c_float(float(tap_x)),
                ctypes.c_float(float(tap_y)),
                ctypes.c_uint8(1 if invert_luma else 0),
                out_buf,
            )
            if rc != 0:
                raise RuntimeError(f"C++ bubbleBuildMicroUNetInputRgbaV4 failed with rc={rc}")
            return list(out_buf)

    inline_lib = _load_geodesic_ch4_cpp_lib(cache_dir=cache_dir)
    if inline_lib is None:
        return None
    rc = inline_lib.ma_build_v4_input_rgba(
        in_buf,
        S * 4,
        int(S),
        int(in_channels),
        ctypes.c_float(float(tap_x)),
        ctypes.c_float(float(tap_y)),
        ctypes.c_uint8(1 if invert_luma else 0),
        out_buf,
    )
    if rc != 0:
        raise RuntimeError(f"C++ ma_build_v4_input_rgba failed with rc={rc}")
    return list(out_buf)


def rgb_bytes_to_bt709_luma_bytes(rgb_bytes: bytes, size: int) -> bytes:
    """Bit-exact BT.709 integer luma: ((54*R + 183*G + 19*B + 128) >> 8)."""
    n = size * size
    if len(rgb_bytes) != n * 3:
        raise ValueError(f"Expected {n * 3} RGB bytes for {size}x{size}, got {len(rgb_bytes)}")
    out = bytearray(n)
    for i in range(n):
        off = i * 3
        out[i] = (54 * rgb_bytes[off] + 183 * rgb_bytes[off + 1] + 19 * rgb_bytes[off + 2] + 128) >> 8
    return bytes(out)


def compute_corner_safe_geodesic_ch4_luma_py(luma_bytes: bytes, S: int, tap_x: float, tap_y: float) -> List[float]:
    """
    Pure-Python bit-exact reference of C++17 `bubbleComputeCornerSafeGeodesicCh4` (works with zero numpy!).
    Input: `luma_bytes` of length S*S (`uint8`). Returns flat list of `S*S` float values.
    """
    n = S * S
    if len(luma_bytes) != n:
        raise ValueError(f"Expected {n} luma bytes for {S}x{S}, got {len(luma_bytes)}")

    raw_dark = [255 - b for b in luma_bytes]
    dil = [0] * n
    for y in range(S):
        y0 = y - 1 if y > 0 else 0
        y2 = y + 1 if y + 1 < S else S - 1
        r0 = y0 * S
        r1 = y * S
        r2 = y2 * S
        for x in range(S):
            x0 = x - 1 if x > 0 else 0
            x2 = x + 1 if x + 1 < S else S - 1
            dil[r1 + x] = max(
                raw_dark[r0 + x0],
                raw_dark[r0 + x],
                raw_dark[r0 + x2],
                raw_dark[r1 + x0],
                raw_dark[r1 + x],
                raw_dark[r1 + x2],
                raw_dark[r2 + x0],
                raw_dark[r2 + x],
                raw_dark[r2 + x2],
            )

    closed = [0] * n
    for y in range(S):
        y0 = y - 1 if y > 0 else 0
        y2 = y + 1 if y + 1 < S else S - 1
        r0 = y0 * S
        r1 = y * S
        r2 = y2 * S
        for x in range(S):
            x0 = x - 1 if x > 0 else 0
            x2 = x + 1 if x + 1 < S else S - 1
            mn = min(
                dil[r0 + x0],
                dil[r0 + x],
                dil[r0 + x2],
                dil[r1 + x0],
                dil[r1 + x],
                dil[r1 + x2],
                dil[r2 + x0],
                dil[r2 + x],
                dil[r2 + x2],
            )
            rd = raw_dark[r1 + x]
            closed[r1 + x] = rd if rd > mn else ((rd * 179 + mn * 77) >> 8)

    dist = [1e9] * n
    tx = max(0, min(S - 1, int(math.floor(float(tap_x) + 0.5))))
    ty = max(0, min(S - 1, int(math.floor(float(tap_y) + 0.5))))
    dist[ty * S + tx] = 0.0

    k_barrier_scale = 24.0 / (255.0 * 255.0)
    k_diag = 1.41421356

    for _pass in (0, 1):
        # Forward TL -> BR
        for y in range(S):
            row = y * S
            row_up = (y - 1) * S
            for x in range(S):
                idx = row + x
                d_cur = float(closed[idx])
                w_self = d_cur * d_cur * k_barrier_scale
                cur = dist[idx]
                if x > 0:
                    c = dist[idx - 1] + 1.0 + w_self
                    if c < cur:
                        cur = c
                if y > 0:
                    c = dist[row_up + x] + 1.0 + w_self
                    if c < cur:
                        cur = c
                if x > 0 and y > 0:
                    flank = float(max(closed[idx - 1], closed[row_up + x]))
                    m = d_cur if d_cur >= flank else flank
                    w_corner = min(36.0, m * m * k_barrier_scale)
                    c = dist[row_up + x - 1] + k_diag + w_corner
                    if c < cur:
                        cur = c
                if x + 1 < S and y > 0:
                    flank = float(max(closed[idx + 1], closed[row_up + x]))
                    m = d_cur if d_cur >= flank else flank
                    w_corner = min(36.0, m * m * k_barrier_scale)
                    c = dist[row_up + x + 1] + k_diag + w_corner
                    if c < cur:
                        cur = c
                dist[idx] = cur
        # Backward BR -> TL
        for y in range(S - 1, -1, -1):
            row = y * S
            row_dn = (y + 1) * S
            for x in range(S - 1, -1, -1):
                idx = row + x
                d_cur = float(closed[idx])
                w_self = d_cur * d_cur * k_barrier_scale
                cur = dist[idx]
                if x + 1 < S:
                    c = dist[idx + 1] + 1.0 + w_self
                    if c < cur:
                        cur = c
                if y + 1 < S:
                    c = dist[row_dn + x] + 1.0 + w_self
                    if c < cur:
                        cur = c
                if x + 1 < S and y + 1 < S:
                    flank = float(max(closed[idx + 1], closed[row_dn + x]))
                    m = d_cur if d_cur >= flank else flank
                    w_corner = min(36.0, m * m * k_barrier_scale)
                    c = dist[row_dn + x + 1] + k_diag + w_corner
                    if c < cur:
                        cur = c
                if x > 0 and y + 1 < S:
                    flank = float(max(closed[idx - 1], closed[row_dn + x]))
                    m = d_cur if d_cur >= flank else flank
                    w_corner = min(36.0, m * m * k_barrier_scale)
                    c = dist[row_dn + x - 1] + k_diag + w_corner
                    if c < cur:
                        cur = c
                dist[idx] = cur

    inv_tau = 1.0 / (0.38 * float(S))
    out = [0.0] * n
    for i in range(n):
        u = dist[i] * inv_tau
        if u > 16.0:
            u = 16.0
        out[i] = 1.0 / (1.0 + u + 0.48 * u * u + 0.10 * u * u * u)
    return out


def compute_corner_safe_geodesic_ch4_luma_cpp(
    luma_bytes: bytes, S: int, tap_x: float, tap_y: float, cache_dir: Optional[Path] = None
) -> Optional[List[float]]:
    """Invoke compiled C++17 `libma_geodesic_ch4.so` on raw luma bytes (works even without numpy)."""
    lib = _load_geodesic_ch4_cpp_lib(cache_dir=cache_dir)
    if lib is None:
        return None
    n = S * S
    if len(luma_bytes) != n:
        raise ValueError(f"Expected {n} luma bytes for {S}x{S}, got {len(luma_bytes)}")
    in_buf = (ctypes.c_uint8 * n).from_buffer_copy(luma_bytes)
    out_buf = (ctypes.c_float * n)()
    rc = lib.ma_compute_corner_safe_geodesic_ch4_luma(in_buf, int(S), float(tap_x), float(tap_y), out_buf)
    if rc != 0:
        raise RuntimeError(f"C++ geodesic ch4 failed with rc={rc}")
    return list(out_buf)


def compute_corner_safe_geodesic_ch4(
    rgb_or_luma: Any,
    tap_x: float,
    tap_y: float,
    *,
    force_python: bool = False,
) -> Any:
    """
    Bit-exact Corner-Safe Geodesic Channel-4 (`ch4`) matching C++17 `bubbleComputeCornerSafeGeodesicCh4`.
    Accepts `np.ndarray` of shape `(S, S, 3)` uint8 RGB or `(S, S)` uint8 BT.709 luma,
    returns `np.ndarray` `(S, S)` float32 (or flat `List[float]` if numpy is unavailable).
    Auto-uses compiled C++17 shared library (`< 0.3 ms` per 384x384 crop) with pure-Python fallback.
    """
    if not HAS_ML_DEPS or not isinstance(rgb_or_luma, np.ndarray):
        if isinstance(rgb_or_luma, (bytes, bytearray)):
            n_b = len(rgb_or_luma)
            side = int(round(math.sqrt(n_b)))
            if side * side == n_b:
                if not force_python:
                    cpp_res = compute_corner_safe_geodesic_ch4_luma_cpp(bytes(rgb_or_luma), side, tap_x, tap_y)
                    if cpp_res is not None:
                        return cpp_res
                return compute_corner_safe_geodesic_ch4_luma_py(bytes(rgb_or_luma), side, tap_x, tap_y)
            side_rgb = int(round(math.sqrt(n_b // 3)))
            if side_rgb * side_rgb * 3 == n_b:
                luma_b = rgb_bytes_to_bt709_luma_bytes(bytes(rgb_or_luma), side_rgb)
                if not force_python:
                    cpp_res = compute_corner_safe_geodesic_ch4_luma_cpp(luma_b, side_rgb, tap_x, tap_y)
                    if cpp_res is not None:
                        return cpp_res
                return compute_corner_safe_geodesic_ch4_luma_py(luma_b, side_rgb, tap_x, tap_y)
        raise TypeError("Expected square uint8 RGB/luma ndarray (or raw bytes when numpy unavailable)")

    arr = np.ascontiguousarray(rgb_or_luma, dtype=np.uint8)
    if arr.ndim == 3:
        h, w, c = arr.shape
        if h != w or c != 3:
            raise ValueError(f"Expected square RGB (S, S, 3), got {arr.shape}")
        S = int(h)
        if not force_python:
            lib = _load_geodesic_ch4_cpp_lib()
            if lib is not None:
                out = np.empty((S, S), dtype=np.float32)
                rc = lib.ma_compute_corner_safe_geodesic_ch4_rgb(
                    arr.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                    S,
                    ctypes.c_float(float(tap_x)),
                    ctypes.c_float(float(tap_y)),
                    out.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                )
                if rc == 0:
                    return out
        r = arr[:, :, 0].astype(np.int32)
        g = arr[:, :, 1].astype(np.int32)
        b = arr[:, :, 2].astype(np.int32)
        luma = ((54 * r + 183 * g + 19 * b + 128) >> 8).astype(np.uint8)
    elif arr.ndim == 2:
        h, w = arr.shape
        if h != w:
            raise ValueError(f"Expected square luma (S, S), got {arr.shape}")
        S = int(h)
        luma = arr
        if not force_python:
            lib = _load_geodesic_ch4_cpp_lib()
            if lib is not None:
                out = np.empty((S, S), dtype=np.float32)
                rc = lib.ma_compute_corner_safe_geodesic_ch4_luma(
                    luma.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                    S,
                    ctypes.c_float(float(tap_x)),
                    ctypes.c_float(float(tap_y)),
                    out.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                )
                if rc == 0:
                    return out
    else:
        raise ValueError(f"Expected 2D luma or 3D RGB array, got shape {arr.shape}")

    flat_py = compute_corner_safe_geodesic_ch4_luma_py(luma.tobytes(), S, tap_x, tap_y)
    return np.asarray(flat_py, dtype=np.float32).reshape(S, S)


# ------------------------------------------------------------------------------
# 0c. Pure-Python Testable Logic for 3-Gate & Gold Val Isolation
# ------------------------------------------------------------------------------

def select_gold_val_page_names_deterministic(
    val_page_scores: Sequence[Tuple[str, str, float, int]],
    train_books: Sequence[str],
    n_pages: int = GOLD_VAL_REAL_PAGES,
    min_balloons_per_page: int = 3,
    seed: int = GOLD_VAL_SEED,
) -> List[str]:
    """
    Deterministically select `n_pages` crisp real MS92 pages from `val_books`, enforcing strict
    book-level disjointness from `train_books`.
    `val_page_scores`: list of (file_name, book, alignment_score, balloon_count).
    """
    train_book_set = set(train_books)
    eligible: List[Tuple[str, str, float, int]] = []
    fallback: List[Tuple[str, str, float, int]] = []
    for fname, book, score, cnt in val_page_scores:
        if book in train_book_set:
            raise ValueError(f"ISOLATION BREACH: val page {fname} belongs to train book {book!r}")
        rec = (fname, book, float(score), int(cnt))
        if cnt >= min_balloons_per_page:
            eligible.append(rec)
        else:
            fallback.append(rec)

    def _tie_key(fname: str) -> int:
        return int.from_bytes(hashlib.sha256(f"{seed}:{fname}".encode("utf-8")).digest()[:8], "little")

    eligible.sort(key=lambda r: (-round(r[2], 6), _tie_key(r[0]), r[0]))
    fallback.sort(key=lambda r: (-round(r[2], 6), _tie_key(r[0]), r[0]))
    chosen = [r[0] for r in eligible[:n_pages]]
    if len(chosen) < n_pages:
        chosen.extend([r[0] for r in fallback[: n_pages - len(chosen)]])
    return chosen


def evaluate_three_gate_scalars_py(
    m_bar_inter_coarse: int,
    m_bar_union_coarse: int,
    area_m_bar: int,
    area_coarse: int,
    pairwise_ious: Tuple[float, float, float],
) -> Dict[str, Any]:
    """Pure-Python scalar evaluator for Gate-A and Gate-B invariants."""
    iou_a = float(m_bar_inter_coarse) / float(max(1, m_bar_union_coarse))
    area_ratio = float(area_m_bar) / float(max(1, area_coarse))
    gate_a_pass = (iou_a >= GATE_A_MIN_IOU) and (GATE_A_MIN_AREA_RATIO <= area_ratio <= GATE_A_MAX_AREA_RATIO)
    min_pw_iou = min(float(x) for x in pairwise_ious)
    gate_b_pass = min_pw_iou >= GATE_B_MIN_PAIRWISE_IOU
    return {
        "iou_a": iou_a,
        "area_ratio": area_ratio,
        "gate_a_pass": gate_a_pass,
        "min_pairwise_iou": min_pw_iou,
        "gate_b_pass": gate_b_pass,
    }


# ==============================================================================
# ML / PyTorch / OpenCV Implementation (Active on Colab & ML Hosts)
# ==============================================================================

if HAS_ML_DEPS:

    # --------------------------------------------------------------------------
    # 1. Exact 5-Channel Input Builder (C++17 `bubbleBuildMicroUNetInputRgbaV4` parity
    #    with `P95(cMag) >= 28` Color-Page Chroma Barrier + 0-LSB B&W fidelity)
    # --------------------------------------------------------------------------

    def build_v4_input_5ch(
        rgb: np.ndarray,
        tx: float,
        ty: float,
        grid_x: Optional[np.ndarray] = None,
        grid_y: Optional[np.ndarray] = None,
        in_channels: int = DEFAULT_V4_IN_CHANNELS,
        force_python_ch4: bool = False,
        invert_luma: int = 0,
    ) -> np.ndarray:
        """
        Build exact `[in_channels, S, S]` float32 input matching C++17 `bubbleBuildMicroUNetInputRgbaV4`:
          - ch0..2: R/255, G/255, B/255 (after optional invert_luma)
          - ch3   : Hybrid Cavity-Aware Tap Map + Color-Page `(Y, Co, Cg)` boost when `P95(cMag) >= 28`
          - ch4   : Corner-Safe Geodesic Transform with `min(luma, 255 - chromaWall)` when `P95(cMag) >= 28`
                    (0-LSB identical to B&W luma-only path when `P95(cMag) < 28`).
        Prefers compiled C++17 `bubbleBuildMicroUNetInputRgbaV4` (in-repo) or inline `ma_build_v4_input_rgb`,
        with pure-Python fallback `build_v4_input_5ch_rgba_py` matching C++17 within `< 1e-6`.
        """
        arr = np.ascontiguousarray(rgb, dtype=np.uint8)
        if arr.ndim != 3 or arr.shape[0] != arr.shape[1] or arr.shape[2] not in (3, 4):
            raise ValueError(f"Expected square RGB/RGBA (S, S, 3|4), got {arr.shape}")
        S = int(arr.shape[0])
        is_rgba = arr.shape[2] == 4
        if not force_python_ch4:
            if S in (256, 320, 384):
                core_lib = _load_bubble_core_v4_cpp_lib()
                if core_lib is not None:
                    if is_rgba:
                        rgba_arr = arr
                    else:
                        rgba_arr = np.empty((S, S, 4), dtype=np.uint8)
                        rgba_arr[:, :, :3] = arr
                        rgba_arr[:, :, 3] = 255
                    out = np.empty((in_channels, S, S), dtype=np.float32)
                    rc = core_lib.bubbleBuildMicroUNetInputRgbaV4(
                        rgba_arr.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                        S * 4,
                        S,
                        int(in_channels),
                        ctypes.c_float(float(tx)),
                        ctypes.c_float(float(ty)),
                        ctypes.c_uint8(1 if invert_luma else 0),
                        out.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                    )
                    if rc == 0:
                        return out
            inline_lib = _load_geodesic_ch4_cpp_lib()
            if inline_lib is not None:
                out = np.empty((in_channels, S, S), dtype=np.float32)
                if is_rgba:
                    rc = inline_lib.ma_build_v4_input_rgba(
                        arr.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                        S * 4,
                        S,
                        int(in_channels),
                        ctypes.c_float(float(tx)),
                        ctypes.c_float(float(ty)),
                        ctypes.c_uint8(1 if invert_luma else 0),
                        out.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                    )
                else:
                    rc = inline_lib.ma_build_v4_input_rgb(
                        arr.ctypes.data_as(ctypes.POINTER(ctypes.c_uint8)),
                        S,
                        int(in_channels),
                        ctypes.c_float(float(tx)),
                        ctypes.c_float(float(ty)),
                        ctypes.c_uint8(1 if invert_luma else 0),
                        out.ctypes.data_as(ctypes.POINTER(ctypes.c_float)),
                    )
                if rc == 0:
                    return out

        rgba_bytes = arr.tobytes() if is_rgba else rgb_bytes_to_rgba_bytes(arr.tobytes(), S)
        flat = build_v4_input_5ch_rgba_py(
            rgba_bytes, S, float(tx), float(ty), in_channels=in_channels, invert_luma=invert_luma
        )
        return np.asarray(flat, dtype=np.float32).reshape(in_channels, S, S)

    def build_analytic_golden_input_v4(
        input_size: int = DEFAULT_V4_INPUT_SIZE,
        in_channels: int = DEFAULT_V4_IN_CHANNELS,
    ) -> Tuple[np.ndarray, Dict[str, Any]]:
        """
        Pure analytic SxSx5 v4 golden fixture:
          - ch0..3 are 100% identical to `build_analytic_golden_input_v3(input_size)`.
          - ch4 is bit-exact `compute_corner_safe_geodesic_ch4(canvas, ec_x, ec_y)`.
        """
        inp4, meta3 = v3.build_analytic_golden_input_v3(input_size)
        if in_channels == 4:
            meta4 = dict(meta3)
            meta4["kind"] = "analytic_oval_strokes_v4_4ch"
            meta4["inChannels"] = 4
            return inp4, meta4
        S = int(input_size)
        canvas = np.clip(np.round(inp4[0:3].transpose(1, 2, 0) * 255.0), 0, 255).astype(np.uint8)
        ec_x, ec_y = float(meta3["tapSeed"][0]), float(meta3["tapSeed"][1])
        ch4 = compute_corner_safe_geodesic_ch4(canvas, ec_x, ec_y)
        inp5 = np.empty((5, S, S), dtype=np.float32)
        inp5[0:4] = inp4
        inp5[4] = ch4
        meta4 = dict(meta3)
        meta4["kind"] = "analytic_oval_strokes_v4"
        meta4["inChannels"] = 5
        meta4["geodesicCh4"] = {
            "enabled": True,
            "barrierScale": 24.0 / (255.0 * 255.0),
            "diagCost": 1.41421356,
            "cornerCap": 36.0,
            "passes": 2,
            "tauRatio": 0.38,
            "uCap": 16.0,
        }
        return inp5, meta4

    # --------------------------------------------------------------------------
    # 2. W8A32 QAT FakeQuant STE + TinyBottleneckMHSA + BubbleMicroUNetV4
    # --------------------------------------------------------------------------

    def fake_quant_per_channel_int8_ste(w: torch.Tensor) -> torch.Tensor:
        """
        Per-output-channel symmetric INT8 STE FakeQuant matching exact `.mabm` W8A32 export:
          max_abs = max(|w|, dim=out_flat).clamp_min(1e-6)
          scale_f16 = (max_abs / 127.0).clamp(1e-6, 65504.0).to(float16).clamp_min(1e-6)
          w_q = round(w / scale_f32).clamp(-127, 127) * scale_f32
        """
        orig_dtype = w.dtype
        wf = w.float()
        c_out = wf.shape[0]
        flat = wf.reshape(c_out, -1)
        with torch.no_grad():
            max_abs = flat.abs().amax(dim=1).clamp_min(1e-6)
            scale_raw = (max_abs / 127.0).clamp(min=1e-6, max=65504.0)
            scale_f16 = scale_raw.to(torch.float16)
            min_f16 = torch.tensor(1e-6, dtype=torch.float16, device=wf.device)
            scale_f16 = torch.maximum(scale_f16, min_f16)
            scale_f32 = scale_f16.float().unsqueeze(1)
            q = torch.round(flat / scale_f32).clamp(-127.0, 127.0)
            dequant = (q * scale_f32).reshape_as(wf)
        return (wf + (dequant - wf).detach()).to(orig_dtype)

    def _torch_load_trusted(path: Path, map_location: Any = "cpu") -> Any:
        """PyTorch 2.6+ safe wrapper for loading our own local training checkpoints."""
        try:
            return torch.load(path, map_location=map_location, weights_only=False)
        except TypeError:
            return torch.load(path, map_location=map_location)

    def _qat_conv_bn_forward(
        x: torch.Tensor,
        conv: nn.Conv2d,
        bn: nn.BatchNorm2d,
        qat_enabled: bool,
    ) -> torch.Tensor:
        if not qat_enabled:
            return bn(conv(x))

        # Apply W8A32 per-output-channel FakeQuant directly to the effective BN-folded weight!
        if bn.training:
            with torch.no_grad():
                y_pre = F.conv2d(
                    x.detach(),
                    conv.weight.detach().to(x.dtype),
                    None,
                    conv.stride,
                    conv.padding,
                    conv.dilation,
                    conv.groups,
                )
                y_f32 = y_pre.float()
                b_mean = y_f32.mean(dim=(0, 2, 3))
                b_var = y_f32.var(dim=(0, 2, 3), unbiased=False)
                if bn.track_running_stats:
                    n_el = max(2, y_f32.numel() // y_f32.shape[1])
                    unbiased_var = b_var * (float(n_el) / float(n_el - 1))
                    if bn.momentum is None:
                        bn.num_batches_tracked.add_(1)
                        mom = 1.0 / float(bn.num_batches_tracked.item())
                    else:
                        bn.num_batches_tracked.add_(1)
                        mom = float(bn.momentum)
                    bn.running_mean.mul_(1.0 - mom).add_(b_mean.to(bn.running_mean.dtype) * mom)
                    bn.running_var.mul_(1.0 - mom).add_(unbiased_var.to(bn.running_var.dtype) * mom)
            mean_use = b_mean
            var_use = b_var
        else:
            mean_use = bn.running_mean.float()
            var_use = bn.running_var.float()

        scale_bn = bn.weight.float() / torch.sqrt(var_use + float(bn.eps))
        w_eff = conv.weight.float() * scale_bn.view(-1, 1, 1, 1)
        b_eff = bn.bias.float() - mean_use * scale_bn
        w_eff_q = fake_quant_per_channel_int8_ste(w_eff)
        return F.conv2d(
            x,
            w_eff_q.to(x.dtype),
            b_eff.to(x.dtype),
            conv.stride,
            conv.padding,
            conv.dilation,
            conv.groups,
        )

    def _qat_conv_bias_forward(x: torch.Tensor, conv: nn.Conv2d, qat_enabled: bool) -> torch.Tensor:
        if not qat_enabled:
            return conv(x)
        w_q = fake_quant_per_channel_int8_ste(conv.weight).to(x.dtype)
        b = conv.bias.to(x.dtype) if conv.bias is not None else None
        return F.conv2d(x, w_q, b, conv.stride, conv.padding, conv.dilation, conv.groups)

    class DSConvBlockV4(nn.Module):
        """Depthwise 3x3 + BN + SiLU -> Pointwise 1x1 + BN + SiLU (BN-folded QAT aware)."""

        def __init__(self, in_ch: int, out_ch: int, stride: int = 1):
            super().__init__()
            self.dw = nn.Conv2d(in_ch, in_ch, 3, stride=stride, padding=1, groups=in_ch, bias=False)
            self.dw_bn = nn.BatchNorm2d(in_ch)
            self.pw = nn.Conv2d(in_ch, out_ch, 1, stride=1, padding=0, bias=False)
            self.pw_bn = nn.BatchNorm2d(out_ch)
            self.act = nn.SiLU(inplace=True)
            self.qat_enabled = False

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            y = self.act(_qat_conv_bn_forward(x, self.dw, self.dw_bn, self.qat_enabled))
            return self.act(_qat_conv_bn_forward(y, self.pw, self.pw_bn, self.qat_enabled))

    class DSResBlockV4(nn.Module):
        """Depthwise 3x3(d) + BN + SiLU -> Pointwise 1x1 + BN (LINEAR) -> SiLU(x + h) (BN-folded QAT aware)."""

        def __init__(self, ch: int, dilation: int = 1):
            super().__init__()
            self.dilation = int(dilation)
            self.dw = nn.Conv2d(ch, ch, 3, stride=1, padding=self.dilation, dilation=self.dilation, groups=ch, bias=False)
            self.dw_bn = nn.BatchNorm2d(ch)
            self.pw = nn.Conv2d(ch, ch, 1, stride=1, padding=0, bias=False)
            self.pw_bn = nn.BatchNorm2d(ch)
            self.act = nn.SiLU(inplace=True)
            self.qat_enabled = False

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            y = self.act(_qat_conv_bn_forward(x, self.dw, self.dw_bn, self.qat_enabled))
            h = _qat_conv_bn_forward(y, self.pw, self.pw_bn, self.qat_enabled)
            return F.silu(x + h)

    @functools.lru_cache(maxsize=16)
    def _cached_2d_sincos_posembed_np(h: int, w: int, d_attn: int) -> np.ndarray:
        """Exact float32 `[d_attn, h*w]` deterministic 2D SinCos PosEmbed matching C++17."""
        q_dim = d_attn // 4
        k = np.arange(q_dim, dtype=np.float64)
        inv_freq = np.exp(-9.21034037 * k / float(q_dim))  # [q_dim]
        yy, xx = np.meshgrid(
            np.arange(h, dtype=np.float64) * (24.0 / float(h)),
            np.arange(w, dtype=np.float64) * (24.0 / float(w)),
            indexing="ij",
        )
        py = yy.reshape(-1)[None, :]  # [1, N]
        px = xx.reshape(-1)[None, :]  # [1, N]
        ang_y = inv_freq[:, None] * py  # [q_dim, N]
        ang_x = inv_freq[:, None] * px  # [q_dim, N]
        pe = np.concatenate([np.sin(ang_y), np.cos(ang_y), np.sin(ang_x), np.cos(ang_x)], axis=0)
        return pe.astype(np.float32)

    class TinyBottleneckMHSA(nn.Module):
        """
        Bottleneck Multi-Head Self-Attention at S/16 (zero learnable pos-embed weights):
          - qkv = Conv1x1(cb -> 3*d_attn, bias=False) + BN (folded at export)
          - Deterministic 2D SinCos PosEmbed added to Q and K (V untouched)
          - Multi-head attention (num_heads=4, hd=d_attn//num_heads, scale=1/sqrt(hd))
          - proj = Conv1x1(d_attn -> cb, bias=False) + BN (folded at export)
          - Residual: x_out = x + proj(out) (NO extra activation after residual add!)
        """

        def __init__(self, cb: int = 320, d_attn: int = 64, num_heads: int = 4):
            super().__init__()
            if (
                d_attn < 16
                or d_attn > 128
                or (d_attn % 4) != 0
                or num_heads not in ALLOWED_V4_NUM_HEADS
                or (d_attn % num_heads) != 0
            ):
                raise ValueError(f"Invalid TinyBottleneckMHSA(cb={cb}, d_attn={d_attn}, num_heads={num_heads})")
            self.cb = int(cb)
            self.d_attn = int(d_attn)
            self.num_heads = int(num_heads)
            self.head_dim = self.d_attn // self.num_heads
            self.scale = 1.0 / math.sqrt(float(self.head_dim))

            self.qkv = nn.Conv2d(self.cb, 3 * self.d_attn, 1, stride=1, padding=0, bias=False)
            self.qkv_bn = nn.BatchNorm2d(3 * self.d_attn)
            self.proj = nn.Conv2d(self.d_attn, self.cb, 1, stride=1, padding=0, bias=False)
            self.proj_bn = nn.BatchNorm2d(self.cb)
            nn.init.constant_(self.proj_bn.weight, 0.1)
            self.qat_enabled = False
            self._pe_cache: Dict[Tuple[int, int, str], torch.Tensor] = {}

        def _get_pe(self, h: int, w: int, device: torch.device) -> torch.Tensor:
            key = (h, w, str(device))
            cached = self._pe_cache.get(key)
            if cached is not None:
                return cached
            pe_np = _cached_2d_sincos_posembed_np(h, w, self.d_attn)
            pe_t = torch.from_numpy(pe_np).to(device=device, dtype=torch.float32).unsqueeze(0)  # [1, d_attn, N]
            self._pe_cache[key] = pe_t
            return pe_t

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            bsz, _c, h, w = x.shape
            n = h * w
            qkv = _qat_conv_bn_forward(x, self.qkv, self.qkv_bn, self.qat_enabled)
            with torch.amp.autocast("cuda", enabled=False):
                qkv_f = qkv.float()
                q = qkv_f[:, 0 : self.d_attn].reshape(bsz, self.d_attn, n)
                k = qkv_f[:, self.d_attn : 2 * self.d_attn].reshape(bsz, self.d_attn, n)
                v = qkv_f[:, 2 * self.d_attn : 3 * self.d_attn].reshape(bsz, self.d_attn, n)

                pe = self._get_pe(h, w, x.device)
                q = q + pe
                k = k + pe

                qh = q.reshape(bsz, self.num_heads, self.head_dim, n)
                kh = k.reshape(bsz, self.num_heads, self.head_dim, n)
                vh = v.reshape(bsz, self.num_heads, self.head_dim, n)

                scores = torch.matmul(qh.transpose(-2, -1), kh) * self.scale  # [B, H, N, N]
                attn = F.softmax(scores, dim=-1)
                out_h = torch.matmul(vh, attn.transpose(-2, -1))  # [B, H, hd, N]
                out = out_h.reshape(bsz, self.d_attn, h, w).to(x.dtype)

            proj_out = _qat_conv_bn_forward(out, self.proj, self.proj_bn, self.qat_enabled)
            return x + proj_out

    class BubbleMicroUNetV4(nn.Module):
        """
        BubbleMicroUNet v4 (`version=2, archId=4`, 37 export conv layers at default nBot=3, dAttn=64):
          - Input : [B, 5, S, S] float32 in [0, 1] -> (R, G, B, HybridCavityTapV3, CornerSafeGeodesicCh4)
          - Output: logits [B, 3, S, S] -> (logits_sticker, logits_own_rim, logits_neck_wall)
                    plus training-only `aux_boundary_head` when `return_aux=True` (omitted from export).
        """

        def __init__(self, spec: Optional[Arch4Spec] = None):
            super().__init__()
            self.spec = spec if spec is not None else Arch4Spec()
            c0, c1, c2, c3, cb = self.spec.channels
            cr = self.spec.cr
            in_ch = self.spec.in_channels
            out_ch = self.spec.out_channels
            self.act = nn.SiLU(inplace=True)
            self.qat_enabled = False

            # 1. enc0 (S x S)
            self.enc0_conv = nn.Conv2d(in_ch, c0, 3, stride=1, padding=1, bias=False)
            self.enc0_bn = nn.BatchNorm2d(c0)
            self.enc0_res = DSResBlockV4(c0, dilation=1)

            # 2..4. enc1..enc3 (S/2, S/4, S/8)
            self.down1 = DSConvBlockV4(c0, c1, stride=2)
            self.enc1_res = DSResBlockV4(c1, dilation=1)
            self.down2 = DSConvBlockV4(c1, c2, stride=2)
            self.enc2_res = DSResBlockV4(c2, dilation=1)
            self.down3 = DSConvBlockV4(c2, c3, stride=2)
            self.enc3_res = DSResBlockV4(c3, dilation=1)

            # 5. bottleneck (S/16): down4 + nBot * DSResBlock(cb, d=(1,2,4,6)[:nBot])
            self.down4 = DSConvBlockV4(c3, cb, stride=2)
            self.bot_blocks = nn.ModuleList([DSResBlockV4(cb, dilation=d) for d in self.spec.bot_dilations])

            # 6. TinyBottleneckMHSA at S/16
            self.mhsa: Optional[TinyBottleneckMHSA] = (
                TinyBottleneckMHSA(cb=cb, d_attn=self.spec.d_attn, num_heads=self.spec.num_heads)
                if self.spec.d_attn > 0
                else None
            )

            # 7..9. decoder (S/8, S/4, S/2)
            self.dec3 = DSConvBlockV4(cb + c3, c3, stride=1)
            self.dec2 = DSConvBlockV4(c3 + c2, c2, stride=1)
            self.dec1 = DSConvBlockV4(c2 + c1, c1, stride=1)

            # 10. refine (S x S)
            self.refine_proj = nn.Conv2d(c1 + c0 + in_ch, cr, 1, stride=1, padding=0, bias=False)
            self.refine_proj_bn = nn.BatchNorm2d(cr)
            self.refine_res1 = DSResBlockV4(cr, dilation=1)
            self.refine_res2 = DSResBlockV4(cr, dilation=2)

            # 11. head (S x S)
            self.head = nn.Conv2d(cr, out_ch, 1, stride=1, padding=0, bias=True)

            # Training-only auxiliary boundary head (explicitly omitted from .mabm export)
            self.aux_boundary_head = nn.Conv2d(cr, 1, 1, stride=1, padding=0, bias=True)

        def enable_qat(self, enabled: bool = True) -> None:
            """Toggle per-output-channel symmetric INT8 STE FakeQuant across all 37 export conv layers."""
            flag = bool(enabled)
            self.qat_enabled = flag
            for mod in self.modules():
                if mod is not self and hasattr(mod, "qat_enabled"):
                    mod.qat_enabled = flag

        def forward(self, x: torch.Tensor, return_aux: bool = False) -> Any:
            s0 = self.enc0_res(self.act(_qat_conv_bn_forward(x, self.enc0_conv, self.enc0_bn, self.qat_enabled)))
            s1 = self.enc1_res(self.down1(s0))
            s2 = self.enc2_res(self.down2(s1))
            s3 = self.enc3_res(self.down3(s2))
            b = self.down4(s3)
            for blk in self.bot_blocks:
                b = blk(b)
            if self.mhsa is not None:
                b = self.mhsa(b)

            u3 = self.dec3(torch.cat([F.interpolate(b, scale_factor=2.0, mode="bilinear", align_corners=False), s3], dim=1))
            u2 = self.dec2(torch.cat([F.interpolate(u3, scale_factor=2.0, mode="bilinear", align_corners=False), s2], dim=1))
            u1 = self.dec1(torch.cat([F.interpolate(u2, scale_factor=2.0, mode="bilinear", align_corners=False), s1], dim=1))
            up0 = F.interpolate(u1, scale_factor=2.0, mode="bilinear", align_corners=False)

            r = self.act(_qat_conv_bn_forward(torch.cat([up0, s0, x], dim=1), self.refine_proj, self.refine_proj_bn, self.qat_enabled))
            feat = self.refine_res2(self.refine_res1(r))
            logits = _qat_conv_bias_forward(feat, self.head, self.qat_enabled)
            if return_aux:
                return logits, self.aux_boundary_head(feat)
            return logits

    # --------------------------------------------------------------------------
    # 3. Exact .mabm v2/arch4 Export, Disk Reload & Bit-Exact Reference Forward
    # --------------------------------------------------------------------------

    def quantize_layer_w8a32(w_fp32: np.ndarray) -> Tuple[np.ndarray, np.ndarray]:
        """
        Exact locked per-output-channel symmetric W8A32 quantization:
          flat = w_fp32.reshape(c_out, -1)
          max_abs = np.maximum(np.max(np.abs(flat), axis=1), 1e-6)
          scale_f16 = np.maximum((max_abs / 127.0).astype(np.float16), np.float16(1e-6))
          scale_f32 = scale_f16.astype(np.float32)[:, None]
          w_q = np.clip(np.round(flat / scale_f32), -127, 127).astype(np.int8)
        """
        c_out = int(w_fp32.shape[0])
        flat = w_fp32.astype(np.float32, copy=False).reshape(c_out, -1)
        max_abs = np.maximum(np.max(np.abs(flat), axis=1), np.float32(1e-6))
        max_abs = np.minimum(max_abs, np.float32(65504.0 * 127.0))
        scale_f16 = np.maximum((max_abs / np.float32(127.0)).astype(np.float16), np.float16(1e-6))
        if not (np.all(np.isfinite(scale_f16)) and np.all(scale_f16 > np.float16(0.0))):
            raise ValueError("Non-finite or non-positive W8A32 scale_f16 generated")
        scale_f32 = scale_f16.astype(np.float32)[:, None]
        w_q = np.clip(np.round(flat / scale_f32), -127, 127).astype(np.int8)
        return scale_f16, w_q.ravel()

    def load_mabm_v4_from_disk(path: Path) -> Tuple[Arch4Spec, Optional[np.ndarray], np.ndarray, np.ndarray, int]:
        """
        Read and strictly validate a 64-byte header v2/arch4 `.mabm` file from disk.
        Returns: (spec, scales_f32_or_None, weights_f32_or_i8, biases_f32, crc32).
        Note: for `quantMode==1` returns `(spec, scales_f32, weights_i8, biases_f32, crc)`;
              for `quantMode==0` returns `(spec, None, weights_f32, biases_f32, crc)`.
        """
        raw = path.read_bytes()
        spec, exp_w, exp_b, exp_sc, crc, _exp_bytes = parse_mabm_v4_header(raw)
        payload = raw[MABM_HEADER_BYTES:]
        if spec.quant_mode == 1:
            sc_bytes = exp_sc * 2
            scales_u16 = np.frombuffer(payload[:sc_bytes], dtype="<u2")
            scales_f32 = v3.unpack_fp16_u16_array(scales_u16)
            if not (np.all(np.isfinite(scales_f32)) and np.all(scales_f32 > 0.0)):
                raise ValueError("Non-finite or non-positive scale detected in W8A32 .mabm payload")
            weights_i8 = np.frombuffer(payload[sc_bytes : sc_bytes + exp_w], dtype=np.int8).copy()
            biases_f32 = np.frombuffer(payload[sc_bytes + exp_w :], dtype="<f4").copy()
            if not np.all(np.isfinite(biases_f32)):
                raise ValueError("Non-finite bias detected in W8A32 .mabm payload")
            return spec, scales_f32, weights_i8, biases_f32, crc

        w_bytes = exp_w * 2
        weights_u16 = np.frombuffer(payload[:w_bytes], dtype="<u2")
        weights_f32 = v3.unpack_fp16_u16_array(weights_u16)
        biases_f32 = np.frombuffer(payload[w_bytes:], dtype="<f4").copy()
        if not (np.all(np.isfinite(weights_f32)) and np.all(np.isfinite(biases_f32))):
            raise ValueError("Non-finite weight or bias detected in FP16 .mabm v4 payload")
        return spec, None, weights_f32, biases_f32, crc

    def ref_mhsa_v4(
        x: np.ndarray,
        qkv_w: np.ndarray,
        qkv_b: np.ndarray,
        proj_w: np.ndarray,
        proj_b: np.ndarray,
        d_attn: int,
        num_heads: int,
    ) -> np.ndarray:
        """Bit-exact float32 reference of TinyBottleneckMHSA (CHW [cb, H, W])."""
        _cb, h, w = x.shape
        n = h * w
        hd = d_attn // num_heads
        scale = np.float32(1.0 / math.sqrt(float(hd)))

        qkv = v3.ref_conv2d(x, qkv_w, qkv_b, stride=1, pad=0, groups=1, act="none")
        pe = _cached_2d_sincos_posembed_np(h, w, d_attn)  # [d_attn, N]
        q = qkv[0:d_attn].reshape(d_attn, n) + pe
        k = qkv[d_attn : 2 * d_attn].reshape(d_attn, n) + pe
        v_mat = qkv[2 * d_attn : 3 * d_attn].reshape(d_attn, n)

        out = np.empty((d_attn, n), dtype=np.float32)
        for hi in range(num_heads):
            c0 = hi * hd
            c1 = c0 + hd
            qh = q[c0:c1]  # [hd, N]
            kh = k[c0:c1]  # [hd, N]
            vh = v_mat[c0:c1]  # [hd, N]
            scores = (qh.T @ kh) * scale  # [N, N]
            scores = scores - np.max(scores, axis=-1, keepdims=True)
            exp_s = np.exp(scores)
            attn = exp_s / np.sum(exp_s, axis=-1, keepdims=True)  # [N, N]
            out[c0:c1] = vh @ attn.T  # [hd, N]

        out_3d = out.reshape(d_attn, h, w)
        proj_out = v3.ref_conv2d(out_3d, proj_w, proj_b, stride=1, pad=0, groups=1, act="none")
        return (x + proj_out).astype(np.float32)

    def run_mabm_v4_disk_reference_forward(mabm_path: Path, inp_cxSxS: np.ndarray) -> np.ndarray:
        """
        Dynamically reads 64-byte header from v2/arch4 `.mabm` and replays exact disk-reference forward.
        Supports both `quantMode==1` (W8A32) and `quantMode==0` (FP16).
        Returns probability array of shape `(outChannels, S, S)`.
        """
        spec, scales_f32, weights_raw, biases, _crc = load_mabm_v4_from_disk(mabm_path)
        S = spec.input_size
        in_ch = spec.in_channels
        if inp_cxSxS.shape != (in_ch, S, S):
            raise ValueError(f"Expected input shape ({in_ch}, {S}, {S}), got {inp_cxSxS.shape}")
        c0, c1, c2, c3, cb = spec.channels
        cr = spec.cr
        out_ch = spec.out_channels
        wi = 0
        bi = 0

        def take(w_shape: Tuple[int, ...], b_len: int) -> Tuple[np.ndarray, np.ndarray]:
            nonlocal wi, bi
            wn = int(np.prod(w_shape))
            b = biases[bi : bi + b_len]
            if spec.quant_mode == 1:
                assert scales_f32 is not None
                sc = scales_f32[bi : bi + b_len]
                w_i8 = weights_raw[wi : wi + wn].reshape(b_len, -1).astype(np.float32)
                w = (w_i8 * sc[:, None]).reshape(w_shape)
            else:
                w = weights_raw[wi : wi + wn].reshape(w_shape).astype(np.float32)
            wi += wn
            bi += b_len
            return w, b

        def ds_conv(x: np.ndarray, in_c: int, out_c: int, stride: int) -> np.ndarray:
            dw_w, dw_b = take((in_c, 1, 3, 3), in_c)
            pw_w, pw_b = take((out_c, in_c, 1, 1), out_c)
            y = v3.ref_conv2d(x, dw_w, dw_b, stride=stride, pad=1, groups=in_c, act="silu")
            return v3.ref_conv2d(y, pw_w, pw_b, stride=1, pad=0, groups=1, act="silu")

        def ds_res(x: np.ndarray, ch: int, dilation: int = 1) -> np.ndarray:
            dw_w, dw_b = take((ch, 1, 3, 3), ch)
            pw_w, pw_b = take((ch, ch, 1, 1), ch)
            y = v3.ref_conv2d(x, dw_w, dw_b, stride=1, pad=dilation, dilation=dilation, groups=ch, act="silu")
            h = v3.ref_conv2d(y, pw_w, pw_b, stride=1, pad=0, groups=1, act="none")
            return v3.ref_silu(x + h)

        # 1. enc0 (S)
        e0w, e0b = take((c0, in_ch, 3, 3), c0)
        s0 = ds_res(v3.ref_conv2d(inp_cxSxS, e0w, e0b, stride=1, pad=1, groups=1, act="silu"), c0, dilation=1)
        # 2..4. enc1..3
        s1 = ds_res(ds_conv(s0, c0, c1, stride=2), c1, dilation=1)
        s2 = ds_res(ds_conv(s1, c1, c2, stride=2), c2, dilation=1)
        s3 = ds_res(ds_conv(s2, c2, c3, stride=2), c3, dilation=1)
        # 5. bot (S/16)
        b = ds_conv(s3, c3, cb, stride=2)
        for d in spec.bot_dilations:
            b = ds_res(b, cb, dilation=d)
        # 6. TinyBottleneckMHSA
        if spec.d_attn > 0:
            qkv_w, qkv_b = take((3 * spec.d_attn, cb, 1, 1), 3 * spec.d_attn)
            proj_w, proj_b = take((cb, spec.d_attn, 1, 1), cb)
            b = ref_mhsa_v4(b, qkv_w, qkv_b, proj_w, proj_b, spec.d_attn, spec.num_heads)
        # 7..9. decoder
        u3 = ds_conv(np.concatenate([v3.ref_bilinear_up2x(b), s3], axis=0), cb + c3, c3, stride=1)
        u2 = ds_conv(np.concatenate([v3.ref_bilinear_up2x(u3), s2], axis=0), c3 + c2, c2, stride=1)
        u1 = ds_conv(np.concatenate([v3.ref_bilinear_up2x(u2), s1], axis=0), c2 + c1, c1, stride=1)
        # 10. refine
        up0 = v3.ref_bilinear_up2x(u1)
        rpw, rpb = take((cr, c1 + c0 + in_ch, 1, 1), cr)
        r = v3.ref_conv2d(np.concatenate([up0, s0, inp_cxSxS], axis=0), rpw, rpb, stride=1, pad=0, groups=1, act="silu")
        feat = ds_res(ds_res(r, cr, dilation=1), cr, dilation=2)
        # 11. head
        hw, hb = take((out_ch, cr, 1, 1), out_ch)
        prob = v3.ref_conv2d(feat, hw, hb, stride=1, pad=0, groups=1, act="sigmoid")
        assert wi == len(weights_raw) and bi == len(biases), f"Cursor mismatch: {wi}/{len(weights_raw)}, {bi}/{len(biases)}"
        return prob

    class LoadedMabmV3Module(nn.Module):
        """Fast GPU/CPU PyTorch wrapper executing disk-reloaded v4.4.3 arch=3 weights for Arena evaluation."""

        def __init__(self, mabm_path: Path):
            super().__init__()
            spec, weights_f32, biases_f32, crc = v3.load_mabm_v3_from_disk(mabm_path)
            self.spec = spec
            self.crc = crc
            c0, c1, c2, c3, cb = spec.channels
            cr = spec.cr
            out_ch = spec.out_channels
            wi = 0
            bi = 0

            def make_conv(in_c: int, out_c: int, k: int, s: int = 1, p: int = 0, d: int = 1, g: int = 1) -> nn.Conv2d:
                nonlocal wi, bi
                conv = nn.Conv2d(in_c, out_c, k, stride=s, padding=p, dilation=d, groups=g, bias=True)
                w_shape = tuple(conv.weight.shape)
                wn = int(np.prod(w_shape))
                with torch.no_grad():
                    conv.weight.copy_(torch.from_numpy(weights_f32[wi : wi + wn].reshape(w_shape)))
                    conv.bias.copy_(torch.from_numpy(biases_f32[bi : bi + out_c]))
                wi += wn
                bi += out_c
                return conv

            def make_ds(ic: int, oc: int, s: int = 1, d: int = 1) -> nn.ModuleList:
                return nn.ModuleList([make_conv(ic, ic, 3, s=s, p=d, d=d, g=ic), make_conv(ic, oc, 1, s=1, p=0, g=1)])

            self.enc0_conv = make_conv(4, c0, 3, s=1, p=1)
            self.enc0_res = make_ds(c0, c0, s=1, d=1)
            self.down1 = make_ds(c0, c1, s=2, d=1)
            self.enc1_res = make_ds(c1, c1, s=1, d=1)
            self.down2 = make_ds(c1, c2, s=2, d=1)
            self.enc2_res = make_ds(c2, c2, s=1, d=1)
            self.down3 = make_ds(c2, c3, s=2, d=1)
            self.enc3_res = make_ds(c3, c3, s=1, d=1)
            self.down4 = make_ds(c3, cb, s=2, d=1)
            self.bot_blocks = nn.ModuleList([make_ds(cb, cb, s=1, d=d) for d in spec.bot_dilations])
            self.dec3 = make_ds(cb + c3, c3, s=1, d=1)
            self.dec2 = make_ds(c3 + c2, c2, s=1, d=1)
            self.dec1 = make_ds(c2 + c1, c1, s=1, d=1)
            self.refine_proj = make_conv(c1 + c0 + 4, cr, 1, s=1, p=0)
            self.refine_res1 = make_ds(cr, cr, s=1, d=1)
            self.refine_res2 = make_ds(cr, cr, s=1, d=2)
            self.head = make_conv(cr, out_ch, 1, s=1, p=0)
            assert wi == len(weights_f32) and bi == len(biases_f32)

        @staticmethod
        def _ds_conv(blk: nn.ModuleList, x: torch.Tensor) -> torch.Tensor:
            return F.silu(blk[1](F.silu(blk[0](x))))

        @staticmethod
        def _ds_res(blk: nn.ModuleList, x: torch.Tensor) -> torch.Tensor:
            return F.silu(x + blk[1](F.silu(blk[0](x))))

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            s0 = self._ds_res(self.enc0_res, F.silu(self.enc0_conv(x)))
            s1 = self._ds_res(self.enc1_res, self._ds_conv(self.down1, s0))
            s2 = self._ds_res(self.enc2_res, self._ds_conv(self.down2, s1))
            s3 = self._ds_res(self.enc3_res, self._ds_conv(self.down3, s2))
            b = self._ds_conv(self.down4, s3)
            for blk in self.bot_blocks:
                b = self._ds_res(blk, b)
            u3 = self._ds_conv(self.dec3, torch.cat([F.interpolate(b, scale_factor=2.0, mode="bilinear", align_corners=False), s3], dim=1))
            u2 = self._ds_conv(self.dec2, torch.cat([F.interpolate(u3, scale_factor=2.0, mode="bilinear", align_corners=False), s2], dim=1))
            u1 = self._ds_conv(self.dec1, torch.cat([F.interpolate(u2, scale_factor=2.0, mode="bilinear", align_corners=False), s1], dim=1))
            up0 = F.interpolate(u1, scale_factor=2.0, mode="bilinear", align_corners=False)
            r = F.silu(self.refine_proj(torch.cat([up0, s0, x], dim=1)))
            feat = self._ds_res(self.refine_res2, self._ds_res(self.refine_res1, r))
            return self.head(feat)

    class LoadedMabmV4Module(nn.Module):
        """Fast GPU/CPU PyTorch wrapper executing disk-reloaded W8A32/FP16 v4 `.mabm` weights."""

        def __init__(self, mabm_path: Path):
            super().__init__()
            spec, scales_f32, weights_raw, biases_f32, crc = load_mabm_v4_from_disk(mabm_path)
            self.spec = spec
            self.crc = crc
            c0, c1, c2, c3, cb = spec.channels
            cr = spec.cr
            in_ch = spec.in_channels
            out_ch = spec.out_channels
            wi = 0
            bi = 0

            def make_conv(in_c: int, out_c: int, k: int, s: int = 1, p: int = 0, d: int = 1, g: int = 1) -> nn.Conv2d:
                nonlocal wi, bi
                conv = nn.Conv2d(in_c, out_c, k, stride=s, padding=p, dilation=d, groups=g, bias=True)
                w_shape = tuple(conv.weight.shape)
                wn = int(np.prod(w_shape))
                if spec.quant_mode == 1:
                    assert scales_f32 is not None
                    sc = scales_f32[bi : bi + out_c]
                    w_deq = (weights_raw[wi : wi + wn].reshape(out_c, -1).astype(np.float32) * sc[:, None]).reshape(w_shape)
                else:
                    w_deq = weights_raw[wi : wi + wn].reshape(w_shape).astype(np.float32)
                with torch.no_grad():
                    conv.weight.copy_(torch.from_numpy(w_deq))
                    conv.bias.copy_(torch.from_numpy(biases_f32[bi : bi + out_c]))
                wi += wn
                bi += out_c
                return conv

            def make_ds(ic: int, oc: int, s: int = 1, d: int = 1) -> nn.ModuleList:
                return nn.ModuleList([make_conv(ic, ic, 3, s=s, p=d, d=d, g=ic), make_conv(ic, oc, 1, s=1, p=0, g=1)])

            self.enc0_conv = make_conv(in_ch, c0, 3, s=1, p=1)
            self.enc0_res = make_ds(c0, c0, s=1, d=1)
            self.down1 = make_ds(c0, c1, s=2, d=1)
            self.enc1_res = make_ds(c1, c1, s=1, d=1)
            self.down2 = make_ds(c1, c2, s=2, d=1)
            self.enc2_res = make_ds(c2, c2, s=1, d=1)
            self.down3 = make_ds(c2, c3, s=2, d=1)
            self.enc3_res = make_ds(c3, c3, s=1, d=1)
            self.down4 = make_ds(c3, cb, s=2, d=1)
            self.bot_blocks = nn.ModuleList([make_ds(cb, cb, s=1, d=d) for d in spec.bot_dilations])
            self.mhsa_qkv = make_conv(cb, 3 * spec.d_attn, 1, s=1, p=0) if spec.d_attn > 0 else None
            self.mhsa_proj = make_conv(spec.d_attn, cb, 1, s=1, p=0) if spec.d_attn > 0 else None
            self.dec3 = make_ds(cb + c3, c3, s=1, d=1)
            self.dec2 = make_ds(c3 + c2, c2, s=1, d=1)
            self.dec1 = make_ds(c2 + c1, c1, s=1, d=1)
            self.refine_proj = make_conv(c1 + c0 + in_ch, cr, 1, s=1, p=0)
            self.refine_res1 = make_ds(cr, cr, s=1, d=1)
            self.refine_res2 = make_ds(cr, cr, s=1, d=2)
            self.head = make_conv(cr, out_ch, 1, s=1, p=0)
            assert wi == len(weights_raw) and bi == len(biases_f32)
            self._pe_cache: Dict[Tuple[int, int, str], torch.Tensor] = {}

        @staticmethod
        def _ds_conv(blk: nn.ModuleList, x: torch.Tensor) -> torch.Tensor:
            return F.silu(blk[1](F.silu(blk[0](x))))

        @staticmethod
        def _ds_res(blk: nn.ModuleList, x: torch.Tensor) -> torch.Tensor:
            return F.silu(x + blk[1](F.silu(blk[0](x))))

        def _get_pe(self, h: int, w: int, device: torch.device) -> torch.Tensor:
            key = (h, w, str(device))
            cached = self._pe_cache.get(key)
            if cached is not None:
                return cached
            pe = torch.from_numpy(_cached_2d_sincos_posembed_np(h, w, self.spec.d_attn)).to(device=device).unsqueeze(0)
            self._pe_cache[key] = pe
            return pe

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            s0 = self._ds_res(self.enc0_res, F.silu(self.enc0_conv(x)))
            s1 = self._ds_res(self.enc1_res, self._ds_conv(self.down1, s0))
            s2 = self._ds_res(self.enc2_res, self._ds_conv(self.down2, s1))
            s3 = self._ds_res(self.enc3_res, self._ds_conv(self.down3, s2))
            b = self._ds_conv(self.down4, s3)
            for blk in self.bot_blocks:
                b = self._ds_res(blk, b)
            if self.mhsa_qkv is not None and self.mhsa_proj is not None:
                bsz, _c, h, w = b.shape
                n = h * w
                da = self.spec.d_attn
                nh = self.spec.num_heads
                hd = da // nh
                qkv_raw = self.mhsa_qkv(b)
                with torch.amp.autocast("cuda", enabled=False):
                    qkv = qkv_raw.float()
                    pe = self._get_pe(h, w, b.device)
                    q = qkv[:, 0:da].reshape(bsz, da, n) + pe
                    k = qkv[:, da : 2 * da].reshape(bsz, da, n) + pe
                    v_t = qkv[:, 2 * da : 3 * da].reshape(bsz, da, n)
                    qh = q.reshape(bsz, nh, hd, n)
                    kh = k.reshape(bsz, nh, hd, n)
                    vh = v_t.reshape(bsz, nh, hd, n)
                    attn = F.softmax(torch.matmul(qh.transpose(-2, -1), kh) * (1.0 / math.sqrt(float(hd))), dim=-1)
                    out = torch.matmul(vh, attn.transpose(-2, -1)).reshape(bsz, da, h, w).to(b.dtype)
                b = b + self.mhsa_proj(out)
            u3 = self._ds_conv(self.dec3, torch.cat([F.interpolate(b, scale_factor=2.0, mode="bilinear", align_corners=False), s3], dim=1))
            u2 = self._ds_conv(self.dec2, torch.cat([F.interpolate(u3, scale_factor=2.0, mode="bilinear", align_corners=False), s2], dim=1))
            u1 = self._ds_conv(self.dec1, torch.cat([F.interpolate(u2, scale_factor=2.0, mode="bilinear", align_corners=False), s1], dim=1))
            up0 = F.interpolate(u1, scale_factor=2.0, mode="bilinear", align_corners=False)
            r = F.silu(self.refine_proj(torch.cat([up0, s0, x], dim=1)))
            feat = self._ds_res(self.refine_res2, self._ds_res(self.refine_res1, r))
            return self.head(feat)

    def export_mabm_v4_and_golden(
        model: BubbleMicroUNetV4,
        out_mabm: Path,
        out_golden: Path,
        *,
        assert_max_drift: Optional[float] = 0.015,
    ) -> Dict[str, Any]:
        """
        Export BubbleMicroUNetV4 to bit-exact 64-byte header `.mabm` (version=2, archId=4) +
        disk-reloaded golden JSON (`expectedGrid16x16U8`, `expectedRimGrid16x16U8`,
        `expectedNeckGrid16x16U8`, `expectedForegroundArea`, `expectedRimArea`, `expectedNeckArea`,
        `guidedFilterFixture`). Asserts W8A32 reload max_abs_drift vs FP32 < 0.015.
        """
        raw = model.module if hasattr(model, "module") else model
        prev_qat = bool(getattr(raw, "qat_enabled", False))
        raw.eval()
        spec: Arch4Spec = raw.spec
        exp_w, exp_b, exp_sc, exp_bytes = spec.param_counts()

        sc_list: List[np.ndarray] = []
        w_list: List[np.ndarray] = []
        b_list: List[np.ndarray] = []

        def emit_folded(wf: np.ndarray, bf: np.ndarray) -> None:
            if spec.quant_mode == 1:
                scale_f16, w_i8 = quantize_layer_w8a32(wf)
                sc_list.append(scale_f16.ravel())
                w_list.append(w_i8.ravel())
            else:
                w_list.append(wf.astype(np.float16).ravel())
            b_list.append(bf.astype(np.float32).ravel())

        def emit_conv_bn(conv: nn.Conv2d, bn: nn.BatchNorm2d) -> None:
            wf, bf = v3.fold_conv_bn(conv, bn)
            emit_folded(wf, bf)

        def emit_ds(blk: nn.Module) -> None:
            emit_conv_bn(blk.dw, blk.dw_bn)
            emit_conv_bn(blk.pw, blk.pw_bn)

        # Exact locked 37-layer sequential order:
        # 1. enc0
        emit_conv_bn(raw.enc0_conv, raw.enc0_bn)
        emit_ds(raw.enc0_res)
        # 2..4. enc1..3
        emit_ds(raw.down1)
        emit_ds(raw.enc1_res)
        emit_ds(raw.down2)
        emit_ds(raw.enc2_res)
        emit_ds(raw.down3)
        emit_ds(raw.enc3_res)
        # 5. bot
        emit_ds(raw.down4)
        for blk in raw.bot_blocks:
            emit_ds(blk)
        # 6. TinyBottleneckMHSA
        if raw.mhsa is not None:
            emit_conv_bn(raw.mhsa.qkv, raw.mhsa.qkv_bn)
            emit_conv_bn(raw.mhsa.proj, raw.mhsa.proj_bn)
        # 7..9. decoder
        emit_ds(raw.dec3)
        emit_ds(raw.dec2)
        emit_ds(raw.dec1)
        # 10. refine
        emit_conv_bn(raw.refine_proj, raw.refine_proj_bn)
        emit_ds(raw.refine_res1)
        emit_ds(raw.refine_res2)
        # 11. head (aux_boundary_head explicitly omitted!)
        hw = raw.head.weight.detach().cpu().float().numpy()
        hb = raw.head.bias.detach().cpu().float().numpy()
        emit_folded(hw, hb)

        all_b_fp32 = np.concatenate(b_list)
        if spec.quant_mode == 1:
            all_sc_fp16 = np.concatenate(sc_list)
            all_w_i8 = np.concatenate(w_list)
            assert all_sc_fp16.size == exp_sc, f"scaleCount mismatch: {all_sc_fp16.size} != {exp_sc}"
            assert all_w_i8.size == exp_w, f"weightCount mismatch: {all_w_i8.size} != {exp_w}"
            assert all_b_fp32.size == exp_b, f"biasCount mismatch: {all_b_fp32.size} != {exp_b}"
            if not (np.all(np.isfinite(all_sc_fp16)) and np.all(all_sc_fp16 > np.float16(0.0))):
                raise ValueError("Invalid non-finite or <= 0 W8A32 scale")
            payload = (
                all_sc_fp16.astype("<f2").tobytes()
                + all_w_i8.astype(np.int8).tobytes()
                + all_b_fp32.astype("<f4").tobytes()
            )
        else:
            all_w_fp16 = np.concatenate(w_list)
            assert all_w_fp16.size == exp_w, f"weightCount mismatch: {all_w_fp16.size} != {exp_w}"
            assert all_b_fp32.size == exp_b, f"biasCount mismatch: {all_b_fp32.size} != {exp_b}"
            payload = all_w_fp16.astype("<f2").tobytes() + all_b_fp32.astype("<f4").tobytes()

        crc = zlib.crc32(payload) & 0xFFFFFFFF
        header = pack_mabm_v4_header(spec, exp_w, exp_b, exp_sc, crc)
        out_mabm.parent.mkdir(parents=True, exist_ok=True)
        out_mabm.write_bytes(header + payload)
        assert out_mabm.stat().st_size == exp_bytes, f"Size mismatch: {out_mabm.stat().st_size} != {exp_bytes}"
        print(
            f"[OK] Wrote {out_mabm} ({out_mabm.stat().st_size:,} bytes, v{MABM_VERSION}/arch{MABM_ARCH4_ID}, "
            f"S={spec.input_size}, ch={spec.channels}, nBot={spec.n_bot}, cr={spec.cr}, in={spec.in_channels}, "
            f"out={spec.out_channels}, dAttn={spec.d_attn}/h={spec.num_heads}, quant={spec.quant_mode}, "
            f"W={exp_w:,}, B={exp_b:,}, SC={exp_sc:,}, CRC32=0x{crc:08x})",
            flush=True,
        )

        # Disk-reload bit-exact reference forward vs PyTorch QAT (exact folded W8A32) AND unquantized FP32
        analytic_inp, fixture_meta = build_analytic_golden_input_v4(spec.input_size, spec.in_channels)
        prob_disk_ref = run_mabm_v4_disk_reference_forward(out_mabm, analytic_inp)

        dev = next(raw.parameters()).device
        inp_t = torch.from_numpy(analytic_inp[None]).to(dev)
        try:
            raw.enable_qat(False)
            with torch.no_grad():
                prob_pt_fp32 = torch.sigmoid(raw(inp_t))[0].cpu().numpy()
            if spec.quant_mode == 1:
                raw.enable_qat(True)
                with torch.no_grad():
                    prob_pt_qat = torch.sigmoid(raw(inp_t))[0].cpu().numpy()
            else:
                prob_pt_qat = prob_pt_fp32
        finally:
            raw.enable_qat(prev_qat)

        max_drift_ch0 = float(np.max(np.abs(prob_disk_ref[0] - prob_pt_fp32[0])))
        mean_drift_ch0 = float(np.mean(np.abs(prob_disk_ref[0] - prob_pt_fp32[0])))
        max_drift_ch1 = float(np.max(np.abs(prob_disk_ref[1] - prob_pt_fp32[1]))) if spec.out_channels >= 2 else 0.0
        mean_drift_ch1 = float(np.mean(np.abs(prob_disk_ref[1] - prob_pt_fp32[1]))) if spec.out_channels >= 2 else 0.0
        max_drift_ch2 = float(np.max(np.abs(prob_disk_ref[2] - prob_pt_fp32[2]))) if spec.out_channels >= 3 else 0.0
        mean_drift_ch2 = float(np.mean(np.abs(prob_disk_ref[2] - prob_pt_fp32[2]))) if spec.out_channels >= 3 else 0.0
        overall_max_drift = max(max_drift_ch0, max_drift_ch1, max_drift_ch2)
        overall_mean_drift = max(mean_drift_ch0, mean_drift_ch1, mean_drift_ch2)
        qat_reload_max_drift = float(np.max(np.abs(prob_disk_ref - prob_pt_qat)))

        print(
            f"[CHECK] Disk-reload (quantMode={spec.quant_mode}) vs PyTorch QAT exact: max={qat_reload_max_drift:.6f} | "
            f"vs PyTorch FP32: ch0 mean={mean_drift_ch0:.6f} (max={max_drift_ch0:.6f}), "
            f"ch1 mean={mean_drift_ch1:.6f} (max={max_drift_ch1:.6f}), "
            f"ch2 mean={mean_drift_ch2:.6f} (max={max_drift_ch2:.6f})",
            flush=True,
        )
        if assert_max_drift is not None:
            if spec.quant_mode == 1:
                # For W8A32 (INT8), verify BOTH:
                #  1) Bit-exact export/reload parity vs PyTorch folded QAT (< assert_max_drift, typically < 1e-4)
                #  2) Quantization fidelity mean probability drift vs unquantized FP32 (< 0.005, target < 0.003)
                if qat_reload_max_drift >= float(assert_max_drift):
                    raise AssertionError(
                        f"W8A32 disk-reload vs PyTorch QAT mismatch: qat_reload_max_drift={qat_reload_max_drift:.6f} >= {assert_max_drift}"
                    )
                if overall_mean_drift >= 0.005:
                    raise AssertionError(
                        f"W8A32 quantization mean drift vs FP32 too high: overall_mean_drift={overall_mean_drift:.6f} >= 0.005"
                    )
            else:
                if overall_max_drift >= float(assert_max_drift):
                    raise AssertionError(
                        f"FP16 reload drift too high: overall_max_drift={overall_max_drift:.6f} >= {assert_max_drift}"
                    )

        step16 = spec.input_size // 16
        off16 = step16 // 2
        grid16 = np.floor(prob_disk_ref[0, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
        assert len(grid16) == 16 and len(grid16[0]) == 16

        if spec.out_channels >= 2:
            rim_grid16: Optional[List[List[int]]] = (
                np.floor(prob_disk_ref[1, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
            )
            expected_rim_area = int((prob_disk_ref[1] >= 0.5).sum())
        else:
            rim_grid16 = None
            expected_rim_area = 0

        if spec.out_channels >= 3:
            neck_grid16: Optional[List[List[int]]] = (
                np.floor(prob_disk_ref[2, off16::step16, off16::step16] * 255.0 + 0.5).astype(int).tolist()
            )
            expected_neck_area = int((prob_disk_ref[2] >= 0.5).sum())
        else:
            neck_grid16 = None
            expected_neck_area = 0

        gy, gx = np.meshgrid(np.arange(64, dtype=np.float32), np.arange(64, dtype=np.float32), indexing="ij")
        gf_dist2 = ((gx - 32.0) / 18.0) ** 2 + ((gy - 32.0) / 22.0) ** 2
        gf_guide = np.where((gf_dist2 >= 0.85) & (gf_dist2 <= 1.15), 0.05, 0.96).astype(np.float32)
        gf_prob = np.clip(1.0 - (gf_dist2 - 0.75) * 1.1, 0.0, 1.0).astype(np.float32)
        gf_out = v3.fast_guided_filter_ref(gf_guide, gf_prob, r=4, eps=1e-3)
        gf_grid8 = gf_out[4::8, 4::8].astype(int).tolist()

        fixture_payload = {
            **fixture_meta,
            "expectedGrid16x16U8": grid16,
            "expectedRimGrid16x16U8": rim_grid16,
            "expectedNeckGrid16x16U8": neck_grid16,
            "expectedForegroundArea": int((prob_disk_ref[0] >= 0.5).sum()),
            "expectedRimArea": expected_rim_area,
            "expectedNeckArea": expected_neck_area,
        }

        golden = {
            "schemaVersion": 2,
            "modelFile": out_mabm.name,
            "modelBytes": exp_bytes,
            "version": MABM_VERSION,
            "arch": MABM_ARCH4_ID,
            "inputSize": spec.input_size,
            "headerSpec": spec.to_header_dict(),
            "weightCount": exp_w,
            "biasCount": exp_b,
            "scaleCount": exp_sc,
            "quantMode": spec.quant_mode,
            "crc32Hex": f"{crc:08x}",
            "upsampleRule": "src = clamp((dst + 0.5) * 0.5 - 0.5, 0, H - 1)",
            "botDilations": list(spec.bot_dilations),
            "refineDilations": [1, 2],
            "tapRule": (
                "v4(5ch): ch0..2=RGB/255, ch3=v3HybridCavityTap, "
                "ch4=cornerSafeGeodesic(closedDark3x3,2xBiPass,flankCap=36,tau=0.38*S)"
            ),
            "w8a32ReloadMaxAbsDriftVsQat": round(qat_reload_max_drift, 6),
            "w8a32ReloadMeanAbsDriftVsFp32": round(mean_drift_ch0, 6),
            "w8a32ReloadOverallMeanAbsDriftVsFp32": round(overall_mean_drift, 6),
            "w8a32ReloadMaxAbsDriftVsFp32": round(max_drift_ch0, 6),
            "w8a32ReloadRimMaxAbsDriftVsFp32": round(max_drift_ch1, 6),
            "w8a32ReloadNeckMaxAbsDriftVsFp32": round(max_drift_ch2, 6),
            "w8a32ReloadOverallMaxAbsDriftVsFp32": round(overall_max_drift, 6),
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
        print(f"[OK] Wrote bit-exact v4 golden vector {out_golden}", flush=True)
        return {
            "crc32Hex": f"{crc:08x}",
            "mabm_bytes": exp_bytes,
            "weight_count": exp_w,
            "bias_count": exp_b,
            "scale_count": exp_sc,
            "quant_mode": spec.quant_mode,
            "w8a32_max_abs_drift_vs_qat": qat_reload_max_drift,
            "w8a32_overall_mean_abs_drift": overall_mean_drift,
            "w8a32_max_abs_drift": max_drift_ch0,
            "w8a32_mean_abs_drift": mean_drift_ch0,
            "w8a32_rim_max_abs_drift": max_drift_ch1,
            "w8a32_neck_max_abs_drift": max_drift_ch2,
            "w8a32_overall_max_abs_drift": overall_max_drift,
            "golden_fg_area": int((prob_disk_ref[0] >= 0.5).sum()),
            "golden_rim_area": expected_rim_area,
            "golden_neck_area": expected_neck_area,
        }

    # --------------------------------------------------------------------------
    # 4. Stage 0: Gold Pixel-Exact Val Isolation & Procedural v4 Synthesizers
    # --------------------------------------------------------------------------

    def synthesize_open_comb_stylistic_sample(
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        rng: random.Random,
        out_size: int = DEFAULT_V4_INPUT_SIZE,
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
        """
        High-fidelity pixel-exact stylized open-comb / broken-arc gap bubble over white/halftone/speedlines.
        Returns: (rgb, gt_sticker, own_rim, neck_wall_zeros, text_mask, inter_barrier, other_inner_zeros).
        """
        s_ratio = float(out_size) / 256.0
        bg_kind = rng.choice(["white", "halftone", "speedlines"])
        rgb = np.full((out_size, out_size, 3), rng.randint(232, 255), dtype=np.uint8)
        if bg_kind == "halftone":
            yy, xx = np.mgrid[0:out_size, 0:out_size]
            step = rng.choice([4, 5, 6])
            rgb[(xx % step < 2) & (yy % step < 2)] = rng.randint(90, 155)
        elif bg_kind == "speedlines":
            for _ in range(rng.randint(18, 40)):
                x0, y0 = rng.randint(-20, out_size + 20), rng.randint(-20, out_size + 20)
                ang = rng.uniform(0, 2.0 * math.pi)
                ln = 320.0 * s_ratio
                cv2.line(
                    rgb,
                    (x0, y0),
                    (int(x0 + math.cos(ang) * ln), int(y0 + math.sin(ang) * ln)),
                    (rng.randint(40, 120),) * 3,
                    rng.randint(1, 2),
                )

        cx = round_half_up(out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio)
        cy = round_half_up(out_size * 0.5 + rng.uniform(-16.0, 16.0) * s_ratio)
        rx = round_half_up(rng.uniform(48.0, 78.0) * s_ratio)
        ry = round_half_up(rng.uniform(56.0, 86.0) * s_ratio)
        fill_col = (rng.randint(245, 255),) * 3
        border_col = (rng.randint(6, 28),) * 3
        thick = max(1, round_half_up(rng.uniform(1.6, 3.0) * s_ratio))

        body = np.zeros((out_size, out_size), dtype=np.uint8)
        cv2.ellipse(body, (cx, cy), (rx, ry), 0, 0, 360, 1, -1)
        rgb[body > 0] = fill_col

        own_rim = np.zeros((out_size, out_size), dtype=np.uint8)
        # Draw open-comb parallel radial ticks + broken stylistic arcs (wide open gaps!)
        n_ticks = rng.randint(22, 38)
        gap_sectors = [rng.uniform(0, 2.0 * math.pi) for _ in range(rng.randint(2, 4))]
        for ti in range(n_ticks):
            ang = (ti / float(n_ticks)) * 2.0 * math.pi
            if any(abs((ang - gs + math.pi) % (2.0 * math.pi) - math.pi) < 0.30 for gs in gap_sectors):
                continue
            p0 = (round_half_up(cx + math.cos(ang) * rx * 0.90), round_half_up(cy + math.sin(ang) * ry * 0.90))
            p1 = (
                int(np.clip(round_half_up(cx + math.cos(ang) * rx * 1.12), 2, out_size - 3)),
                int(np.clip(round_half_up(cy + math.sin(ang) * ry * 1.12), 2, out_size - 3)),
            )
            cv2.line(rgb, p0, p1, border_col, max(1, thick - 1), cv2.LINE_AA)
            cv2.line(own_rim, p0, p1, 1, max(1, thick))

        for seg_deg in range(0, 360, 60):
            if rng.random() < 0.58:
                span_deg = rng.randint(24, 42)
                cv2.ellipse(rgb, (cx, cy), (rx, ry), 0, seg_deg, seg_deg + span_deg, border_col, thick, cv2.LINE_AA)
                cv2.ellipse(own_rim, (cx, cy), (rx, ry), 0, seg_deg, seg_deg + span_deg, 1, max(2, thick))

        gt = (body | own_rim).astype(np.uint8)
        text_mask = np.zeros((out_size, out_size), dtype=np.uint8)
        if sc_fonts or tc_fonts:
            rgb, text_mask = v3.render_chinese_scanlation_in_crop(rgb, body, text_mask, sc_fonts, tc_fonts, rng)

        neck_wall = np.zeros((out_size, out_size), dtype=np.uint8)
        inter_bar = np.zeros((out_size, out_size), dtype=np.uint8)
        other_inner = np.zeros((out_size, out_size), dtype=np.uint8)
        return rgb, gt, own_rim, neck_wall, text_mask, inter_bar, other_inner

    def synthesize_45deg_touching_pair_v4(
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        rng: random.Random,
        out_size: int = DEFAULT_V4_INPUT_SIZE,
        line_thickness: Optional[int] = None,
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, float, float]:
        """
        Pixel-exact 45-degree 1~2px AA shared-wall pair returning:
        (rgb, gt_sticker, own_rim, neck_wall, other_inner, tx, ty).
        `neck_wall` strictly highlights the dilated shared seam between the two touching bubbles!
        """
        s_ratio = float(out_size) / 256.0
        rgb, gt, other_inner, tx, ty = v3.synthesize_45deg_touching_pair_sample(
            sc_fonts, tc_fonts, rng, out_size=out_size, line_thickness=line_thickness
        )
        k5 = v3.get_ellipse_kernel(5, s_ratio)
        k9 = v3.get_ellipse_kernel(9, s_ratio)
        k13 = v3.get_ellipse_kernel(13, s_ratio)
        gray = cv2.cvtColor(rgb, cv2.COLOR_RGB2GRAY)
        dark = (gray < 155).astype(np.uint8)
        edge_gt = (cv2.dilate(gt, k5) & (1 - cv2.erode(gt, k5))).astype(np.uint8)
        own_rim = (edge_gt & dark).astype(np.uint8)
        # Reconstruct approximate neighbor envelope from other_inner (which was eroded by k9)
        other_env = cv2.dilate(other_inner, k13) & (1 - gt)
        neck_wall = (cv2.dilate(gt, k9) & cv2.dilate(other_env, k9)).astype(np.uint8)
        return rgb, gt, own_rim, neck_wall, other_inner, tx, ty

    def synthesize_v4_pixel_exact_sample(
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        rng: random.Random,
        out_size: int = DEFAULT_V4_INPUT_SIZE,
        force_family: Optional[str] = None,
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, float, float]:
        """
        Unified high-fidelity pixel-exact procedural generator for v4 Teacher & Student:
          Returns (rgb, gt_sticker, own_rim, neck_wall, text_mask, inter_barrier, other_inner, tx, ty).
        Strict `neck_wall` contract:
          - Touching independent bubbles (`touch45_aa`, `touching_pair`, distractor next to conjoined):
            `neck_wall = 1` along dilated shared seam!
          - Open-white conjoined multi-lobe necks & isolated bubbles: `neck_wall = 0`!
        """
        s_ratio = float(out_size) / 256.0
        k5 = v3.get_ellipse_kernel(5, s_ratio)
        k7 = v3.get_ellipse_kernel(7, s_ratio)

        if force_family is None:
            r = rng.random()
            if r < 0.22:
                fam = "touch45_aa"
            elif r < 0.40:
                fam = "conjoined_chain"
            elif r < 0.56:
                fam = "explosion_24spike"
            elif r < 0.70:
                fam = "black_bg_uniflash"
            elif r < 0.80:
                fam = "open_comb_gap"
            elif r < 0.90:
                fam = "touching_pair"
            else:
                fam = rng.choice(["rect_narration", "short_round_exclamation", "wedge_corner", "thin_tail"])
        else:
            fam = force_family

        if fam == "touch45_aa":
            thick = rng.choice([1, 2])
            rgb, gt, own_rim, neck_wall, other_inner, tx, ty = synthesize_45deg_touching_pair_v4(
                sc_fonts, tc_fonts, rng, out_size=out_size, line_thickness=thick
            )
            text_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            inter_bar = (neck_wall & (1 - gt)).astype(np.uint8)
            return rgb, gt, own_rim, neck_wall, text_mask, inter_bar, other_inner, tx, ty

        if fam == "open_comb_gap":
            rgb, gt, own_rim, neck_wall, text_mask, inter_bar, other_inner = synthesize_open_comb_stylistic_sample(
                sc_fonts, tc_fonts, rng, out_size=out_size
            )
            inner = (gt & (1 - own_rim)).astype(np.uint8)
            ys, xs = np.where((text_mask > 0) & (inner > 0))
            if len(xs) == 0:
                ys, xs = np.where(inner > 0)
            tx = float(xs[rng.randint(0, len(xs) - 1)]) if len(xs) else out_size * 0.5
            ty = float(ys[rng.randint(0, len(ys) - 1)]) if len(ys) else out_size * 0.5
            return rgb, gt, own_rim, neck_wall, text_mask, inter_bar, other_inner, tx, ty

        if fam == "explosion_24spike":
            bg = rng.choice(["white", "halftone", "speedlines", "white"])
            want_bar = rng.random() < 0.75
            rgb = np.full((out_size, out_size, 3), rng.randint(228, 255), dtype=np.uint8)
            if bg == "halftone":
                yy, xx = np.mgrid[0:out_size, 0:out_size]
                step = rng.choice([4, 5, 6])
                rgb[(xx % step < 2) & (yy % step < 2)] = rng.randint(70, 145)
            elif bg == "speedlines":
                for _ in range(rng.randint(20, 45)):
                    x0s, y0s = rng.randint(-30, out_size + 30), rng.randint(-30, out_size + 30)
                    ang = rng.uniform(0.0, 2.0 * math.pi)
                    ln = 320.0 * s_ratio
                    cv2.line(rgb, (x0s, y0s), (int(x0s + math.cos(ang) * ln), int(y0s + math.sin(ang) * ln)), (rng.randint(25, 100),) * 3, rng.randint(1, 2))
            burst_white = np.zeros((out_size, out_size), dtype=np.uint8)
            burst_outer = np.zeros((out_size, out_size), dtype=np.uint8)
            brx = rng.uniform(44.0, 64.0) * s_ratio
            bry = rng.uniform(48.0, 70.0) * s_ratio
            bcx = out_size * 0.5 + rng.uniform(-14.0, 14.0) * s_ratio
            bcy = out_size * 0.5 + rng.uniform(-14.0, 14.0) * s_ratio
            v3._draw_thick_spiky_burst_layer(burst_white, burst_outer, bcx, bcy, brx, bry, 24, s_ratio, rng)
            hard_bar = np.zeros((out_size, out_size), dtype=np.uint8)
            if want_bar:
                ys_b, xs_b = np.where(burst_outer > 0)
                bx0, bx1 = int(xs_b.min()), int(xs_b.max())
                side = rng.choice(["left", "right"])
                if side == "left":
                    hx1 = max(8, bx0 + round_half_up(rng.uniform(2.0, 8.0) * s_ratio))
                    hard_bar[:, :hx1] = 1
                else:
                    hx0 = min(out_size - 9, bx1 - round_half_up(rng.uniform(2.0, 8.0) * s_ratio))
                    hard_bar[:, hx0:] = 1
                hard_bar &= 1 - cv2.dilate(burst_white, v3.get_ellipse_kernel(3, s_ratio))
                rgb[hard_bar > 0] = (rng.randint(4, 24),) * 3
            own_rim = ((burst_outer > 0) & (burst_white == 0)).astype(np.uint8)
            rgb[own_rim > 0] = (rng.randint(2, 24),) * 3
            rgb[burst_white > 0] = (rng.randint(244, 255),) * 3
            gt = (burst_white | own_rim).astype(np.uint8)
            text_mask = np.zeros((out_size, out_size), dtype=np.uint8)
            if sc_fonts or tc_fonts:
                rgb, text_mask = v3.render_chinese_scanlation_in_crop(rgb, burst_white, text_mask, sc_fonts, tc_fonts, rng)
            inter_bar = (hard_bar & (1 - gt)).astype(np.uint8)
            neck_wall = np.zeros((out_size, out_size), dtype=np.uint8)
            other_inner = np.zeros((out_size, out_size), dtype=np.uint8)
        elif fam == "black_bg_uniflash":
            bg = "pure_black" if rng.random() < 0.80 else "half_black_gutter"
            sub = "urchin" if rng.random() < 0.80 else "jagged_white"
            rgb, gt, own_rim, text_mask, inter_bar = v3.synthesize_procedural_extreme_sample(
                sc_fonts,
                tc_fonts,
                rng,
                out_size=out_size,
                force_style="uniflash_black_bg",
                force_bg=bg,
                force_submode=sub,
            )
            neck_wall = np.zeros((out_size, out_size), dtype=np.uint8)
            other_inner = np.zeros((out_size, out_size), dtype=np.uint8)
        else:
            rgb, gt, own_rim, text_mask, inter_bar = v3.synthesize_procedural_extreme_sample(
                sc_fonts,
                tc_fonts,
                rng,
                out_size=out_size,
                force_style=fam,
            )
            other_inner = np.zeros((out_size, out_size), dtype=np.uint8)
            # For touching_pair or conjoined_chain with adjacent independent distractor:
            # inter_bar sits on the dilated contact seam between gt and other_mask!
            if fam in ("touching_pair", "conjoined_chain") and inter_bar.any():
                # Restrict neck_wall strictly to the shared seam touching gt (NOT open-white conjoined necks!)
                neck_wall = (cv2.dilate(inter_bar, k5) & cv2.dilate(gt, k7)).astype(np.uint8)
            else:
                neck_wall = np.zeros((out_size, out_size), dtype=np.uint8)

        inner = (gt & (1 - own_rim)).astype(np.uint8)
        ys, xs = np.where((text_mask > 0) & (inner > 0))
        if len(xs) == 0:
            ys, xs = np.where(inner > 0)
        if len(xs) == 0:
            ys, xs = np.where(gt > 0)
        if len(xs) > 0:
            pick = rng.randint(0, len(xs) - 1)
            tx, ty = float(xs[pick]), float(ys[pick])
        else:
            tx, ty = out_size * 0.5, out_size * 0.5
        return rgb, gt, own_rim, neck_wall, text_mask, inter_bar, other_inner, tx, ty

    def _worker_init_v4(wid: int) -> None:
        cv2.setNumThreads(0)
        try:
            cv2.ocl.setUseOpenCL(False)
        except Exception:
            pass
        v3.seed_worker(wid)

    def score_pages_by_boundary_ink_alignment(
        samples: List[dict],
        max_balloons_per_page: int = 16,
        max_pages: int = 0,
        seed: int = GOLD_VAL_SEED,
    ) -> List[Tuple[str, str, float, int]]:
        """
        Rank MS92 pages by mask-boundary ink gradient alignment to distinguish crisp pixel-exact
        hand-traced pages from coarse bbox/polygon Manga109 bulk pages.
        Returns list of (file_name, book, alignment_score, balloon_count).
        """
        by_page: Dict[str, List[dict]] = {}
        for s in samples:
            by_page.setdefault(s["file_name"], []).append(s)

        page_names = sorted(by_page.keys())
        if max_pages > 0 and len(page_names) > max_pages:
            eligible = [fn for fn in page_names if len(by_page[fn]) >= 3]
            pool = eligible if len(eligible) >= max_pages else page_names
            rng_s = random.Random(seed)
            by_book: Dict[str, List[str]] = {}
            for fn in pool:
                by_book.setdefault(by_page[fn][0]["book"], []).append(fn)
            for b_list in by_book.values():
                rng_s.shuffle(b_list)
            picked: List[str] = []
            books = sorted(by_book.keys())
            while len(picked) < max_pages:
                added = False
                for bk in books:
                    if by_book[bk]:
                        picked.append(by_book[bk].pop())
                        added = True
                        if len(picked) >= max_pages:
                            break
                if not added:
                    break
            page_names = sorted(picked)

        k3 = np.ones((3, 3), dtype=np.uint8)
        results: List[Tuple[str, str, float, int]] = []
        for fname in page_names:
            items = by_page[fname]
            book = items[0]["book"]
            bgr = cv2.imread(items[0]["image_path"], cv2.IMREAD_COLOR)
            if bgr is None:
                continue
            gray = cv2.cvtColor(bgr, cv2.COLOR_BGR2GRAY)
            h_img, w_img = gray.shape
            gx = cv2.Sobel(gray, cv2.CV_32F, 1, 0, ksize=3)
            gy = cv2.Sobel(gray, cv2.CV_32F, 0, 1, ksize=3)
            grad_mag = cv2.magnitude(gx, gy)
            grad_norm = np.clip(grad_mag / 255.0, 0.0, 1.0)
            edge_hit = cv2.dilate(((grad_mag >= 42.0) | (gray < 145)).astype(np.uint8), k3)

            b_scores: List[float] = []
            for it in items[:max_balloons_per_page]:
                bx, by, bw, bh = it["bbox"]
                x0 = max(0, int(math.floor(bx)) - 8)
                y0 = max(0, int(math.floor(by)) - 8)
                x1 = min(w_img, int(math.ceil(bx + bw)) + 8)
                y1 = min(h_img, int(math.ceil(by + bh)) + 8)
                if x1 <= x0 + 4 or y1 <= y0 + 4:
                    continue
                inst = v3.decode_coco_rle(it["balloon_seg"], h_img, w_img)
                if inst.shape != (h_img, w_img):
                    inst = cv2.resize(inst, (w_img, h_img), interpolation=cv2.INTER_NEAREST)
                sub = inst[y0:y1, x0:x1]
                band = (cv2.dilate(sub, k3) ^ cv2.erode(sub, k3))
                band_px = int(band.sum())
                if band_px < 16:
                    continue
                hit_rate = float(edge_hit[y0:y1, x0:x1][band > 0].mean())
                grad_mean = float(grad_norm[y0:y1, x0:x1][band > 0].mean())
                b_scores.append(hit_rate + 0.35 * grad_mean)

            score = float(np.mean(b_scores)) if b_scores else 0.0
            results.append((fname, book, score, len(items)))
        return results

    def build_stage0_gold_and_crisp_splits(
        train_samples: List[dict],
        val_samples: List[dict],
        n_gold_val_pages: int = GOLD_VAL_REAL_PAGES,
        n_crisp_train_pages: int = 71,
        seed: int = GOLD_VAL_SEED,
    ) -> Dict[str, Any]:
        """
        Stage 0 strict isolation:
          - From the 7 held-out `val_books`, select top `16` crisp real MS92 pages -> `gold_real_samples`
            (NEVER enters Teacher or Student training!).
          - Keep full `val_samples` (`Coarse Val`) completely untouched.
          - From `train_books`, select top `71` crisp edge-aligned real MS92 pages -> `crisp_train_samples`
            for clean-only Stage 1 Teacher training.
        """
        t0 = time.time()
        train_books = sorted({s["book"] for s in train_samples})
        val_books = sorted({s["book"] for s in val_samples})
        if set(train_books) & set(val_books):
            raise RuntimeError("ISOLATION BREACH: train_books and val_books overlap!")

        val_ranked = score_pages_by_boundary_ink_alignment(val_samples, max_pages=240, seed=seed)
        gold_page_names = set(
            select_gold_val_page_names_deterministic(
                val_ranked,
                train_books=train_books,
                n_pages=n_gold_val_pages,
                min_balloons_per_page=3,
                seed=seed,
            )
        )
        gold_real_samples = [s for s in val_samples if s["file_name"] in gold_page_names]

        train_ranked = score_pages_by_boundary_ink_alignment(train_samples, max_pages=480, seed=seed + 1)
        crisp_train_page_names = set(
            select_gold_val_page_names_deterministic(
                train_ranked,
                train_books=val_books,  # disjointness guard against val_books
                n_pages=n_crisp_train_pages,
                min_balloons_per_page=3,
                seed=seed + 1,
            )
        )
        crisp_train_samples = [s for s in train_samples if s["file_name"] in crisp_train_page_names]

        # Final hard isolation assertions
        assert {s["book"] for s in gold_real_samples}.isdisjoint(set(train_books))
        assert gold_page_names.isdisjoint({s["file_name"] for s in train_samples})
        assert crisp_train_page_names.isdisjoint(gold_page_names)
        assert {s["book"] for s in crisp_train_samples}.isdisjoint(set(val_books))

        print(
            f"==> [STAGE 0] Gold Val isolated in {time.time() - t0:.1f}s | "
            f"gold_real_pages={len(gold_page_names)} ({len(gold_real_samples)} balloons) + "
            f"120 deterministic hard procedural | coarse_val_balloons={len(val_samples):,} | "
            f"teacher_crisp_train_pages={len(crisp_train_page_names)} ({len(crisp_train_samples)} balloons)",
            flush=True,
        )
        return {
            "gold_real_page_names": sorted(gold_page_names),
            "gold_real_samples": gold_real_samples,
            "crisp_train_page_names": sorted(crisp_train_page_names),
            "crisp_train_samples": crisp_train_samples,
            "seed": seed,
            "train_books": train_books,
            "val_books": val_books,
        }

    # --------------------------------------------------------------------------
    # 5. Stage 1: Specialist 89M ConvNeXt-V2-Base 512x512 FPN Teacher
    # --------------------------------------------------------------------------

    def _ensure_timm(allow_pip_install: bool = True) -> Any:
        try:
            import timm  # type: ignore

            return timm
        except ImportError:
            if not allow_pip_install:
                raise
            print("==> [DEPS] Installing `timm` via pip for ConvNeXt-V2-Base Teacher...", flush=True)
            subprocess.check_call([sys.executable, "-m", "pip", "install", "-q", "timm"])
            import timm  # type: ignore

            return timm

    class _ConvBNAct(nn.Module):
        def __init__(self, in_ch: int, out_ch: int, k: int = 3, p: int = 1):
            super().__init__()
            self.conv = nn.Conv2d(in_ch, out_ch, k, stride=1, padding=p, bias=False)
            self.bn = nn.BatchNorm2d(out_ch)
            self.act = nn.SiLU(inplace=True)

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            return self.act(self.bn(self.conv(x)))

    class ConvNeXtV2TeacherFPN(nn.Module):
        """
        Specialist 89M ConvNeXt-V2-Base 512x512 Teacher with multi-scale FPN decoder:
          - Backbone: timm `convnextv2_base.fcmae_ft_in22k_in1k_384` (fallback `convnextv2_base`),
            `features_only=True, in_chans=5`, returning `[128, 256, 512, 1024]` feature maps.
          - FPN Decoder: lateral 1x1 -> 256 -> top-down smooth -> full-res 512x512 fusion with raw 5ch input
            -> 3-channel logits `(probSticker, probOwnRim, probNeckWall)`.
        """

        def __init__(
            self,
            in_chans: int = 5,
            out_chans: int = 3,
            fpn_dim: int = 256,
            pretrained: bool = True,
            allow_pip_install: bool = True,
            backbone_override: Optional[nn.Module] = None,
            backbone_channels: Optional[Sequence[int]] = None,
        ):
            super().__init__()
            self.in_chans = int(in_chans)
            self.out_chans = int(out_chans)
            if backbone_override is not None:
                self.backbone = backbone_override
                chs = list(backbone_channels or [128, 256, 512, 1024])
            else:
                timm = _ensure_timm(allow_pip_install=allow_pip_install)
                backbone = None
                last_err: Optional[Exception] = None
                for model_name in ("convnextv2_base.fcmae_ft_in22k_in1k_384", "convnextv2_base"):
                    try:
                        backbone = timm.create_model(
                            model_name,
                            pretrained=pretrained,
                            features_only=True,
                            in_chans=self.in_chans,
                        )
                        print(f"[TEACHER] Loaded timm backbone '{model_name}' (pretrained={pretrained}, in_chans={self.in_chans})", flush=True)
                        break
                    except Exception as exc:
                        last_err = exc
                        print(f"[WARN] Could not load timm backbone '{model_name}': {exc}", flush=True)
                if backbone is None:
                    raise RuntimeError(f"Failed creating ConvNeXt-V2-Base teacher backbone: {last_err}")
                self.backbone = backbone
                chs = list(self.backbone.feature_info.channels())

            if len(chs) != 4:
                raise ValueError(f"Expected 4-stage FPN backbone channels, got {chs}")

            self.laterals = nn.ModuleList([nn.Conv2d(c, fpn_dim, 1, bias=False) for c in chs])
            self.lat_bns = nn.ModuleList([nn.BatchNorm2d(fpn_dim) for _ in chs])
            self.smooths = nn.ModuleList([_ConvBNAct(fpn_dim, fpn_dim, 3, 1) for _ in chs])

            self.fuse_s4 = _ConvBNAct(fpn_dim * 4, 128, 3, 1)
            self.up_s2 = _ConvBNAct(128, 64, 3, 1)
            self.refine_s1 = nn.Sequential(
                _ConvBNAct(64 + self.in_chans, 48, 3, 1),
                _ConvBNAct(48, 48, 3, 1),
            )
            self.head = nn.Conv2d(48, self.out_chans, 1, bias=True)

        def forward(self, x: torch.Tensor) -> torch.Tensor:
            h_in, w_in = int(x.shape[-2]), int(x.shape[-1])
            feats = self.backbone(x)
            p = [F.silu(bn(lat(f))) for f, lat, bn in zip(feats, self.laterals, self.lat_bns)]
            for idx in range(len(p) - 2, -1, -1):
                p[idx] = p[idx] + F.interpolate(p[idx + 1], size=p[idx].shape[-2:], mode="bilinear", align_corners=False)
            p = [sm(pi) for pi, sm in zip(p, self.smooths)]

            s4_h, s4_w = p[0].shape[-2:]
            aligned = [p[0]] + [F.interpolate(pi, size=(s4_h, s4_w), mode="bilinear", align_corners=False) for pi in p[1:]]
            f4 = self.fuse_s4(torch.cat(aligned, dim=1))
            f2 = self.up_s2(F.interpolate(f4, size=(h_in // 2, w_in // 2), mode="bilinear", align_corners=False))
            f1 = F.interpolate(f2, size=(h_in, w_in), mode="bilinear", align_corners=False)
            ref = self.refine_s1(torch.cat([f1, x], dim=1))
            return self.head(ref)

    def build_real_crop_v4(
        item: dict,
        page_rgb: np.ndarray,
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        rng: random.Random,
        out_size: int,
        is_train: bool,
        zh_prob: float = 0.35,
        fixed_scale: Optional[float] = None,
    ) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, Tuple[int, int, int]]:
        """
        Extract real MS92 crop with exact page-level `neck_wall` (dilated adjacent balloon seam),
        `gt_sticker`, `own_rim`, `text_mask`, `inter_barrier`, `enclosed_mask`, and `(rx0, ry0, span)`.
        """
        h_img, w_img = page_rgb.shape[:2]
        s_ratio = float(out_size) / 256.0
        inst_mask = v3.decode_coco_rle(item["balloon_seg"], h_img, w_img)
        if inst_mask.shape != (h_img, w_img):
            inst_mask = cv2.resize(inst_mask, (w_img, h_img), interpolation=cv2.INTER_NEAREST)

        inst_mask, merged_indices, rel_text_segs, non_merged_other_segs, rel_char_segs = v3.merge_ms92_open_neck_siblings(
            page_rgb, inst_mask, item, h_img, w_img
        )

        ys, xs = np.where(inst_mask > 0)
        if len(xs) < 16:
            bx, by, bbw, bbh = item["bbox"]
            x0, y0 = max(0, int(bx)), max(0, int(by))
            x1, y1 = min(w_img, max(x0 + 8, int(bx + bbw))), min(h_img, max(y0 + 8, int(by + bbh)))
        else:
            x0, x1 = int(xs.min()), int(xs.max()) + 1
            y0, y1 = int(ys.min()), int(ys.max()) + 1
        bw, bh = max(8, x1 - x0), max(8, y1 - y0)

        scale_mul = fixed_scale if fixed_scale is not None else (rng.uniform(1.20, 2.25) if is_train else 1.48)
        span = max(32, int(max(bw, bh) * scale_mul))
        cx = (x0 + x1) * 0.5 + (rng.uniform(-0.20, 0.20) * bw if (is_train and fixed_scale is None) else 0.0)
        cy = (y0 + y1) * 0.5 + (rng.uniform(-0.20, 0.20) * bh if (is_train and fixed_scale is None) else 0.0)
        rx0, ry0 = round_half_up(cx - span * 0.5), round_half_up(cy - span * 0.5)
        rx1, ry1 = rx0 + span, ry0 + span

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
            crop_rgb_raw[dy0:dy1, dx0:dx1] = page_rgb[sy0:sy1, sx0:sx1]
            crop_inst_raw[dy0:dy1, dx0:dx1] = inst_mask[sy0:sy1, sx0:sx1]
            for oseg in non_merged_other_segs:
                om = v3.decode_coco_rle(oseg, h_img, w_img)
                if om.shape == (h_img, w_img):
                    crop_other_raw[dy0:dy1, dx0:dx1] |= om[sy0:sy1, sx0:sx1]
            for cseg in rel_char_segs:
                cm = v3.decode_coco_rle(cseg, h_img, w_img)
                if cm.shape == (h_img, w_img):
                    crop_char_raw[dy0:dy1, dx0:dx1] |= cm[sy0:sy1, sx0:sx1]
            for tseg in rel_text_segs:
                tm = v3.decode_coco_rle(tseg, h_img, w_img)
                if tm.shape == (h_img, w_img):
                    crop_txt_raw[dy0:dy1, dx0:dx1] |= tm[sy0:sy1, sx0:sx1]

        crop_other_raw &= 1 - crop_inst_raw
        crop_txt_raw &= crop_inst_raw

        S = int(out_size)
        crop_rgb = cv2.resize(crop_rgb_raw, (S, S), interpolation=cv2.INTER_AREA)
        crop_inst = (cv2.resize(crop_inst_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
        crop_other = (cv2.resize(crop_other_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
        crop_char = (
            (cv2.resize(crop_char_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
            if crop_char_raw.any()
            else None
        )
        crop_txt = (cv2.resize(crop_txt_raw.astype(np.float32), (S, S), interpolation=cv2.INTER_LINEAR) >= 0.35).astype(np.uint8)

        crop_gray = cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2GRAY)
        crop_gt, crop_own_rim, crop_bar, _is_blk = v3.build_ms92_dual_branch_gt(
            crop_gray, crop_inst, crop_other, sub_char=crop_char, s_ratio=s_ratio
        )

        # Page-level real `probNeckWall`: dilated intersection of target balloon and non-merged adjacent balloons
        if crop_other.any():
            k7 = v3.get_ellipse_kernel(7, s_ratio)
            crop_neck = (cv2.dilate(crop_gt, k7) & cv2.dilate(crop_other, k7)).astype(np.uint8)
        else:
            crop_neck = np.zeros((S, S), dtype=np.uint8)

        enclosed_mask = np.zeros((S, S), dtype=np.uint8)
        if is_train and (sc_fonts or tc_fonts) and rng.random() < zh_prob:
            want_enc = rng.random() < v3.ENCLOSED_CHAR_TAP_RATIO
            text_target = crop_inst if int(crop_inst.sum()) >= round_half_up(120.0 * s_ratio * s_ratio) else crop_gt
            crop_rgb, zh_txt, enc_m = v3.render_chinese_scanlation_in_crop(
                crop_rgb,
                text_target,
                crop_txt,
                sc_fonts,
                tc_fonts,
                rng,
                force_enclosed=want_enc,
                return_enclosed_mask=True,
            )
            tap_txt = zh_txt if zh_txt.any() else crop_txt
            if want_enc and enc_m.any():
                enclosed_mask = enc_m
        else:
            tap_txt = crop_txt

        if is_train:
            # Elastic / tone / ink / JPEG / flip augmentations for crisp real crops
            if rng.random() < 0.22:
                grid_c = 6
                dx_s = np.array([[rng.uniform(-1.0, 1.0) for _ in range(grid_c)] for _ in range(grid_c)], dtype=np.float32)
                dy_s = np.array([[rng.uniform(-1.0, 1.0) for _ in range(grid_c)] for _ in range(grid_c)], dtype=np.float32)
                amp = rng.uniform(2.0, 5.5) * s_ratio
                dx = cv2.resize(dx_s, (S, S), interpolation=cv2.INTER_CUBIC) * amp
                dy = cv2.resize(dy_s, (S, S), interpolation=cv2.INTER_CUBIC) * amp
                gx_e, gy_e = v3.get_grid_xy(S)
                map_x = (gx_e + dx).astype(np.float32)
                map_y = (gy_e + dy).astype(np.float32)
                crop_rgb = cv2.remap(crop_rgb, map_x, map_y, cv2.INTER_LINEAR, borderMode=cv2.BORDER_REPLICATE)
                crop_gt = cv2.remap(crop_gt, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
                crop_own_rim = cv2.remap(crop_own_rim, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
                crop_neck = cv2.remap(crop_neck, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
                tap_txt = cv2.remap(tap_txt, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
                crop_bar = cv2.remap(crop_bar, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
                enclosed_mask = cv2.remap(enclosed_mask, map_x, map_y, cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0)
            if rng.random() < 0.30:
                # Subtle ink contrast/gamma jitter
                gamma = rng.uniform(0.82, 1.22)
                lut = np.clip(((np.arange(256, dtype=np.float32) / 255.0) ** gamma) * 255.0, 0, 255).astype(np.uint8)
                crop_rgb = lut[crop_rgb]
            if rng.random() < 0.35:
                tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(195, 250)], dtype=np.float32)
                crop_rgb = np.clip(crop_rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
            if rng.random() < 0.35:
                q = rng.randint(45, 82)
                ok, enc = cv2.imencode(".jpg", cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2BGR), [int(cv2.IMWRITE_JPEG_QUALITY), q])
                if ok:
                    dec = cv2.imdecode(enc, cv2.IMREAD_COLOR)
                    if dec is not None:
                        crop_rgb = cv2.cvtColor(dec, cv2.COLOR_BGR2RGB)
            if rng.random() < 0.35:
                crop_rgb = np.fliplr(crop_rgb).copy()
                crop_gt = np.fliplr(crop_gt).copy()
                crop_own_rim = np.fliplr(crop_own_rim).copy()
                crop_neck = np.fliplr(crop_neck).copy()
                tap_txt = np.fliplr(tap_txt).copy()
                crop_bar = np.fliplr(crop_bar).copy()
                enclosed_mask = np.fliplr(enclosed_mask).copy()

        return crop_rgb, crop_gt, crop_own_rim, crop_neck, tap_txt, crop_bar, enclosed_mask, (rx0, ry0, span)

    class _PageLRUCache:
        def __init__(self, max_items: int = 128):
            self._cache: "OrderedDict[str, np.ndarray]" = OrderedDict()
            self._max = int(max_items)

        def read_rgb(self, path: str) -> np.ndarray:
            cached = self._cache.get(path)
            if cached is not None:
                self._cache.move_to_end(path)
                return cached
            bgr = cv2.imread(path, cv2.IMREAD_COLOR)
            if bgr is None:
                raise RuntimeError(f"Failed to read {path}")
            rgb = cv2.cvtColor(bgr, cv2.COLOR_BGR2RGB)
            self._cache[path] = rgb
            if len(self._cache) > self._max:
                self._cache.popitem(last=False)
            return rgb

    class TeacherCleanDatasetV4(Dataset):
        """
        Clean-only Stage 1 Teacher training dataset (NO coarse Manga109 bulk!):
          - 71 crispest edge-aligned real MS92 pages from train_books (20x oversampled)
          - 50,000 high-fidelity procedural pixel-exact synthetic pool
          - 12% hard negatives (incl. OOD geometric emblems)
        """

        def __init__(
            self,
            crisp_real_samples: List[dict],
            train_pages: List[dict],
            sc_fonts: List[Path],
            tc_fonts: List[Path],
            out_size: int = DEFAULT_TEACHER_SIZE,
            samples_per_epoch: int = DEFAULT_TEACHER_SAMPLES_PER_EPOCH,
            synth_pool_size: int = 50000,
            real_oversample: int = 20,
            neg_ratio: float = 0.12,
        ):
            self.crisp_real = crisp_real_samples
            self.train_pages = train_pages
            self.sc_fonts = sc_fonts
            self.tc_fonts = tc_fonts
            self.out_size = int(out_size)
            self.samples_per_epoch = int(samples_per_epoch)
            self.synth_pool_size = int(synth_pool_size)
            self.real_weight = len(crisp_real_samples) * max(1, int(real_oversample))
            self.real_prob = (
                float(self.real_weight) / float(max(1, self.real_weight + self.synth_pool_size))
                if crisp_real_samples
                else 0.0
            )
            self.neg_ratio = float(neg_ratio)
            self.grid_x, self.grid_y = v3.get_grid_xy(self.out_size)
            self._pages = _PageLRUCache(128)

        def __len__(self) -> int:
            return self.samples_per_epoch

        def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
            rng = random
            S = self.out_size
            if rng.random() < self.neg_ratio:
                if (not self.train_pages) or rng.random() < 0.45:
                    rgb, tx, ty = v3.synthesize_ood_emblem_negative(rng, S, apply_domain_aug=True)
                else:
                    page = self.train_pages[rng.randint(0, len(self.train_pages) - 1)]
                    page_rgb = self._pages.read_rgb(page["image_path"])
                    h_img, w_img = page_rgb.shape[:2]
                    pts = page["char_pts"] if (len(page["char_pts"]) > 0 and rng.random() < 0.70) else page["bg_pts"]
                    pick = rng.randint(0, len(pts) - 1)
                    px, py = int(pts[pick, 0]), int(pts[pick, 1])
                    min_side = float(min(w_img, h_img))
                    span = max(64, round_half_up(rng.uniform(min_side / 6.0, min_side * 0.55)))
                    rx0 = round_half_up(px - span * 0.5 + rng.uniform(-0.2, 0.2) * span)
                    ry0 = round_half_up(py - span * 0.5 + rng.uniform(-0.2, 0.2) * span)
                    crop = np.full((span, span, 3), 255, dtype=np.uint8)
                    sx0, sy0, sx1, sy1 = max(0, rx0), max(0, ry0), min(w_img, rx0 + span), min(h_img, ry0 + span)
                    if sx1 > sx0 and sy1 > sy0:
                        crop[sy0 - ry0 : sy1 - ry0, sx0 - rx0 : sx1 - rx0] = page_rgb[sy0:sy1, sx0:sx1]
                    rgb = cv2.resize(crop, (S, S), interpolation=cv2.INTER_AREA)
                    tx = float(np.clip((px - rx0) * (S / float(span)), 8.0, S - 9.0))
                    ty = float(np.clip((py - ry0) * (S / float(span)), 8.0, S - 9.0))
                inp = build_v4_input_5ch(rgb, tx, ty, self.grid_x, self.grid_y, in_channels=5)
                tgt3 = np.zeros((3, S, S), dtype=np.float32)
                bar = np.zeros((1, S, S), dtype=np.float32)
                return torch.from_numpy(inp), torch.from_numpy(tgt3), torch.from_numpy(bar), torch.tensor(1.0, dtype=torch.float32)

            if self.crisp_real and rng.random() < self.real_prob:
                item = self.crisp_real[rng.randint(0, len(self.crisp_real) - 1)]
                page_rgb = self._pages.read_rgb(item["image_path"])
                rgb, gt, own_rim, neck_wall, tap_txt, bar, enc_m, _ = build_real_crop_v4(
                    item, page_rgb, self.sc_fonts, self.tc_fonts, rng, S, is_train=True
                )
                s_ratio = float(S) / 256.0
                er = cv2.erode(gt, v3.get_ellipse_kernel(5, s_ratio))
                fg = er if er.any() else gt
                ys, xs = np.where(((enc_m > 0) | (tap_txt > 0)) & (fg > 0))
                if len(xs) == 0:
                    ys, xs = np.where(fg > 0)
                if len(xs) > 0:
                    p = rng.randint(0, len(xs) - 1)
                    tx, ty = float(xs[p]), float(ys[p])
                else:
                    tx, ty = S * 0.5, S * 0.5
            else:
                # Sample from deterministic 50,000-entry virtual procedural pool + fresh tap jitter
                pool_seed = SEED * 9001 + rng.randint(0, self.synth_pool_size - 1)
                synth_rng = random.Random(pool_seed)
                rgb, gt, own_rim, neck_wall, _txt, bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                    self.sc_fonts, self.tc_fonts, synth_rng, out_size=S
                )

            inp = build_v4_input_5ch(rgb, tx, ty, self.grid_x, self.grid_y, in_channels=5)
            tgt3 = np.stack([gt, own_rim, neck_wall], axis=0).astype(np.float32)
            return (
                torch.from_numpy(inp),
                torch.from_numpy(tgt3),
                torch.from_numpy(bar[None, :, :].astype(np.float32)),
                torch.tensor(0.0, dtype=torch.float32),
            )

    class GoldValDatasetV4(Dataset):
        """
        Strictly isolated Gold Pixel-Exact Val benchmark (fixed seed 20261214):
          - Real crisp MS92 balloons from 16 held-out val_books pages
          - 120 deterministic hard procedural pixel-exact samples:
            30 x 45-deg AA shared-wall pairs, 30 x 24-spike explosion dark-rim,
            30 x pure black-bg white-silk uniflash, 30 x open-comb stylistic gap.
        """

        def __init__(
            self,
            gold_real_samples: List[dict],
            sc_fonts: List[Path],
            tc_fonts: List[Path],
            out_size: int = DEFAULT_V4_INPUT_SIZE,
            in_channels: int = DEFAULT_V4_IN_CHANNELS,
            seed: int = GOLD_VAL_SEED,
        ):
            self.gold_real = list(gold_real_samples)
            self.sc_fonts = sc_fonts
            self.tc_fonts = tc_fonts
            self.out_size = int(out_size)
            self.in_channels = int(in_channels)
            self.seed = int(seed)
            self.grid_x, self.grid_y = v3.get_grid_xy(self.out_size)
            self._pages = _PageLRUCache(32)
            self.proc_specs: List[Tuple[str, int]] = []
            for fam, cnt in GOLD_VAL_PROCEDURAL_QUOTAS:
                for k in range(cnt):
                    self.proc_specs.append((fam, k))

        def __len__(self) -> int:
            return len(self.gold_real) + len(self.proc_specs)

        def get_raw_sample(self, idx: int) -> Tuple[str, np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray, float, float]:
            """Returns (tag, rgb, gt_sticker, own_rim, neck_wall, other_inner, tx, ty)."""
            S = self.out_size
            rng = random.Random(self.seed + idx * 131 + 17)
            if idx < len(self.gold_real):
                item = self.gold_real[idx]
                page_rgb = self._pages.read_rgb(item["image_path"])
                rgb, gt, own_rim, neck_wall, tap_txt, _bar, _enc, _ = build_real_crop_v4(
                    item, page_rgb, self.sc_fonts, self.tc_fonts, rng, S, is_train=False, zh_prob=0.0, fixed_scale=1.48
                )
                s_ratio = float(S) / 256.0
                er = cv2.erode(gt, v3.get_ellipse_kernel(5, s_ratio))
                fg = er if er.any() else gt
                ys, xs = np.where((tap_txt > 0) & (fg > 0))
                if len(xs) == 0:
                    ys, xs = np.where(fg > 0)
                tx = float(xs.mean()) if len(xs) else S * 0.5
                ty = float(ys.mean()) if len(ys) else S * 0.5
                other_inner = np.zeros((S, S), dtype=np.uint8)
                return f"GoldReal-{idx:03d}", rgb, gt, own_rim, neck_wall, other_inner, tx, ty

            fam, k = self.proc_specs[idx - len(self.gold_real)]
            rgb, gt, own_rim, neck_wall, _txt, _bar, other_inner, tx, ty = synthesize_v4_pixel_exact_sample(
                self.sc_fonts, self.tc_fonts, rng, out_size=S, force_family=fam
            )
            return f"GoldProc-{fam}-{k:02d}", rgb, gt, own_rim, neck_wall, other_inner, tx, ty

        def __getitem__(self, idx: int) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor, torch.Tensor]:
            _tag, rgb, gt, own_rim, neck_wall, _oth, tx, ty = self.get_raw_sample(idx)
            inp = build_v4_input_5ch(rgb, tx, ty, self.grid_x, self.grid_y, in_channels=self.in_channels)
            tgt3 = np.stack([gt, own_rim, neck_wall], axis=0).astype(np.float32)
            return (
                torch.from_numpy(inp),
                torch.from_numpy(tgt3),
                torch.tensor([tx, ty], dtype=torch.float32),
                torch.tensor(1 if idx < len(self.gold_real) else 0, dtype=torch.int64),
            )

    def _teacher_multitask_loss(
        logits: torch.Tensor,
        tgt3: torch.Tensor,
        inter_barrier: torch.Tensor,
        is_neg: torch.Tensor,
    ) -> torch.Tensor:
        """Clean pixel-exact 3-head Dice + Focal + Boundary BCE loss for ConvNeXt-V2-Base Teacher."""
        probs = torch.sigmoid(logits.float())
        pos_mask = (1.0 - is_neg).float()
        neg_4d = is_neg.view(-1, 1, 1, 1).float()

        t_st = tgt3[:, 0:1].float()
        t_rim = tgt3[:, 1:2].float()
        t_neck = tgt3[:, 2:3].float()

        with torch.no_grad():
            dil = F.max_pool2d(t_st, 3, 1, 1)
            ero = -F.max_pool2d(-t_st, 3, 1, 1)
            bd = (dil - ero).clamp(0.0, 1.0)
            w_st = 1.0 + 3.0 * bd + 6.0 * inter_barrier.float() + 4.0 * t_neck + 0.8 * neg_4d

        # Sticker focal + dice + boundary BCE
        bce_st = F.binary_cross_entropy_with_logits(logits[:, 0:1].float(), t_st, reduction="none")
        pt_st = probs[:, 0:1] * t_st + (1.0 - probs[:, 0:1]) * (1.0 - t_st)
        focal_st = (((1.0 - pt_st).clamp(0.0, 1.0) ** 2.0) * bce_st * w_st).mean(dim=(1, 2, 3))
        inter_st = (probs[:, 0:1] * t_st).sum(dim=(1, 2, 3))
        dice_st = 1.0 - (2.0 * inter_st + 1.0) / (probs[:, 0:1].sum(dim=(1, 2, 3)) + t_st.sum(dim=(1, 2, 3)) + 1.0)

        # OwnRim focal + dice
        w_rim = 1.0 + 3.0 * t_rim + 4.0 * inter_barrier.float() + 4.0 * neg_4d
        bce_rim = F.binary_cross_entropy_with_logits(logits[:, 1:2].float(), t_rim, weight=w_rim, reduction="none").mean(dim=(1, 2, 3))
        has_rim = (t_rim.sum(dim=(1, 2, 3)) > 0.5).float() * pos_mask
        dice_rim = 1.0 - (2.0 * (probs[:, 1:2] * t_rim).sum(dim=(1, 2, 3)) + 1.0) / (
            probs[:, 1:2].sum(dim=(1, 2, 3)) + t_rim.sum(dim=(1, 2, 3)) + 1.0
        )

        # NeckWall focal + dice (strongly weighted when touching seam exists)
        w_neck = 1.0 + 6.0 * t_neck + 2.0 * neg_4d
        bce_neck = F.binary_cross_entropy_with_logits(logits[:, 2:3].float(), t_neck, weight=w_neck, reduction="none").mean(dim=(1, 2, 3))
        has_neck = (t_neck.sum(dim=(1, 2, 3)) > 0.5).float() * pos_mask
        dice_neck = 1.0 - (2.0 * (probs[:, 2:3] * t_neck).sum(dim=(1, 2, 3)) + 1.0) / (
            probs[:, 2:3].sum(dim=(1, 2, 3)) + t_neck.sum(dim=(1, 2, 3)) + 1.0
        )

        # Negative peak suppression
        peak_st = probs[:, 0].flatten(1).amax(dim=1)
        neg_pen = (is_neg.float() * (peak_st ** 2)).sum() / is_neg.sum().float().clamp_min(1.0)

        loss = (
            0.45 * focal_st
            + 0.45 * pos_mask * dice_st
            + 0.35 * (0.5 * bce_rim + 0.5 * has_rim * dice_rim)
            + 0.35 * (0.5 * bce_neck + 0.5 * has_neck * dice_neck)
        ).mean() + 0.08 * neg_pen
        return loss

    @torch.no_grad()
    def evaluate_gold_val_v4(
        model: nn.Module,
        loader: DataLoader,
        device: torch.device,
        use_neck_cut: bool = False,
    ) -> Dict[str, float]:
        """Evaluate Gold Pixel-Exact Val (sticker mIoU, BF1, rim F1, neck F1, real vs proc breakdown)."""
        model.eval()
        ious_all: List[float] = []
        ious_real: List[float] = []
        ious_proc: List[float] = []
        bf1s: List[float] = []
        rim_recalls: List[float] = []
        neck_f1s: List[float] = []
        use_bf16 = device.type == "cuda" and torch.cuda.is_bf16_supported()
        amp_dtype = torch.bfloat16 if use_bf16 else torch.float16

        for inp, tgt3, tap_xy, is_real in loader:
            inp = inp.to(device, non_blocking=True)
            with torch.amp.autocast("cuda", dtype=amp_dtype, enabled=(device.type == "cuda")):
                logits = model(inp)
            probs = torch.sigmoid(logits.float()).cpu().numpy()
            t_np = tgt3.numpy()
            taps = tap_xy.numpy()
            real_flags = is_real.numpy()

            for bi in range(probs.shape[0]):
                p_st = probs[bi, 0]
                if use_neck_cut and probs.shape[1] >= 3:
                    pred_st, _ = apply_stage3_neck_wall_cut(p_st, probs[bi, 2], float(taps[bi, 0]), float(taps[bi, 1]))
                else:
                    pred_st = (p_st >= 0.5).astype(np.uint8)
                gt_st = (t_np[bi, 0] >= 0.5).astype(np.uint8)
                inter = float((pred_st & gt_st).sum())
                union = float(max(1, (pred_st | gt_st).sum()))
                iou = inter / union
                ious_all.append(iou)
                if int(real_flags[bi]) == 1:
                    ious_real.append(iou)
                else:
                    ious_proc.append(iou)

                k3 = np.ones((3, 3), dtype=np.uint8)
                pb = cv2.dilate(pred_st, k3) ^ cv2.erode(pred_st, k3)
                gb = cv2.dilate(gt_st, k3) ^ cv2.erode(gt_st, k3)
                bf1 = (2.0 * float((pb & gb).sum())) / float(max(1, int(pb.sum()) + int(gb.sum())))
                bf1s.append(bf1)

                if probs.shape[1] >= 2:
                    gt_rim = (t_np[bi, 1] >= 0.5).astype(np.uint8)
                    if gt_rim.sum() > 0:
                        pr_rim = ((pred_st > 0) & (probs[bi, 1] >= 0.35)).astype(np.uint8)
                        rim_recalls.append(float((pr_rim & gt_rim).sum()) / float(gt_rim.sum()))

                if probs.shape[1] >= 3:
                    gt_neck = (t_np[bi, 2] >= 0.5).astype(np.uint8)
                    if gt_neck.sum() > 0:
                        pr_neck = (probs[bi, 2] >= 0.45).astype(np.uint8)
                        nf1 = (2.0 * float((pr_neck & gt_neck).sum())) / float(max(1, int(pr_neck.sum()) + int(gt_neck.sum())))
                        neck_f1s.append(nf1)

        return {
            "gold_val_miou": round(float(np.mean(ious_all)) if ious_all else 0.0, 5),
            "gold_val_real_miou": round(float(np.mean(ious_real)) if ious_real else 0.0, 5),
            "gold_val_proc_miou": round(float(np.mean(ious_proc)) if ious_proc else 0.0, 5),
            "gold_val_bf1": round(float(np.mean(bf1s)) if bf1s else 0.0, 5),
            "gold_val_rim_recall": round(float(np.mean(rim_recalls)) if rim_recalls else 0.0, 5),
            "gold_val_neck_f1": round(float(np.mean(neck_f1s)) if neck_f1s else 0.0, 5),
            "gold_val_count": len(ious_all),
        }

    def run_stage1_train_teacher(
        args: argparse.Namespace,
        stage0: Dict[str, Any],
        train_pages: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        device: torch.device,
    ) -> Tuple[Path, Dict[str, Any]]:
        """Train 89M ConvNeXt-V2-Base 512x512 Teacher in BF16 AMP on clean-only data."""
        work_dir = Path(args.work_dir)
        work_dir.mkdir(parents=True, exist_ok=True)
        ckpt_path = Path(args.teacher_ckpt) if args.teacher_ckpt else (work_dir / "teacher_best.pt")
        metrics_path = work_dir / "teacher_metrics.json"

        t_size = int(args.teacher_size)
        teacher = ConvNeXtV2TeacherFPN(in_chans=5, out_chans=3, fpn_dim=256, pretrained=True).to(device)
        n_params = sum(p.numel() for p in teacher.parameters())
        micro_bs = int(args.teacher_batch_size)
        grad_accum = max(1, int(args.teacher_grad_accum))
        grad_ckpt_enabled = False
        gpu_desc = str(device)
        if device.type == "cuda":
            props = torch.cuda.get_device_properties(device)
            vram_gb = props.total_memory / (1024.0 ** 3)
            gpu_desc = f"{props.name} ({vram_gb:.1f} GiB)"
            # Keep effective batch size = 32:
            # - On A100 (>=36 GiB): micro_bs=16 without grad_ckpt (~20 GiB peak, ~35% faster than grad_ckpt).
            # - On L4 (<36 GiB): micro_bs=16 with grad_ckpt (~11 GiB peak, much higher throughput than micro_bs=8).
            micro_bs = min(micro_bs, 16)
            grad_accum = max(1, 32 // max(1, micro_bs))
            if vram_gb < 36.0 and hasattr(teacher.backbone, "set_grad_checkpointing"):
                try:
                    teacher.backbone.set_grad_checkpointing(True)
                    grad_ckpt_enabled = True
                except Exception as exc:
                    print(f"[WARN] Could not enable teacher grad checkpointing: {exc}", flush=True)
        print(
            f"==> [STAGE 1] Training ConvNeXt-V2-Base Teacher ({n_params / 1e6:.2f}M params) at {t_size}x{t_size} "
            f"on {gpu_desc} (micro_bs={micro_bs}, grad_accum={grad_accum}, eff_bs={micro_bs * grad_accum}, grad_ckpt={grad_ckpt_enabled})...",
            flush=True,
        )

        train_ds = TeacherCleanDatasetV4(
            crisp_real_samples=stage0["crisp_train_samples"],
            train_pages=train_pages,
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            out_size=t_size,
            samples_per_epoch=int(args.teacher_samples_per_epoch),
            synth_pool_size=int(args.synth_teacher_pool),
            real_oversample=20,
        )
        gold_ds = GoldValDatasetV4(
            gold_real_samples=stage0["gold_real_samples"],
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            out_size=t_size,
            in_channels=5,
            seed=GOLD_VAL_SEED,
        )

        nw_t = int(args.num_workers)
        loader_kw_t: Dict[str, Any] = {"prefetch_factor": 4, "persistent_workers": True} if nw_t > 0 else {}
        train_loader = DataLoader(
            train_ds,
            batch_size=micro_bs,
            shuffle=True,
            num_workers=nw_t,
            pin_memory=(device.type == "cuda"),
            drop_last=True,
            worker_init_fn=_worker_init_v4 if nw_t > 0 else None,
            **loader_kw_t,
        )
        nw_g = max(0, min(2, nw_t))
        gold_loader = DataLoader(
            gold_ds,
            batch_size=micro_bs,
            shuffle=False,
            num_workers=nw_g,
            pin_memory=(device.type == "cuda"),
            worker_init_fn=_worker_init_v4 if nw_g > 0 else None,
        )

        bb_params = list(teacher.backbone.parameters())
        bb_ids = {id(p) for p in bb_params}
        dec_params = [p for p in teacher.parameters() if id(p) not in bb_ids]
        optimizer = torch.optim.AdamW(
            [
                {"params": bb_params, "lr": float(args.teacher_lr) * 0.35},
                {"params": dec_params, "lr": float(args.teacher_lr)},
            ],
            weight_decay=1e-2,
        )
        epochs = int(args.teacher_epochs)
        total_opt_steps = max(1, (len(train_loader) // grad_accum) * epochs)
        warmup_steps = max(1, int(total_opt_steps * 0.08))

        def lr_lambda(step: int) -> float:
            if step < warmup_steps:
                return float(step + 1) / float(warmup_steps)
            prog = float(step - warmup_steps) / float(max(1, total_opt_steps - warmup_steps))
            return 0.05 + 0.95 * 0.5 * (1.0 + math.cos(math.pi * min(1.0, prog)))

        scheduler = torch.optim.lr_scheduler.LambdaLR(optimizer, lr_lambda)
        use_bf16 = device.type == "cuda" and torch.cuda.is_bf16_supported()
        amp_dtype = torch.bfloat16 if use_bf16 else torch.float16
        scaler = torch.amp.GradScaler("cuda", enabled=(device.type == "cuda" and not use_bf16))

        best_gold_miou = -1.0
        history: List[Dict[str, Any]] = []
        t_start = time.time()

        for ep in range(1, epochs + 1):
            teacher.train()
            ep_t0 = time.time()
            loss_sum = 0.0
            n_steps = 0
            optimizer.zero_grad(set_to_none=True)

            for step_i, (inp, tgt3, bar, is_neg) in enumerate(train_loader, 1):
                inp = inp.to(device, non_blocking=True)
                tgt3 = tgt3.to(device, non_blocking=True)
                bar = bar.to(device, non_blocking=True)
                is_neg = is_neg.to(device, non_blocking=True)

                with torch.amp.autocast("cuda", dtype=amp_dtype, enabled=(device.type == "cuda")):
                    logits = teacher(inp)
                    loss = _teacher_multitask_loss(logits, tgt3, bar, is_neg) / float(grad_accum)

                if scaler.is_enabled():
                    scaler.scale(loss).backward()
                else:
                    loss.backward()

                loss_sum += float(loss.item()) * float(grad_accum)
                n_steps += 1

                if (step_i % grad_accum) == 0 or step_i == len(train_loader):
                    if scaler.is_enabled():
                        scaler.unscale_(optimizer)
                    torch.nn.utils.clip_grad_norm_(teacher.parameters(), 2.0)
                    if scaler.is_enabled():
                        scaler.step(optimizer)
                        scaler.update()
                    else:
                        optimizer.step()
                    optimizer.zero_grad(set_to_none=True)
                    scheduler.step()

                if step_i == 1 or step_i % 75 == 0:
                    dt_s = max(1e-3, time.time() - ep_t0)
                    print(
                        f"    [TEACHER Ep {ep:02d}/{epochs} step {step_i}/{len(train_loader)}] "
                        f"loss={loss_sum / max(1, n_steps):.4f} ({step_i * micro_bs / dt_s:.1f} img/s, {dt_s:.1f}s)",
                        flush=True,
                    )

            gold_m = evaluate_gold_val_v4(teacher, gold_loader, device, use_neck_cut=False)
            ep_rec = {
                "epoch": ep,
                "train_loss": round(loss_sum / max(1, n_steps), 5),
                "elapsed_sec": round(time.time() - ep_t0, 1),
                **gold_m,
            }
            history.append(ep_rec)
            print(
                f"[TEACHER Ep {ep:02d}/{epochs}] loss={ep_rec['train_loss']:.4f} | "
                f"GoldVal mIoU={gold_m['gold_val_miou']:.4f} (real={gold_m['gold_val_real_miou']:.4f}, "
                f"proc={gold_m['gold_val_proc_miou']:.4f}) BF1={gold_m['gold_val_bf1']:.4f} "
                f"rimRec={gold_m['gold_val_rim_recall']:.4f} neckF1={gold_m['gold_val_neck_f1']:.4f} "
                f"({ep_rec['elapsed_sec']}s)",
                flush=True,
            )
            if gold_m["gold_val_miou"] > best_gold_miou:
                best_gold_miou = gold_m["gold_val_miou"]
                torch.save(
                    {
                        "state_dict": teacher.state_dict(),
                        "teacher_size": t_size,
                        "epoch": ep,
                        "gold_val_metrics": gold_m,
                    },
                    ckpt_path,
                )

        summary = {
            "teacher_arch": "convnextv2_base_fpn_5ch_3head",
            "teacher_params": n_params,
            "teacher_size": t_size,
            "epochs": epochs,
            "effective_batch_size": micro_bs * grad_accum,
            "crisp_train_pages": len(stage0["crisp_train_page_names"]),
            "crisp_train_balloons": len(stage0["crisp_train_samples"]),
            "gold_val_pages": len(stage0["gold_real_page_names"]),
            "gold_val_balloons": len(stage0["gold_real_samples"]),
            "best_gold_val_miou": round(best_gold_miou, 5),
            "target_gold_val_miou": 0.972,
            "target_met": bool(best_gold_miou >= 0.972),
            "total_sec": round(time.time() - t_start, 1),
            "checkpoint": str(ckpt_path),
            "history": history,
        }
        metrics_path.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
        print(f"[OK] Saved Stage 1 Teacher checkpoint {ckpt_path} & metrics {metrics_path}", flush=True)
        del teacher, optimizer, scheduler, train_loader, gold_loader
        gc.collect()
        if device.type == "cuda":
            torch.cuda.empty_cache()
        return ckpt_path, summary

    # --------------------------------------------------------------------------
    # 6. Stage 2: 3-Gate Anti-Hallucination Relabeling & Indexed Zlib SSD Cache
    # --------------------------------------------------------------------------

    def sample_three_stratified_taps(
        g_coarse: np.ndarray,
        crop_txt: Optional[np.ndarray],
        rng: random.Random,
    ) -> List[Tuple[float, float]]:
        """
        Deterministically pick 3 stratified interior taps spanning the balloon:
          1. Deepest interior center (distance-transform peak)
          2. Farthest interior point from Tap-1
          3. Farthest interior point from Tap-2
        """
        h, w = g_coarse.shape
        s_ratio = float(min(h, w)) / 256.0
        er = cv2.erode(g_coarse, v3.get_ellipse_kernel(5, s_ratio))
        fg = er if int(er.sum()) >= 24 else g_coarse
        ys, xs = np.where(fg > 0)
        if len(xs) == 0:
            c = float(w) * 0.5
            return [(c, c), (c, c), (c, c)]

        dt = cv2.distanceTransform(fg.astype(np.uint8), cv2.DIST_L2, 5)
        peak_flat = int(np.argmax(dt))
        py0, px0 = divmod(peak_flat, w)
        t1 = (float(px0), float(py0))

        step = max(1, len(xs) // 256)
        pts_x = xs[::step].astype(np.float32)
        pts_y = ys[::step].astype(np.float32)
        d1 = (pts_x - t1[0]) ** 2 + (pts_y - t1[1]) ** 2
        i2 = int(np.argmax(d1))
        far1 = (float(pts_x[i2]), float(pts_y[i2]))
        d2 = (pts_x - far1[0]) ** 2 + (pts_y - far1[1]) ** 2
        i3 = int(np.argmax(d2))
        far2 = (float(pts_x[i3]), float(pts_y[i3]))

        # Pull Tap 2 & Tap 3 55% from center toward the two farthest axes (snapped into interior fg)
        # so stratified taps span the main cavity cleanly instead of getting trapped in 2px speech-tail tips!
        def _snap_fg(tx: float, ty: float) -> Tuple[float, float]:
            dd = (pts_x - tx) ** 2 + (pts_y - ty) ** 2
            ii = int(np.argmin(dd))
            return float(pts_x[ii]), float(pts_y[ii])

        t2 = _snap_fg(t1[0] + 0.55 * (far1[0] - t1[0]), t1[1] + 0.55 * (far1[1] - t1[1]))
        t3 = _snap_fg(t1[0] + 0.55 * (far2[0] - t1[0]), t1[1] + 0.55 * (far2[1] - t1[1]))

        # Optional snap onto interior text strokes within small radius
        if crop_txt is not None and crop_txt.any():
            tys, txs = np.where((crop_txt > 0) & (fg > 0))
            if len(txs) > 0:
                t_step = max(1, len(txs) // 128)
                txs_f = txs[::t_step].astype(np.float32)
                tys_f = tys[::t_step].astype(np.float32)
                snap_r2 = (16.0 * s_ratio) ** 2
                snapped: List[Tuple[float, float]] = []
                for tx, ty in (t1, t2, t3):
                    dd = (txs_f - tx) ** 2 + (tys_f - ty) ** 2
                    ii = int(np.argmin(dd))
                    if float(dd[ii]) <= snap_r2:
                        snapped.append((float(txs_f[ii]), float(tys_f[ii])))
                    else:
                        snapped.append((tx, ty))
                return snapped
        return [t1, t2, t3]

    def apply_three_gate_filter(
        probs_3taps: np.ndarray,
        g_coarse: np.ndarray,
        coarse_text_core: np.ndarray,
        crop_luma: np.ndarray,
        page_real_neck: np.ndarray,
        fallback_own_rim: Optional[np.ndarray] = None,
    ) -> Tuple[np.ndarray, Dict[str, Any]]:
        """
        3-Gate Anti-Hallucination Filter for Teacher soft labels:
          Input:
            - `probs_3taps`: float32 `[3, 3, H, W]` (3 taps x [sticker, own_rim, neck_wall])
            - `g_coarse`: uint8 `[H, W]` (0/1 coarse MS92 sticker)
            - `coarse_text_core`: uint8 `[H, W]` (0/1 interior text core inside coarse bubble)
            - `crop_luma`: uint8 `[H, W]` (BT.709 grayscale)
            - `page_real_neck`: uint8 `[H, W]` (0/1 page-level dilated adjacent balloon intersection)
          Returns:
            - `packed_u8`: uint8 `[4, H, W]` -> `[sticker_u8, rim_u8, neck_u8, weight_u8]`
            - `gate_info`: dict with exact Gate-A/B/C diagnostics.
        """
        if probs_3taps.ndim != 4 or probs_3taps.shape[0] != 3 or probs_3taps.shape[1] != 3:
            raise ValueError(f"Expected probs_3taps shape [3, 3, H, W], got {probs_3taps.shape}")
        h, w = int(probs_3taps.shape[2]), int(probs_3taps.shape[3])

        p_bar = np.mean(probs_3taps, axis=0).astype(np.float32)  # [3, H, W]
        m_bar = (p_bar[0] >= 0.5).astype(np.uint8)
        m_list = [(probs_3taps[i, 0] >= 0.5).astype(np.uint8) for i in range(3)]
        gc = (g_coarse > 0).astype(np.uint8)

        def _iou(a: np.ndarray, b: np.ndarray) -> float:
            inter = int((a & b).sum())
            union = int((a | b).sum())
            return float(inter) / float(max(1, union))

        iou_a = _iou(m_bar, gc)
        area_m = int(m_bar.sum())
        area_c = max(1, int(gc.sum()))
        area_ratio = float(area_m) / float(area_c)
        gate_a_pass = (iou_a >= GATE_A_MIN_IOU) and (GATE_A_MIN_AREA_RATIO <= area_ratio <= GATE_A_MAX_AREA_RATIO)

        pw_ious = (_iou(m_list[0], m_list[1]), _iou(m_list[0], m_list[2]), _iou(m_list[1], m_list[2]))
        min_pw_iou = min(pw_ious)
        gate_b_pass = min_pw_iou >= GATE_B_MIN_PAIRWISE_IOU

        spread = np.max(probs_3taps[:, 0], axis=0) - np.min(probs_3taps[:, 0], axis=0)
        disagree_mask = spread > GATE_B_SPREAD_THRESH
        disagree_px = int(disagree_mask.sum())

        k_band = np.ones((2 * GATE_A_IGNORE_BAND_RADIUS + 1, 2 * GATE_A_IGNORE_BAND_RADIUS + 1), dtype=np.uint8)

        if not gate_a_pass:
            # Gate-A fallback to G_coarse with ±3px boundary band marked ignore_mask (weight=0)
            sticker = gc.astype(np.float32)
            own_rim = (
                (fallback_own_rim > 0).astype(np.float32)
                if fallback_own_rim is not None
                else np.zeros((h, w), dtype=np.float32)
            )
            neck = (page_real_neck > 0).astype(np.float32)
            band = (cv2.dilate(gc, k_band) - cv2.erode(gc, k_band)).astype(np.uint8)
            weight_u8 = np.where(band > 0, np.uint8(0), np.uint8(255))
            ignore_px = int((band > 0).sum())
        else:
            sticker = np.clip(p_bar[0], 0.0, 1.0).copy()
            own_rim = np.clip(p_bar[1], 0.0, 1.0).copy()
            neck = np.maximum(np.clip(p_bar[2], 0.0, 1.0), (page_real_neck > 0).astype(np.float32))
            if gate_b_pass:
                weight_u8 = np.where(disagree_mask, np.uint8(GATE_B_SOFT_WEIGHT_U8), np.uint8(255))
            else:
                # Sample-level Gate-B soft attenuation + exact 51/255 weight on disagreeing pixels
                base_w = np.uint8(192) if min_pw_iou >= 0.88 else np.uint8(128)
                weight_u8 = np.where(disagree_mask, np.uint8(GATE_B_SOFT_WEIGHT_U8), base_w)
            ignore_px = 0

        # Gate-C (1): Fill / guard internal holes inside coarse text core (prevent kanji hole hallucination)
        bin_st = (sticker >= 0.5).astype(np.uint8)
        pad_inv = np.pad((1 - bin_st).astype(np.uint8), ((1, 1), (1, 1)), mode="constant", constant_values=1)
        _, ext_lbls = cv2.connectedComponents(pad_inv, connectivity=4)
        filled_st = (ext_lbls[1:-1, 1:-1] != int(ext_lbls[0, 0])).astype(np.uint8)
        enclosed_holes = (filled_st > 0) & (bin_st == 0)
        text_core_holes = ((coarse_text_core > 0) & (filled_st > 0) & (sticker < 0.90)) | (enclosed_holes & (gc > 0))
        holes_filled_px = int(text_core_holes.sum())
        if holes_filled_px > 0:
            sticker = np.where(text_core_holes, np.maximum(sticker, np.float32(0.95)), sticker)

        # Gate-C (2): Suppress probOwnRim > 0.6 pixels that have no dark ink gradient within ±2px of crop luma
        luma_i16 = crop_luma.astype(np.int16)
        gx = np.zeros_like(luma_i16)
        gy = np.zeros_like(luma_i16)
        gx[:, 1:] = np.abs(luma_i16[:, 1:] - luma_i16[:, :-1])
        gy[1:, :] = np.abs(luma_i16[1:, :] - luma_i16[:-1, :])
        dark_ink_grad = ((crop_luma < 170) & ((gx >= 20) | (gy >= 20))).astype(np.uint8)
        k_ink = np.ones((2 * GATE_C_INK_GRAD_RADIUS + 1, 2 * GATE_C_INK_GRAD_RADIUS + 1), dtype=np.uint8)
        near_ink_grad = cv2.dilate(dark_ink_grad, k_ink) > 0
        hallucinated_rim = (own_rim > GATE_C_RIM_PROB_THRESH) & (~near_ink_grad)
        rim_suppressed_px = int(hallucinated_rim.sum())
        if rim_suppressed_px > 0:
            own_rim = np.where(hallucinated_rim, np.float32(0.0), own_rim)

        packed = np.empty((4, h, w), dtype=np.uint8)
        packed[0] = np.clip(np.round(sticker * 255.0), 0, 255).astype(np.uint8)
        packed[1] = np.clip(np.round(own_rim * 255.0), 0, 255).astype(np.uint8)
        packed[2] = np.clip(np.round(neck * 255.0), 0, 255).astype(np.uint8)
        packed[3] = weight_u8

        return packed, {
            "gate_a_pass": bool(gate_a_pass),
            "gate_b_pass": bool(gate_b_pass),
            "iou_a": float(iou_a),
            "area_ratio": float(area_ratio),
            "min_pairwise_iou": float(min_pw_iou),
            "disagree_px": disagree_px,
            "ignore_px": ignore_px,
            "gate_c_holes_filled_px": holes_filled_px,
            "gate_c_rim_suppressed_px": rim_suppressed_px,
        }

    DISTILL_IDX_DTYPE = np.dtype(
        [
            ("offset", "<u8"),
            ("length", "<u4"),
            ("rx0", "<i4"),
            ("ry0", "<i4"),
            ("span", "<i4"),
            ("flags", "<u4"),  # bit0: gate_a_pass, bit1: gate_b_pass
        ]
    )

    class DistillCacheWriter:
        """Sequential writer for compressed uint8 `[4, S, S]` Teacher distillation cache (`zlib` level 1)."""

        def __init__(self, cache_dir: Path, size: int, count: int):
            self.cache_dir = Path(cache_dir)
            self.cache_dir.mkdir(parents=True, exist_ok=True)
            self.size = int(size)
            self.bin_path = self.cache_dir / "distill_cache.bin"
            self.idx_path = self.cache_dir / "distill_cache.idx.npy"
            self.idx = np.zeros(int(count), dtype=DISTILL_IDX_DTYPE)
            self._fh = open(self.bin_path, "wb")
            self._offset = 0

        def write_entry(
            self,
            slot: int,
            packed_4xSxS_u8: np.ndarray,
            rx0: int,
            ry0: int,
            span: int,
            flags: int,
        ) -> int:
            assert packed_4xSxS_u8.shape == (4, self.size, self.size) and packed_4xSxS_u8.dtype == np.uint8
            blob = zlib.compress(np.ascontiguousarray(packed_4xSxS_u8).tobytes(), level=1)
            return self.write_compressed(slot, blob, rx0, ry0, span, flags)

        def write_compressed(
            self,
            slot: int,
            blob: bytes,
            rx0: int,
            ry0: int,
            span: int,
            flags: int,
        ) -> int:
            self._fh.write(blob)
            nbytes = len(blob)
            self.idx[slot] = (self._offset, nbytes, int(rx0), int(ry0), int(span), int(flags))
            self._offset += nbytes
            return nbytes

        def close(self) -> int:
            self._fh.flush()
            self._fh.close()
            np.save(self.idx_path, self.idx)
            return self._offset

    class DistillCacheReader:
        """Fork-safe & thread-safe O(1) random `os.pread` reader (`< 0.5 ms` per sample)."""

        def __init__(self, cache_dir: Path, size: int):
            self.cache_dir = Path(cache_dir)
            self.size = int(size)
            self.bin_path = str(self.cache_dir / "distill_cache.bin")
            self.idx = np.load(self.cache_dir / "distill_cache.idx.npy", mmap_mode="r")
            self._fd: Optional[int] = None
            self._pid: int = -1

        def __len__(self) -> int:
            return int(len(self.idx))

        def _ensure_fd(self) -> int:
            pid = os.getpid()
            if self._fd is None or self._pid != pid:
                if self._fd is not None:
                    try:
                        os.close(self._fd)
                    except OSError:
                        pass
                self._fd = os.open(self.bin_path, os.O_RDONLY)
                self._pid = pid
            return self._fd

        def read_entry(self, slot: int) -> Tuple[np.ndarray, int, int, int, int]:
            rec = self.idx[int(slot)]
            fd = self._ensure_fd()
            raw = os.pread(fd, int(rec["length"]), int(rec["offset"]))
            arr = np.frombuffer(zlib.decompress(raw), dtype=np.uint8).reshape(4, self.size, self.size).copy()
            return arr, int(rec["rx0"]), int(rec["ry0"]), int(rec["span"]), int(rec["flags"])

        def close(self) -> None:
            if self._fd is not None:
                try:
                    os.close(self._fd)
                except OSError:
                    pass
                self._fd = None

        def __del__(self) -> None:
            self.close()

    class _RelabelPrepDataset(Dataset):
        """Parallel CPU worker dataset for Stage 2 Teacher relabeling (overlaps crop+ch4 with GPU BF16)."""

        def __init__(self, samples: List[dict], t_size: int, s_size: int):
            self.samples = samples
            self.t_size = int(t_size)
            self.s_size = int(s_size)
            self.grid_x_t, self.grid_y_t = v3.get_grid_xy(self.t_size)
            self._pages: Optional[_PageLRUCache] = None

        def __len__(self) -> int:
            return len(self.samples)

        def __getitem__(self, slot: int) -> Tuple[np.ndarray, Dict[str, Any]]:
            if self._pages is None:
                self._pages = _PageLRUCache(64)
            item = self.samples[slot]
            rng = random.Random(SEED * 11003 + slot)
            page_rgb = self._pages.read_rgb(item["image_path"])
            rgb_t, gt_t, rim_t, neck_t, txt_t, _bar_t, _enc_t, (rx0, ry0, span) = build_real_crop_v4(
                item, page_rgb, [], [], rng, out_size=self.t_size, is_train=False, zh_prob=0.0, fixed_scale=1.60
            )
            taps = sample_three_stratified_taps(gt_t, txt_t, rng)
            inps = np.stack(
                [build_v4_input_5ch(rgb_t, tx, ty, self.grid_x_t, self.grid_y_t, in_channels=5) for tx, ty in taps],
                axis=0,
            )  # [3, 5, T, T]

            if self.t_size != self.s_size:
                g_c = (cv2.resize(gt_t.astype(np.float32), (self.s_size, self.s_size), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
                rim_s = (cv2.resize(rim_t.astype(np.float32), (self.s_size, self.s_size), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
                neck_s = (cv2.resize(neck_t.astype(np.float32), (self.s_size, self.s_size), interpolation=cv2.INTER_LINEAR) >= 0.5).astype(np.uint8)
                txt_s = (cv2.resize(txt_t.astype(np.float32), (self.s_size, self.s_size), interpolation=cv2.INTER_LINEAR) >= 0.35).astype(np.uint8)
                rgb_s = cv2.resize(rgb_t, (self.s_size, self.s_size), interpolation=cv2.INTER_AREA)
            else:
                g_c, rim_s, neck_s, txt_s, rgb_s = gt_t, rim_t, neck_t, txt_t, rgb_t

            luma_s = (
                (
                    54 * rgb_s[:, :, 0].astype(np.int32)
                    + 183 * rgb_s[:, :, 1].astype(np.int32)
                    + 19 * rgb_s[:, :, 2].astype(np.int32)
                    + 128
                )
                >> 8
            ).astype(np.uint8)
            text_core = (txt_s & cv2.erode(g_c, v3.get_ellipse_kernel(5, float(self.s_size) / 256.0))).astype(np.uint8)
            meta = {
                "slot": slot,
                "rx0": rx0,
                "ry0": ry0,
                "span": span,
                "g_coarse": g_c,
                "fallback_rim": rim_s,
                "page_neck": neck_s,
                "text_core": text_core,
                "crop_luma": luma_s,
            }
            return inps, meta

    def _relabel_collate_v4(batch: List[Tuple[np.ndarray, Dict[str, Any]]]) -> Tuple[torch.Tensor, List[Dict[str, Any]]]:
        inps_cat = np.concatenate([b[0] for b in batch], axis=0)
        metas = [b[1] for b in batch]
        return torch.from_numpy(inps_cat), metas

    @torch.no_grad()
    def run_stage2_relabel_dataset(
        args: argparse.Namespace,
        train_samples: List[dict],
        teacher_ckpt: Path,
        device: torch.device,
    ) -> Tuple[Path, Dict[str, Any]]:
        """
        Stage 2: Parallel CPU prep + batched 512x512 Teacher BF16 inference with 3 stratified interior taps +
        threaded 3-Gate anti-hallucination filter over all training balloons, persisted to indexed zlib binary SSD cache.
        """
        work_dir = Path(args.work_dir)
        cache_dir = Path(args.distill_cache_dir) if args.distill_cache_dir else (Path(args.tmp_dir) / "distill_cache")
        meta_path = work_dir / "distill_meta.json"

        ckpt = _torch_load_trusted(teacher_ckpt, map_location="cpu")
        t_size = int(ckpt.get("teacher_size", args.teacher_size))
        s_size = int(args.input_size)
        teacher = ConvNeXtV2TeacherFPN(in_chans=5, out_chans=3, fpn_dim=256, pretrained=False).to(device)
        teacher.load_state_dict(ckpt["state_dict"])
        teacher.eval()

        total_n = len(train_samples) if int(args.max_relabel) <= 0 else min(len(train_samples), int(args.max_relabel))
        relabel_bs = int(args.relabel_batch_size)
        if device.type == "cuda":
            vram_gb = torch.cuda.get_device_properties(device).total_memory / (1024.0 ** 3)
            relabel_bs = max(relabel_bs, 48) if vram_gb >= 36.0 else min(relabel_bs, 36)
        bs_balloons = max(1, relabel_bs // 3)
        nw_r = int(args.num_workers)
        print(
            f"==> [STAGE 2] Relabeling {total_n:,} real training balloons via {t_size}x{t_size} Teacher "
            f"(bs_balloons={bs_balloons} [{bs_balloons * 3} imgs], workers={nw_r}, 3-Gate -> {s_size}x{s_size} zlib cache at {cache_dir})...",
            flush=True,
        )

        writer = DistillCacheWriter(cache_dir, size=s_size, count=total_n)
        use_bf16 = device.type == "cuda" and torch.cuda.is_bf16_supported()
        amp_dtype = torch.bfloat16 if use_bf16 else torch.float16

        prep_ds = _RelabelPrepDataset(train_samples[:total_n], t_size=t_size, s_size=s_size)
        loader_kw_r: Dict[str, Any] = {"prefetch_factor": 2} if nw_r > 0 else {}
        prep_loader = DataLoader(
            prep_ds,
            batch_size=bs_balloons,
            shuffle=False,
            num_workers=nw_r,
            pin_memory=(device.type == "cuda"),
            collate_fn=_relabel_collate_v4,
            worker_init_fn=_worker_init_v4 if nw_r > 0 else None,
            **loader_kw_r,
        )

        gate_a_pass_cnt = 0
        gate_b_pass_cnt = 0
        gate_c_holes_total = 0
        gate_c_rim_supp_total = 0
        disagree_px_total = 0
        ignore_px_total = 0
        done_cnt = 0
        next_log = 2000
        t0 = time.time()

        def _post_one(task: Tuple[np.ndarray, Dict[str, Any]]) -> Tuple[Dict[str, Any], bytes, int, Dict[str, Any]]:
            p3, info = task
            packed, ginfo = apply_three_gate_filter(
                probs_3taps=p3,
                g_coarse=info["g_coarse"],
                coarse_text_core=info["text_core"],
                crop_luma=info["crop_luma"],
                page_real_neck=info["page_neck"],
                fallback_own_rim=info["fallback_rim"],
            )
            flags = (1 if ginfo["gate_a_pass"] else 0) | (2 if ginfo["gate_b_pass"] else 0)
            blob = zlib.compress(np.ascontiguousarray(packed).tobytes(), level=1)
            return info, blob, flags, ginfo

        with ThreadPoolExecutor(max_workers=4) as pool:
            for batch_t, metas in prep_loader:
                batch_dev = batch_t.to(device, non_blocking=True)
                with torch.amp.autocast("cuda", dtype=amp_dtype, enabled=(device.type == "cuda")):
                    logits = teacher(batch_dev)
                probs = torch.sigmoid(logits.float())
                if t_size != s_size:
                    probs = F.interpolate(probs, size=(s_size, s_size), mode="bilinear", align_corners=False)
                probs_np = probs.cpu().numpy()  # [3*K, 3, S, S]

                tasks = [(probs_np[bi * 3 : (bi + 1) * 3], info) for bi, info in enumerate(metas)]
                for info, blob, flags, ginfo in pool.map(_post_one, tasks):
                    writer.write_compressed(info["slot"], blob, info["rx0"], info["ry0"], info["span"], flags)
                    gate_a_pass_cnt += int(ginfo["gate_a_pass"])
                    gate_b_pass_cnt += int(ginfo["gate_b_pass"])
                    gate_c_holes_total += int(ginfo["gate_c_holes_filled_px"])
                    gate_c_rim_supp_total += int(ginfo["gate_c_rim_suppressed_px"])
                    disagree_px_total += int(ginfo["disagree_px"])
                    ignore_px_total += int(ginfo["ignore_px"])
                    done_cnt += 1

                if done_cnt >= next_log or done_cnt == total_n:
                    dt = time.time() - t0
                    rate = done_cnt / max(1e-3, dt)
                    print(
                        f"    [RELABEL] {done_cnt:,}/{total_n:,} ({rate:.1f} balloons/s, {dt:.0f}s) | "
                        f"GateA={100.0 * gate_a_pass_cnt / max(1, done_cnt):.1f}% GateB={100.0 * gate_b_pass_cnt / max(1, done_cnt):.1f}%",
                        flush=True,
                    )
                    while next_log <= done_cnt:
                        next_log += 2000

        total_bytes = writer.close()
        del teacher, prep_loader, prep_ds
        gc.collect()
        if device.type == "cuda":
            torch.cuda.empty_cache()
        elapsed = time.time() - t0
        meta = {
            "total_balloons": total_n,
            "student_size": s_size,
            "teacher_size": t_size,
            "cache_dir": str(cache_dir),
            "cache_bin_bytes": total_bytes,
            "cache_bin_gb": round(total_bytes / (1024.0 ** 3), 3),
            "gate_a_pass_count": gate_a_pass_cnt,
            "gate_a_pass_rate": round(gate_a_pass_cnt / float(max(1, total_n)), 5),
            "gate_b_pass_count": gate_b_pass_cnt,
            "gate_b_pass_rate": round(gate_b_pass_cnt / float(max(1, total_n)), 5),
            "gate_c_holes_filled_px_total": gate_c_holes_total,
            "gate_c_rim_suppressed_px_total": gate_c_rim_supp_total,
            "gate_b_disagree_px_total": disagree_px_total,
            "gate_a_ignore_px_total": ignore_px_total,
            "elapsed_sec": round(elapsed, 1),
            "balloons_per_sec": round(total_n / max(1e-3, elapsed), 2),
        }
        work_dir.mkdir(parents=True, exist_ok=True)
        meta_path.write_text(json.dumps(meta, indent=2) + "\n", encoding="utf-8")
        print(f"[OK] Stage 2 Relabeling complete: {json.dumps(meta)}", flush=True)
        return cache_dir, meta

    # --------------------------------------------------------------------------
    # 7. Stage 3: Student Dataset, Soft+Hard Distillation Loss, QAT & Training
    # --------------------------------------------------------------------------

    class StudentDistillDatasetV4(Dataset):
        """
        Student training dataset combining:
          - Teacher-relabeled 92k real balloons from fast O(1) SSD cache (crop jitter / flip / ZH / dual-tap)
          - Crisp MS92 real pages
          - Procedural extreme / touching-pair / 45-deg AA / black-bg uniflash / open-comb samples
          - 18% hard negatives (incl. 28% OOD geometric emblems).
        """

        def __init__(
            self,
            train_samples: List[dict],
            crisp_samples: List[dict],
            train_pages: List[dict],
            cache_dir: Optional[Path],
            sc_fonts: List[Path],
            tc_fonts: List[Path],
            out_size: int = DEFAULT_V4_INPUT_SIZE,
            in_channels: int = DEFAULT_V4_IN_CHANNELS,
            samples_per_epoch: int = DEFAULT_STUDENT_SAMPLES_PER_EPOCH,
            neg_ratio: float = 0.18,
            ood_of_neg_ratio: float = 0.28,
            procedural_of_pos_ratio: float = 0.24,
            crisp_of_pos_ratio: float = 0.10,
            dual_tap_ratio: float = 0.55,
            zh_ratio: float = 0.40,
        ):
            self.train_samples = train_samples
            self.crisp_samples = crisp_samples
            self.train_pages = train_pages
            self.cache_dir = cache_dir
            self.sc_fonts = sc_fonts
            self.tc_fonts = tc_fonts
            self.out_size = int(out_size)
            self.in_channels = int(in_channels)
            self.samples_per_epoch = int(samples_per_epoch)
            self.neg_ratio = float(neg_ratio)
            self.ood_of_neg_ratio = float(ood_of_neg_ratio)
            self.procedural_of_pos_ratio = float(procedural_of_pos_ratio)
            self.crisp_of_pos_ratio = float(crisp_of_pos_ratio)
            self.dual_tap_ratio = float(dual_tap_ratio)
            self.zh_ratio = float(zh_ratio)
            self.grid_x, self.grid_y = v3.get_grid_xy(self.out_size)
            self._pages = _PageLRUCache(128)
            self._reader: Optional[DistillCacheReader] = None

        def _get_reader(self) -> Optional[DistillCacheReader]:
            if self.cache_dir is None or not (self.cache_dir / "distill_cache.idx.npy").is_file():
                return None
            if self._reader is None:
                self._reader = DistillCacheReader(self.cache_dir, self.out_size)
            return self._reader

        def __len__(self) -> int:
            return self.samples_per_epoch

        def _load_distilled_real(self, slot: int, rng: random.Random) -> Tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
            """Returns (crop_rgb, soft_targets_3ch, weight_1ch, inter_bar_1ch, tap_text_mask)."""
            reader = self._get_reader()
            assert reader is not None
            packed, rx0, ry0, span, _flags = reader.read_entry(slot)
            item = self.train_samples[slot]
            page_rgb = self._pages.read_rgb(item["image_path"])
            h_img, w_img = page_rgb.shape[:2]

            crop_raw = np.full((span, span, 3), 255, dtype=np.uint8)
            sx0, sy0 = max(0, rx0), max(0, ry0)
            sx1, sy1 = min(w_img, rx0 + span), min(h_img, ry0 + span)
            if sx1 > sx0 and sy1 > sy0:
                crop_raw[sy0 - ry0 : sy1 - ry0, sx0 - rx0 : sx1 - rx0] = page_rgb[sy0:sy1, sx0:sx1]

            S = self.out_size
            crop_rgb = cv2.resize(crop_raw, (S, S), interpolation=cv2.INTER_AREA)
            soft3 = packed[0:3].astype(np.float32) * np.float32(1.0 / 255.0)
            weight_m = packed[3].astype(np.float32) * np.float32(1.0 / 255.0)

            # Random crop scale/shift jitter via affine warp preserving alignment across RGB + 4 soft channels
            if rng.random() < 0.70:
                sc = rng.uniform(0.84, 1.22)
                tx_j = rng.uniform(-0.10, 0.10) * S
                ty_j = rng.uniform(-0.10, 0.10) * S
                cx, cy = S * 0.5, S * 0.5
                M = np.array([[sc, 0.0, (1.0 - sc) * cx + tx_j], [0.0, sc, (1.0 - sc) * cy + ty_j]], dtype=np.float32)
                crop_rgb = cv2.warpAffine(crop_rgb, M, (S, S), flags=cv2.INTER_LINEAR, borderMode=cv2.BORDER_CONSTANT, borderValue=(255, 255, 255))
                for ch in range(3):
                    soft3[ch] = cv2.warpAffine(soft3[ch], M, (S, S), flags=cv2.INTER_LINEAR, borderMode=cv2.BORDER_CONSTANT, borderValue=0.0)
                weight_m = cv2.warpAffine(weight_m, M, (S, S), flags=cv2.INTER_NEAREST, borderMode=cv2.BORDER_CONSTANT, borderValue=0.0)

            if rng.random() < 0.35:
                crop_rgb = np.fliplr(crop_rgb).copy()
                soft3 = soft3[:, :, ::-1].copy()
                weight_m = np.fliplr(weight_m).copy()

            tap_txt = np.zeros((S, S), dtype=np.uint8)
            st_bin = (soft3[0] >= 0.75).astype(np.uint8)
            if (self.sc_fonts or self.tc_fonts) and rng.random() < self.zh_ratio and int(st_bin.sum()) >= 200:
                crop_rgb, tap_txt = v3.render_chinese_scanlation_in_crop(
                    crop_rgb, st_bin, tap_txt, self.sc_fonts, self.tc_fonts, rng
                )

            if rng.random() < 0.35:
                tint = np.array([rng.randint(215, 255), rng.randint(210, 255), rng.randint(195, 250)], dtype=np.float32)
                crop_rgb = np.clip(crop_rgb.astype(np.float32) * (tint / 255.0), 0, 255).astype(np.uint8)
            if rng.random() < 0.35:
                q = rng.randint(42, 78)
                ok, enc = cv2.imencode(".jpg", cv2.cvtColor(crop_rgb, cv2.COLOR_RGB2BGR), [int(cv2.IMWRITE_JPEG_QUALITY), q])
                if ok:
                    dec = cv2.imdecode(enc, cv2.IMREAD_COLOR)
                    if dec is not None:
                        crop_rgb = cv2.cvtColor(dec, cv2.COLOR_BGR2RGB)

            inter_bar = ((soft3[2] >= 0.45) & (soft3[0] < 0.5)).astype(np.float32)
            return crop_rgb, soft3, weight_m, inter_bar, tap_txt

        def __getitem__(self, idx: int) -> Tuple[torch.Tensor, ...]:
            rng = random
            S = self.out_size

            # 18% hard negatives (incl. 28% OOD geometric emblems)
            if rng.random() < self.neg_ratio:
                if (not self.train_pages) or rng.random() < self.ood_of_neg_ratio:
                    rgb, tx, ty = v3.synthesize_ood_emblem_negative(rng, S, apply_domain_aug=True)
                else:
                    page = self.train_pages[rng.randint(0, len(self.train_pages) - 1)]
                    page_rgb = self._pages.read_rgb(page["image_path"])
                    h_img, w_img = page_rgb.shape[:2]
                    pts = page["char_pts"] if (len(page["char_pts"]) > 0 and rng.random() < 0.72) else page["bg_pts"]
                    pick = rng.randint(0, len(pts) - 1)
                    px, py = int(pts[pick, 0]), int(pts[pick, 1])
                    min_side = float(min(w_img, h_img))
                    span = max(64, round_half_up(rng.uniform(min_side / 6.0, min_side * 0.55)))
                    rx0 = round_half_up(px - span * 0.5 + rng.uniform(-0.22, 0.22) * span)
                    ry0 = round_half_up(py - span * 0.5 + rng.uniform(-0.22, 0.22) * span)
                    crop = np.full((span, span, 3), 255, dtype=np.uint8)
                    sx0, sy0, sx1, sy1 = max(0, rx0), max(0, ry0), min(w_img, rx0 + span), min(h_img, ry0 + span)
                    if sx1 > sx0 and sy1 > sy0:
                        crop[sy0 - ry0 : sy1 - ry0, sx0 - rx0 : sx1 - rx0] = page_rgb[sy0:sy1, sx0:sx1]
                    rgb = cv2.resize(crop, (S, S), interpolation=cv2.INTER_AREA)
                    tx = float(np.clip((px - rx0) * (S / float(span)), 8.0, S - 9.0))
                    ty = float(np.clip((py - ry0) * (S / float(span)), 8.0, S - 9.0))
                inp = build_v4_input_5ch(rgb, tx, ty, self.grid_x, self.grid_y, in_channels=self.in_channels)
                soft3 = np.zeros((3, S, S), dtype=np.float32)
                w1 = np.ones((1, S, S), dtype=np.float32)
                bar1 = np.zeros((1, S, S), dtype=np.float32)
                return (
                    torch.from_numpy(inp),
                    torch.from_numpy(inp),
                    torch.tensor(0.0, dtype=torch.float32),
                    torch.from_numpy(soft3),
                    torch.from_numpy(w1),
                    torch.from_numpy(bar1),
                    torch.tensor(1.0, dtype=torch.float32),
                    torch.tensor(0.0, dtype=torch.float32),  # is_distilled=0
                )

            r_pos = rng.random()
            reader = self._get_reader()
            is_distilled = 0.0
            if r_pos < self.procedural_of_pos_ratio or (reader is None and not self.train_samples):
                rgb, gt, own_rim, neck_wall, tap_txt, bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                    self.sc_fonts, self.tc_fonts, rng, out_size=S
                )
                soft3 = np.stack([gt, own_rim, neck_wall], axis=0).astype(np.float32)
                w1 = np.ones((1, S, S), dtype=np.float32)
                bar1 = bar[None, :, :].astype(np.float32)
            elif self.crisp_samples and r_pos < (self.procedural_of_pos_ratio + self.crisp_of_pos_ratio):
                item = self.crisp_samples[rng.randint(0, len(self.crisp_samples) - 1)]
                page_rgb = self._pages.read_rgb(item["image_path"])
                rgb, gt, own_rim, neck_wall, tap_txt, bar, _enc, _ = build_real_crop_v4(
                    item, page_rgb, self.sc_fonts, self.tc_fonts, rng, S, is_train=True, zh_prob=self.zh_ratio
                )
                soft3 = np.stack([gt, own_rim, neck_wall], axis=0).astype(np.float32)
                w1 = np.ones((1, S, S), dtype=np.float32)
                bar1 = bar[None, :, :].astype(np.float32)
            elif reader is not None and len(reader) > 0:
                slot = rng.randint(0, len(reader) - 1)
                rgb, soft3, w_m, inter_b, tap_txt = self._load_distilled_real(slot, rng)
                w1 = w_m[None, :, :]
                bar1 = inter_b[None, :, :]
                is_distilled = 1.0
            else:
                item = self.train_samples[rng.randint(0, len(self.train_samples) - 1)]
                page_rgb = self._pages.read_rgb(item["image_path"])
                rgb, gt, own_rim, neck_wall, tap_txt, bar, _enc, _ = build_real_crop_v4(
                    item, page_rgb, self.sc_fonts, self.tc_fonts, rng, S, is_train=True, zh_prob=self.zh_ratio
                )
                soft3 = np.stack([gt, own_rim, neck_wall], axis=0).astype(np.float32)
                w1 = np.ones((1, S, S), dtype=np.float32)
                bar1 = bar[None, :, :].astype(np.float32)

            st_bin = (soft3[0] >= 0.5).astype(np.uint8)
            has_pair = False
            if self.dual_tap_ratio > 0.0 and rng.random() < self.dual_tap_ratio and int(st_bin.sum()) >= 32:
                (tx, ty), (tx2, ty2) = v3.sample_two_extreme_taps(st_bin, tap_txt, rng, S)
                has_pair = True
            else:
                er = cv2.erode(st_bin, v3.get_ellipse_kernel(5, float(S) / 256.0))
                fg = er if er.any() else st_bin
                ys, xs = np.where((tap_txt > 0) & (fg > 0))
                if len(xs) == 0:
                    ys, xs = np.where(fg > 0)
                if len(xs) > 0:
                    p = rng.randint(0, len(xs) - 1)
                    tx, ty = float(xs[p]), float(ys[p])
                else:
                    tx, ty = S * 0.5, S * 0.5
                tx2, ty2 = tx, ty

            inp_a = build_v4_input_5ch(rgb, tx, ty, self.grid_x, self.grid_y, in_channels=self.in_channels)
            inp_b = (
                build_v4_input_5ch(rgb, tx2, ty2, self.grid_x, self.grid_y, in_channels=self.in_channels)
                if has_pair
                else inp_a
            )
            return (
                torch.from_numpy(inp_a),
                torch.from_numpy(inp_b),
                torch.tensor(1.0 if has_pair else 0.0, dtype=torch.float32),
                torch.from_numpy(soft3),
                torch.from_numpy(w1),
                torch.from_numpy(bar1),
                torch.tensor(0.0, dtype=torch.float32),
                torch.tensor(is_distilled, dtype=torch.float32),
            )

    def bubble_v4_distill_loss_per_sample(
        logits: torch.Tensor,
        aux_bd_logits: torch.Tensor,
        soft_targets: torch.Tensor,
        weight_mask: torch.Tensor,
        inter_barrier: torch.Tensor,
        is_neg: torch.Tensor,
        temperature: float = 2.0,
    ) -> Tuple[torch.Tensor, torch.Tensor, torch.Tensor]:
        """
        Student v4 per-sample loss:
          0.45 * Hard(Dice + Focal on Sticker/OwnRim/NeckWall respecting ignore_mask)
          + 0.35 * GateWeighted_KL(Student/T, Teacher/T, T=2.0)
          + 0.20 * Boundary_Weighted_BCE (+ aux boundary supervision)
        Returns: (per_sample_loss [B], per_sample_neg_peak [B], probs [B, 3, S, S]).
        """
        logits_f = logits.float()
        soft_f = soft_targets.float().clamp(0.0, 1.0)
        w_valid = weight_mask.float().clamp(0.0, 1.0)  # [B, 1, S, S]; 0 on Gate-A ignore band, 0.2 on Gate-B disagree
        w_norm = w_valid.sum(dim=(1, 2, 3)).clamp_min(1.0)
        pos_mask = (1.0 - is_neg).float()
        neg_4d = is_neg.view(-1, 1, 1, 1).float()
        probs = torch.sigmoid(logits_f)

        t_hard = (soft_f >= 0.5).float()
        t_st = t_hard[:, 0:1]
        t_rim = t_hard[:, 1:2]
        t_neck = t_hard[:, 2:3]

        # 1. Hard(Dice + Focal on Sticker / OwnRim / NeckWall respecting ignore_mask)
        def _masked_focal(lgt: torch.Tensor, tgt: torch.Tensor, extra_w: torch.Tensor) -> torch.Tensor:
            bce = F.binary_cross_entropy_with_logits(lgt, tgt, reduction="none")
            p = torch.sigmoid(lgt)
            pt = p * tgt + (1.0 - p) * (1.0 - tgt)
            fl = ((1.0 - pt).clamp(0.0, 1.0) ** 2.0) * bce
            return (fl * extra_w * w_valid).sum(dim=(1, 2, 3)) / w_norm

        def _masked_dice(prob_ch: torch.Tensor, tgt_ch: torch.Tensor) -> torch.Tensor:
            pw = prob_ch * w_valid
            tw = tgt_ch * w_valid
            inter = (pw * tw).sum(dim=(1, 2, 3))
            denom = pw.sum(dim=(1, 2, 3)) + tw.sum(dim=(1, 2, 3)) + 1.0
            return 1.0 - (2.0 * inter + 1.0) / denom

        focal_st = _masked_focal(logits_f[:, 0:1], t_st, 1.0 + 4.0 * inter_barrier.float() + 0.8 * neg_4d)
        dice_st = _masked_dice(probs[:, 0:1], t_st)
        hard_loss = 0.5 * focal_st + 0.5 * pos_mask * dice_st

        if logits_f.shape[1] >= 2:
            focal_rim = _masked_focal(logits_f[:, 1:2], t_rim, 1.0 + 2.0 * t_rim + 3.0 * neg_4d)
            has_rim = ((t_rim * w_valid).sum(dim=(1, 2, 3)) > 0.5).float() * pos_mask
            dice_rim = _masked_dice(probs[:, 1:2], t_rim)
            hard_loss = hard_loss + 0.45 * (0.5 * focal_rim + 0.5 * has_rim * dice_rim)

        if logits_f.shape[1] >= 3:
            # Penalize false neck walls inside the bubble interior (`t_st * (1 - t_neck)`) so Stage-3 never splits intact bubbles!
            focal_neck = _masked_focal(
                logits_f[:, 2:3], t_neck, 1.0 + 2.5 * t_neck + 2.0 * t_st * (1.0 - t_neck) + 2.0 * neg_4d
            )
            has_neck = ((t_neck * w_valid).sum(dim=(1, 2, 3)) > 0.5).float() * pos_mask
            dice_neck = _masked_dice(probs[:, 2:3], t_neck)
            hard_loss = hard_loss + 0.45 * (0.5 * focal_neck + 0.5 * has_neck * dice_neck)

        # 2. GateWeighted_KL(Student/T, Teacher/T, T=2.0) (stable Bernoulli KL scaled by T^2)
        T = float(temperature)
        p_t_safe = soft_f[:, : logits_f.shape[1]].clamp(1e-4, 1.0 - 1e-4)
        z_t = torch.log(p_t_safe / (1.0 - p_t_safe))
        q_t = torch.sigmoid(z_t / T)
        ce_t = F.binary_cross_entropy_with_logits(logits_f / T, q_t, reduction="none")
        ent_t = -(q_t * torch.log(q_t.clamp_min(1e-6)) + (1.0 - q_t) * torch.log((1.0 - q_t).clamp_min(1e-6)))
        kl_map = (ce_t - ent_t).clamp_min(0.0) * (T * T)
        ch_weights = torch.tensor([1.0, 0.45, 0.45][: logits_f.shape[1]], device=logits_f.device, dtype=torch.float32).view(1, -1, 1, 1)
        kl_per = (kl_map * ch_weights * w_valid).sum(dim=(1, 2, 3)) / (w_norm * ch_weights.sum())

        # 3. Boundary_Weighted_BCE + auxiliary boundary head
        with torch.no_grad():
            dil = F.max_pool2d(t_st, 3, 1, 1)
            ero = -F.max_pool2d(-t_st, 3, 1, 1)
            bd3 = (dil - ero).clamp(0.0, 1.0)
            bw = (1.0 + 3.0 * bd3 + 8.0 * inter_barrier.float() + 3.0 * t_neck + 0.8 * neg_4d) * w_valid

        bd_bce = (F.binary_cross_entropy_with_logits(logits_f[:, 0:1], t_st, reduction="none") * bw).sum(dim=(1, 2, 3)) / w_norm
        aux_bce = (
            F.binary_cross_entropy_with_logits(aux_bd_logits.float(), bd3, reduction="none") * (1.0 + 9.0 * bd3) * w_valid
        ).sum(dim=(1, 2, 3)) / w_norm
        aux_p = torch.sigmoid(aux_bd_logits.float())
        aux_dice = _masked_dice(aux_p, bd3)
        boundary_loss = bd_bce + 0.15 * aux_bce + 0.15 * pos_mask * aux_dice

        total_per = 0.45 * hard_loss + 0.35 * kl_per + 0.20 * boundary_loss

        # Negative peak OOD penalty across all heads
        flat_st = probs[:, 0].flatten(1)
        neg_peak = 0.6 * (flat_st.amax(dim=1) ** 2) + 0.4 * (flat_st.topk(32, dim=1).values.mean(dim=1) ** 2)
        if probs.shape[1] >= 2:
            neg_peak = neg_peak + 0.20 * (probs[:, 1].flatten(1).amax(dim=1) ** 2)
        if probs.shape[1] >= 3:
            neg_peak = neg_peak + 0.20 * (probs[:, 2].flatten(1).amax(dim=1) ** 2)

        return total_per, neg_peak, probs

    def bubble_v4_dual_view_distill_loss(
        logits_a: torch.Tensor,
        aux_a: torch.Tensor,
        logits_b_pair: Optional[torch.Tensor],
        aux_b_pair: Optional[torch.Tensor],
        pair_idx: torch.Tensor,
        soft_targets: torch.Tensor,
        weight_mask: torch.Tensor,
        inter_barrier: torch.Tensor,
        is_neg: torch.Tensor,
        neg_peak_weight: float = 0.085,
        temperature: float = 2.0,
    ) -> torch.Tensor:
        """Full v4 Student loss: 0.45*Hard + 0.35*KL + 0.20*BoundaryBCE + DualTap_Consistency + NegPeak_OOD_Penalty."""
        main_a, neg_a, probs_a = bubble_v4_distill_loss_per_sample(
            logits_a, aux_a, soft_targets, weight_mask, inter_barrier, is_neg, temperature=temperature
        )
        combined = main_a.clone()

        if logits_b_pair is not None and aux_b_pair is not None and pair_idx.numel() > 0:
            main_b, _neg_b, probs_b = bubble_v4_distill_loss_per_sample(
                logits_b_pair,
                aux_b_pair,
                soft_targets[pair_idx],
                weight_mask[pair_idx],
                inter_barrier[pair_idx],
                is_neg[pair_idx],
                temperature=temperature,
            )
            pa = probs_a[pair_idx, 0:1]
            pb = probs_b[:, 0:1]
            inter_ab = (pa * pb).sum(dim=(1, 2, 3))
            cons_dice = 1.0 - (2.0 * inter_ab + 1.0) / (pa.sum(dim=(1, 2, 3)) + pb.sum(dim=(1, 2, 3)) + 1.0)
            cons_l1 = (pa - pb).abs().mean(dim=(1, 2, 3))
            pair_loss = 0.5 * (main_a[pair_idx] + main_b) + 0.25 * cons_dice + 0.10 * cons_l1
            if probs_a.shape[1] >= 2:
                pra, prb = probs_a[pair_idx, 1:2], probs_b[:, 1:2]
                pair_loss = pair_loss + 0.10 * (
                    1.0 - (2.0 * (pra * prb).sum(dim=(1, 2, 3)) + 1.0) / (pra.sum(dim=(1, 2, 3)) + prb.sum(dim=(1, 2, 3)) + 1.0)
                )
            if probs_a.shape[1] >= 3:
                pna, pnb = probs_a[pair_idx, 2:3], probs_b[:, 2:3]
                pair_loss = pair_loss + 0.08 * (
                    1.0 - (2.0 * (pna * pnb).sum(dim=(1, 2, 3)) + 1.0) / (pna.sum(dim=(1, 2, 3)) + pnb.sum(dim=(1, 2, 3)) + 1.0)
                )
            combined[pair_idx] = pair_loss

        neg_cnt = is_neg.sum().float()
        neg_pen = (is_neg.float() * neg_a).sum() / neg_cnt.clamp_min(1.0) if neg_cnt > 0 else neg_a.mean() * 0.0
        return combined.mean() + float(neg_peak_weight) * neg_pen

    # --------------------------------------------------------------------------
    # 8. Stage-3 `probNeckWall` Semantic Barrier Cut + 5-ch Val Datasets & Arena
    # --------------------------------------------------------------------------

    def apply_stage3_neck_wall_cut(
        prob_sticker: np.ndarray,
        prob_neck: Optional[np.ndarray],
        tx: float,
        ty: float,
        sticker_thr: float = 0.50,
        neck_thr: float = 0.45,
    ) -> Tuple[np.ndarray, np.ndarray]:
        """
        Stage-3 semantic barrier cut using `probNeckWall` (ch2):
          - Cuts connected foreground along predicted `probNeckWall >= neck_thr` (1px dilated)
          - Retains strictly the 4-connected component containing the tap seed (within seed_r = 22*sRatio)
          - Re-absorbs only the tapped bubble's own 1px border (NEVER crosses into severed neighbor!)
          - Leaves open-white conjoined multi-lobe bubbles (where probNeckWall ~ 0) completely intact!
        Returns: (cut_binary_u8, cut_prob_f32).
        """
        h, w = prob_sticker.shape
        fg = (prob_sticker >= sticker_thr).astype(np.uint8)
        if not fg.any():
            return fg, prob_sticker.astype(np.float32)

        if prob_neck is None:
            return fg, prob_sticker.astype(np.float32)

        wall = (prob_neck >= neck_thr).astype(np.uint8)
        if not wall.any():
            return fg, prob_sticker.astype(np.float32)

        k3 = np.ones((3, 3), dtype=np.uint8)
        wall_dil = cv2.dilate(wall, k3)
        s_ratio = float(min(h, w)) / 256.0
        seed_r = round_half_up(22.0 * s_ratio)
        itx = max(0, min(w - 1, round_half_up(tx)))
        ity = max(0, min(h - 1, round_half_up(ty)))
        # Match C++17 Stage-3 barrier protection: never erase pixels within r <= 3px of tap!
        py0, py1 = max(0, ity - 3), min(h, ity + 4)
        px0, px1 = max(0, itx - 3), min(w, itx + 4)
        for yy_p in range(py0, py1):
            dy_p = yy_p - ity
            for xx_p in range(px0, px1):
                dx_p = xx_p - itx
                if dx_p * dx_p + dy_p * dy_p <= 9:
                    wall_dil[yy_p, xx_p] = 0
        fg_cut = (fg & (1 - wall_dil)).astype(np.uint8)
        if not fg_cut.any():
            return fg, prob_sticker.astype(np.float32)

        y0, y1 = max(0, ity - seed_r), min(h, ity + seed_r + 1)
        x0, x1 = max(0, itx - seed_r), min(w, itx + seed_r + 1)
        sub = fg_cut[y0:y1, x0:x1]
        sy, sx = np.where(sub > 0)
        if len(sx) == 0:
            return fg, prob_sticker.astype(np.float32)
        dy = (sy + y0) - ity
        dx = (sx + x0) - itx
        best_i = int(np.argmin(dx * dx + dy * dy))
        seed_x = int(sx[best_i] + x0)
        seed_y = int(sy[best_i] + y0)

        _, labels = cv2.connectedComponents(fg_cut, connectivity=4)
        seed_lbl = int(labels[seed_y, seed_x])
        if seed_lbl <= 0:
            return fg, prob_sticker.astype(np.float32)

        seed_comp = (labels == seed_lbl).astype(np.uint8)
        other_comps = ((fg_cut > 0) & (seed_comp == 0)).astype(np.uint8)
        # Re-absorb 1px outer rim belonging strictly to seed_comp and disjoint from other_comps
        own_rim_reclaim = (cv2.dilate(seed_comp, k3) & fg & (1 - cv2.dilate(other_comps, k3))).astype(np.uint8)
        final_bin = (seed_comp | own_rim_reclaim).astype(np.uint8)
        final_prob = np.where(final_bin > 0, prob_sticker, np.minimum(prob_sticker, np.float32(0.05))).astype(np.float32)
        return final_bin, final_prob

    class FiveChWrapperDataset(Dataset):
        """Wraps any v3 4-ch validation dataset to emit exact 5-ch `[R,G,B,ch3,ch4]` inputs."""

        def __init__(self, base_ds: Dataset, in_channels: int = 5):
            self.base_ds = base_ds
            self.in_channels = int(in_channels)

        def __len__(self) -> int:
            return len(self.base_ds)

        @staticmethod
        def _upgrade_4ch(inp4_t: torch.Tensor, tap_xy: Optional[Tuple[float, float]] = None) -> torch.Tensor:
            inp4 = inp4_t.numpy()
            S = int(inp4.shape[-1])
            rgb = np.clip(np.round(inp4[0:3].transpose(1, 2, 0) * 255.0), 0, 255).astype(np.uint8)
            if tap_xy is not None:
                tx, ty = tap_xy
                return torch.from_numpy(build_v4_input_5ch(rgb, tx, ty, in_channels=5))
            flat = int(np.argmax(inp4[3]))
            ty_i, tx_i = divmod(flat, S)
            tx, ty = float(tx_i), float(ty_i)
            r_i = rgb[:, :, 0].astype(np.int32)
            g_i = rgb[:, :, 1].astype(np.int32)
            b_i = rgb[:, :, 2].astype(np.int32)
            c_mag = np.maximum(np.abs(r_i - b_i), np.abs(2 * g_i - r_i - b_i))
            if int(np.percentile(c_mag, 95)) >= 28:
                return torch.from_numpy(build_v4_input_5ch(rgb, tx, ty, in_channels=5))
            inp5 = np.empty((5, S, S), dtype=np.float32)
            inp5[0:4] = inp4
            inp5[4] = compute_corner_safe_geodesic_ch4(rgb, tx, ty)
            return torch.from_numpy(inp5)

        def __getitem__(self, idx: int) -> Any:
            item = self.base_ds[idx]
            if self.in_channels == 4:
                return item
            if isinstance(self.base_ds, v3.TapConsistencyValDataset):
                inp_a, inp_b, tgt = item
                return self._upgrade_4ch(inp_a), self._upgrade_4ch(inp_b), tgt
            if isinstance(self.base_ds, v3.MangaBubbleV2Dataset) and len(item) >= 7:
                tap_t = item[-1]
                tx, ty = float(tap_t[0].item()), float(tap_t[1].item())
                return (self._upgrade_4ch(item[0], (tx, ty)), *item[1:])
            return (self._upgrade_4ch(item[0]), *item[1:])

    @torch.no_grad()
    def evaluate_touch45_v4(
        model: nn.Module,
        loader: DataLoader,
        device: torch.device,
        use_neck_cut: bool = True,
    ) -> float:
        """Evaluate 45-deg 1-2px AA touching pair leak (px) with optional Stage-3 `probNeckWall` semantic cut."""
        model.eval()
        leaks: List[float] = []
        for inp, _gt, other_inner in loader:
            inp_dev = inp.to(device, non_blocking=True)
            with torch.amp.autocast("cuda", enabled=(device.type == "cuda")):
                logits = model(inp_dev)
            probs = torch.sigmoid(logits.float()).cpu().numpy()
            oth_np = other_inner.numpy()
            tap_maps = inp[:, 3].numpy()
            S = int(inp.shape[-1])
            for bi in range(probs.shape[0]):
                p_st = probs[bi, 0]
                if use_neck_cut and probs.shape[1] >= 3:
                    flat = int(np.argmax(tap_maps[bi]))
                    ty_i, tx_i = divmod(flat, S)
                    pred, _ = apply_stage3_neck_wall_cut(p_st, probs[bi, 2], float(tx_i), float(ty_i))
                else:
                    pred = (p_st >= 0.5).astype(np.uint8)
                leaks.append(float((pred & (oth_np[bi, 0] > 0.5)).sum()))
        return float(np.mean(leaks)) if leaks else 0.0

    def _build_val_suite_for_size(
        val_samples: List[dict],
        val_pages: List[dict],
        gold_real_samples: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        size: int,
        in_channels: int,
        batch_size: int,
        num_workers: int,
    ) -> Dict[str, Any]:
        """Build full deterministic validation suite (Gold Val + Coarse Val + 4 race benchmarks + OOD)."""
        gold_ds = GoldValDatasetV4(gold_real_samples, sc_fonts, tc_fonts, out_size=size, in_channels=in_channels)
        coarse_base = v3.MangaBubbleV2Dataset(
            val_samples, val_pages, sc_fonts, tc_fonts, is_train=False, neg_ratio=0.0, return_tap_xy=True, out_size=size
        )
        ood_base = v3.MangaBubbleV2Dataset(
            val_samples, val_pages, sc_fonts, tc_fonts, is_train=False, only_ood_neg=True, return_tap_xy=True, out_size=size
        )
        tap_base = v3.TapConsistencyValDataset(val_samples, sc_fonts, tc_fonts, out_size=size)
        exp_base = v3.ExplosionRimValDataset(sc_fonts, tc_fonts, out_size=size)
        blk_base = v3.BlackBgUniflashValDataset(sc_fonts, tc_fonts, out_size=size)
        t45_base = v3.Touch45DegLeakValDataset(sc_fonts, tc_fonts, out_size=size)

        def _wrap(ds: Dataset) -> Dataset:
            return FiveChWrapperDataset(ds, in_channels=in_channels) if in_channels == 5 else ds

        nw = max(0, min(6, int(num_workers)))
        wfn = _worker_init_v4 if nw > 0 else None
        pin = bool(torch.cuda.is_available())
        val_bs = max(int(batch_size), 64 if pin else int(batch_size))
        return {
            "gold": DataLoader(gold_ds, batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "coarse": DataLoader(_wrap(coarse_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "ood": DataLoader(_wrap(ood_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "tap": DataLoader(_wrap(tap_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "exp": DataLoader(_wrap(exp_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "blk": DataLoader(_wrap(blk_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
            "t45": DataLoader(_wrap(t45_base), batch_size=val_bs, shuffle=False, num_workers=nw, pin_memory=pin, worker_init_fn=wfn),
        }

    def evaluate_full_v4_suite(
        model: nn.Module,
        loaders: Dict[str, Any],
        device: torch.device,
        use_neck_cut: bool = True,
    ) -> Dict[str, Any]:
        gold_m = evaluate_gold_val_v4(model, loaders["gold"], device, use_neck_cut=use_neck_cut)
        coarse_iou, coarse_bf1, coarse_empty = v3.evaluate_pos_loader(model, loaders["coarse"], device)
        exp_rim, hair_leak, exp_st_rim = v3.evaluate_explosion_rim_loader(model, loaders["exp"], device)
        blk_uni = v3.evaluate_black_bg_uniflash_loader(model, loaders["blk"], device)
        leak45_raw = evaluate_touch45_v4(model, loaders["t45"], device, use_neck_cut=False)
        leak45_cut = evaluate_touch45_v4(model, loaders["t45"], device, use_neck_cut=use_neck_cut)
        tap_pair, tap_gt = v3.evaluate_tap_consistency_loader(model, loaders["tap"], device)
        ood_peak, ood_fp50, ood_s3 = v3.evaluate_neg_ood_loader(model, loaders["ood"], device)

        sel_score = compute_v4_selection_score(
            gold_val_miou=gold_m["gold_val_miou"],
            coarse_val_miou=coarse_iou,
            val_explosion_rim_recall=exp_rim,
            val_black_bg_uniflash_iou=blk_uni,
            val_45deg_touching_1to2px_leak=leak45_cut,
            val_explosion_touching_hair_leak=hair_leak,
            val_tap_consistency_iou=tap_pair,
            val_neg_ood_stage3_fp_rate=ood_s3,
        )
        return {
            **gold_m,
            "coarse_val_miou": round(coarse_iou, 5),
            "coarse_val_bf1": round(coarse_bf1, 5),
            "coarse_val_empty_rate": round(coarse_empty, 5),
            "val_explosion_rim_recall": round(exp_rim, 5),
            "val_explosion_sticker_rim_recall": round(exp_st_rim, 5),
            "val_explosion_touching_hair_leak": round(hair_leak, 5),
            "val_black_bg_uniflash_iou": round(blk_uni, 5),
            "val_45deg_touching_1to2px_leak_raw": round(leak45_raw, 3),
            "val_45deg_touching_1to2px_leak": round(leak45_cut, 3),
            "val_tap_consistency_iou": round(tap_pair, 5),
            "val_tap_gt_iou": round(tap_gt, 5),
            "val_neg_ood_mean_max_prob": round(ood_peak, 5),
            "val_neg_ood_fp50": round(ood_fp50, 5),
            "val_neg_ood_stage3_fp_rate": round(ood_s3, 5),
            "selection_score": round(sel_score, 5),
        }

    def run_stage3_train_student(
        args: argparse.Namespace,
        spec: Arch4Spec,
        stage0: Dict[str, Any],
        train_samples: List[dict],
        val_samples: List[dict],
        train_pages: List[dict],
        val_pages: List[dict],
        cache_dir: Optional[Path],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        device: torch.device,
    ) -> Tuple[Path, Path, Path, Dict[str, Any]]:
        """
        Stage 3: 36-epoch Soft+Hard Distillation + 4-epoch FakeQuant QAT + BN recalibration +
        W8A32 `.mabm` v4 & golden JSON export.
        """
        work_dir = Path(args.work_dir)
        work_dir.mkdir(parents=True, exist_ok=True)
        ckpt_path = work_dir / "best_ema_v4.pt"
        mabm_path = work_dir / MABM_V4_FILENAME
        golden_path = work_dir / "manga-bubble-mask-golden.json"

        model = BubbleMicroUNetV4(spec).to(device)
        if device.type == "cuda":
            model = model.to(memory_format=torch.channels_last)
        ema_model = copy.deepcopy(model).to(device)
        for p in ema_model.parameters():
            p.requires_grad_(False)

        bs = int(args.batch_size)
        if bs <= 0:
            if device.type == "cuda":
                vram_gb = torch.cuda.get_device_properties(device).total_memory / (1024.0 ** 3)
                bs = 44 if vram_gb >= 36.0 else (24 if vram_gb >= 20.0 else 12)
            else:
                bs = 8

        train_ds = StudentDistillDatasetV4(
            train_samples=train_samples,
            crisp_samples=stage0["crisp_train_samples"],
            train_pages=train_pages,
            cache_dir=cache_dir,
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            out_size=spec.input_size,
            in_channels=spec.in_channels,
            samples_per_epoch=int(args.samples_per_epoch),
        )
        nw_s = int(args.num_workers)
        loader_kw_s: Dict[str, Any] = {"prefetch_factor": 4, "persistent_workers": True} if nw_s > 0 else {}
        train_loader = DataLoader(
            train_ds,
            batch_size=bs,
            shuffle=True,
            num_workers=nw_s,
            pin_memory=(device.type == "cuda"),
            drop_last=True,
            worker_init_fn=_worker_init_v4 if nw_s > 0 else None,
            **loader_kw_s,
        )
        val_loaders = _build_val_suite_for_size(
            val_samples=val_samples,
            val_pages=val_pages,
            gold_real_samples=stage0["gold_real_samples"],
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            size=spec.input_size,
            in_channels=spec.in_channels,
            batch_size=bs,
            num_workers=int(args.num_workers),
        )

        epochs = int(args.epochs)
        qat_epochs = max(0, min(epochs, int(args.qat_epochs)))
        qat_start_ep = epochs - qat_epochs + 1 if qat_epochs > 0 else epochs + 99

        optimizer = torch.optim.AdamW(model.parameters(), lr=float(args.lr), weight_decay=1e-4)
        total_steps = max(1, len(train_loader) * epochs)
        warmup_steps = max(1, len(train_loader) * 2)

        def lr_lambda(step: int) -> float:
            if step < warmup_steps:
                return float(step + 1) / float(warmup_steps)
            prog = float(step - warmup_steps) / float(max(1, total_steps - warmup_steps))
            return 0.02 + 0.98 * 0.5 * (1.0 + math.cos(math.pi * min(1.0, prog)))

        scheduler = torch.optim.lr_scheduler.LambdaLR(optimizer, lr_lambda)
        use_bf16 = device.type == "cuda" and torch.cuda.is_bf16_supported()
        amp_dtype = torch.bfloat16 if use_bf16 else torch.float16
        scaler = torch.amp.GradScaler("cuda", enabled=(device.type == "cuda" and not use_bf16))

        best_score = -1e9
        best_metrics: Dict[str, Any] = {}
        best_qat_score = -1e9
        best_qat_metrics: Dict[str, Any] = {}
        qat_ckpt_path = work_dir / "best_ema_v4_qat.pt"
        history: List[Dict[str, Any]] = []
        global_step = 0
        t_start = time.time()

        print(
            f"==> [STAGE 3] Training Student BubbleMicroUNetV4 (S={spec.input_size}, ch={spec.channels}, "
            f"dAttn={spec.d_attn}/h={spec.num_heads}, bs={bs}, epochs={epochs}, QAT Ep{qat_start_ep}..{epochs})...",
            flush=True,
        )

        for ep in range(1, epochs + 1):
            if ep == qat_start_ep and spec.quant_mode == 1:
                print(f"==> [QAT] Enabling per-output-channel symmetric INT8 STE FakeQuant at Epoch {ep}/{epochs}!", flush=True)
                model.enable_qat(True)
                ema_model.enable_qat(True)

            model.train()
            ep_t0 = time.time()
            loss_sum = 0.0
            n_steps = 0

            for batch in train_loader:
                inp_a, inp_b, has_pair, soft3, w1, bar1, is_neg, _is_dist = batch
                if device.type == "cuda":
                    inp_a = inp_a.to(device, memory_format=torch.channels_last, non_blocking=True)
                else:
                    inp_a = inp_a.to(device, non_blocking=True)
                soft3 = soft3.to(device, non_blocking=True)
                w1 = w1.to(device, non_blocking=True)
                bar1 = bar1.to(device, non_blocking=True)
                is_neg = is_neg.to(device, non_blocking=True)
                pair_idx = torch.nonzero(has_pair > 0.5, as_tuple=False).squeeze(1).to(device)

                optimizer.zero_grad(set_to_none=True)
                with torch.amp.autocast("cuda", dtype=amp_dtype, enabled=(device.type == "cuda")):
                    logits_a, aux_a = model(inp_a, return_aux=True)
                    if pair_idx.numel() > 0:
                        if device.type == "cuda":
                            inp_b_sel = inp_b[pair_idx.cpu()].to(device, memory_format=torch.channels_last, non_blocking=True)
                        else:
                            inp_b_sel = inp_b[pair_idx.cpu()].to(device, non_blocking=True)
                        logits_b, aux_b = model(inp_b_sel, return_aux=True)
                    else:
                        logits_b, aux_b = None, None
                    loss = bubble_v4_dual_view_distill_loss(
                        logits_a, aux_a, logits_b, aux_b, pair_idx, soft3, w1, bar1, is_neg
                    )

                if scaler.is_enabled():
                    scaler.scale(loss).backward()
                    scaler.unscale_(optimizer)
                    torch.nn.utils.clip_grad_norm_(model.parameters(), 2.5)
                    scaler.step(optimizer)
                    scaler.update()
                else:
                    loss.backward()
                    torch.nn.utils.clip_grad_norm_(model.parameters(), 2.5)
                    optimizer.step()
                scheduler.step()

                global_step += 1
                ema_decay = min(0.996, (1.0 + global_step) / (10.0 + global_step))
                with torch.no_grad():
                    for p_ema, p_m in zip(ema_model.parameters(), model.parameters()):
                        p_ema.data.mul_(ema_decay).add_(p_m.data, alpha=1.0 - ema_decay)
                    for b_ema, b_m in zip(ema_model.buffers(), model.buffers()):
                        if b_ema.dtype.is_floating_point:
                            b_ema.data.mul_(ema_decay).add_(b_m.data, alpha=1.0 - ema_decay)
                        else:
                            b_ema.data.copy_(b_m.data)

                loss_sum += float(loss.item())
                n_steps += 1
                if n_steps == 1 or n_steps % 100 == 0:
                    dt_s = max(1e-3, time.time() - ep_t0)
                    print(
                        f"    [STUDENT Ep {ep:02d}/{epochs} step {n_steps}/{len(train_loader)}] "
                        f"loss={loss_sum / max(1, n_steps):.4f} ({n_steps * bs / dt_s:.1f} img/s, {dt_s:.1f}s)",
                        flush=True,
                    )

            # Evaluate EMA model every epoch (or full suite at key epochs + every QAT epoch)
            eval_full = (ep >= qat_start_ep) or (ep % 4 == 0) or (ep == 1) or (ep == epochs)
            if eval_full:
                ep_m = evaluate_full_v4_suite(ema_model, val_loaders, device, use_neck_cut=True)
            else:
                gold_m = evaluate_gold_val_v4(ema_model, val_loaders["gold"], device, use_neck_cut=True)
                ep_m = {**gold_m, "selection_score": -1e8}

            ep_rec = {
                "epoch": ep,
                "qat_active": bool(model.qat_enabled),
                "train_loss": round(loss_sum / max(1, n_steps), 5),
                "lr": round(float(optimizer.param_groups[0]["lr"]), 7),
                "elapsed_sec": round(time.time() - ep_t0, 1),
                **ep_m,
            }
            history.append(ep_rec)

            if eval_full:
                print(
                    f"[STUDENT Ep {ep:02d}/{epochs} qat={int(model.qat_enabled)}] loss={ep_rec['train_loss']:.4f} | "
                    f"Gold={ep_m['gold_val_miou']:.4f} (real={ep_m['gold_val_real_miou']:.4f}, proc={ep_m['gold_val_proc_miou']:.4f}) "
                    f"Coarse={ep_m['coarse_val_miou']:.4f} "
                    f"expRim={ep_m['val_explosion_rim_recall']:.4f} blkUni={ep_m['val_black_bg_uniflash_iou']:.4f} "
                    f"leak45={ep_m['val_45deg_touching_1to2px_leak']:.2f}px hair={ep_m['val_explosion_touching_hair_leak']:.4f} "
                    f"oodS3={ep_m['val_neg_ood_stage3_fp_rate']:.4f} score={ep_m['selection_score']:.4f} ({ep_rec['elapsed_sec']}s)",
                    flush=True,
                )
                ckpt_payload = {
                    "state_dict": ema_model.state_dict(),
                    "spec": spec.to_header_dict(),
                    "input_size": spec.input_size,
                    "epoch": ep,
                    "qat_active": bool(ema_model.qat_enabled),
                    "metrics": dict(ep_rec),
                }
                if ep_m["selection_score"] > best_score:
                    best_score = ep_m["selection_score"]
                    best_metrics = dict(ep_rec)
                    torch.save(ckpt_payload, ckpt_path)
                if model.qat_enabled and ep_m["selection_score"] > best_qat_score:
                    best_qat_score = ep_m["selection_score"]
                    best_qat_metrics = dict(ep_rec)
                    torch.save(ckpt_payload, qat_ckpt_path)
            else:
                print(
                    f"[STUDENT Ep {ep:02d}/{epochs}] loss={ep_rec['train_loss']:.4f} | "
                    f"Gold={ep_m['gold_val_miou']:.4f} (real={ep_m['gold_val_real_miou']:.4f}, proc={ep_m['gold_val_proc_miou']:.4f}) ({ep_rec['elapsed_sec']}s)",
                    flush=True,
                )

        # Reload best QAT EMA checkpoint when W8A32 QAT ran (never silently revert to pre-QAT weights!),
        # then recalibrate BN stats WITH QAT active so running_mean/var match exact INT8 folded weights.
        chosen_ckpt_path = qat_ckpt_path if (spec.quant_mode == 1 and qat_epochs > 0 and qat_ckpt_path.is_file()) else ckpt_path
        if chosen_ckpt_path == qat_ckpt_path and best_qat_metrics:
            best_score = best_qat_score
            best_metrics = dict(best_qat_metrics)
        if chosen_ckpt_path.is_file():
            best_ckpt = _torch_load_trusted(chosen_ckpt_path, map_location=device)
            ema_model.load_state_dict(best_ckpt["state_dict"])
            print(
                f"==> [EXPORT] Selected checkpoint {chosen_ckpt_path.name} (ep={best_ckpt.get('epoch')}, "
                f"qat={best_ckpt.get('qat_active')}, score={best_score:.4f})",
                flush=True,
            )

        ema_model.enable_qat(spec.quant_mode == 1 and qat_epochs > 0)
        ema_model = ema_model.to(memory_format=torch.contiguous_format)
        v3.recalibrate_bn_stats(ema_model, train_loader, device, max_batches=40)
        bn_recalibrated = True
        torch.save(
            {
                "state_dict": ema_model.state_dict(),
                "spec": spec.to_header_dict(),
                "input_size": spec.input_size,
                "bn_recalibrated": bn_recalibrated,
                "qat_active": bool(ema_model.qat_enabled),
                "metrics": best_metrics,
            },
            ckpt_path,
        )

        export_info = export_mabm_v4_and_golden(ema_model, mabm_path, golden_path, assert_max_drift=0.015)
        del model, ema_model, optimizer, scheduler, train_loader, val_loaders
        gc.collect()
        if device.type == "cuda":
            torch.cuda.empty_cache()
        student_summary = {
            "spec": spec.to_header_dict(),
            "input_size": spec.input_size,
            "epochs": epochs,
            "qat_epochs": qat_epochs,
            "bn_recalibrated": bn_recalibrated,
            "best_selection_score": round(best_score, 5),
            "best_epoch_metrics": best_metrics,
            "export": export_info,
            "total_sec": round(time.time() - t_start, 1),
            "history": history,
        }
        return ckpt_path, mabm_path, golden_path, student_summary

    # --------------------------------------------------------------------------
    # 9. Stage 4: Apples-to-Apples v4 vs v4.4.3 Arena & 36-Row Comparison Gallery
    # --------------------------------------------------------------------------

    def generate_36row_gallery_v4_vs_v443(
        v4_mabm: Path,
        v443_mabm: Optional[Path],
        stage0: Dict[str, Any],
        val_samples: List[dict],
        val_pages: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        out_png: Path,
        device: torch.device,
    ) -> Dict[str, Any]:
        """
        36-row x 6-column side-by-side inspection gallery using ACTUAL disk-reloaded weights:
          Columns: Input+Tap | v4.4.3 Cutout (or Classic Flood) | v4 Cutout | ch4 Geodesic | ch1 ownRim | ch2 neckWall
          36 Rows: 8 Gold Real + 4 Hard JP + 6 ZH Scan + 4 Touch45 + 4 Explode24 + 4 BlackBg + 2 OpenComb + 2 Conjoined + 2 Neg/OOD.
        """
        v4_mod = LoadedMabmV4Module(v4_mabm).to(device).eval()
        S = v4_mod.spec.input_size
        in_ch = v4_mod.spec.in_channels
        v443_mod = LoadedMabmV3Module(v443_mabm).to(device).eval() if (v443_mabm and v443_mabm.is_file()) else None

        gold_ds = GoldValDatasetV4(stage0["gold_real_samples"], sc_fonts, tc_fonts, out_size=S, in_channels=in_ch)
        val_zh_ds = v3.MangaBubbleV2Dataset(val_samples, val_pages, sc_fonts, tc_fonts, is_train=False, force_zh_prob=1.0, neg_ratio=0.0, out_size=S)
        val_hard_ds = v3.MangaBubbleV2Dataset(val_samples, val_pages, sc_fonts, tc_fonts, is_train=False, force_hard_prob=0.95, neg_ratio=0.0, out_size=S)
        val_neg_ds = v3.MangaBubbleV2Dataset(val_samples, val_pages, sc_fonts, tc_fonts, is_train=False, only_neg=True, out_size=S)

        rows: List[Tuple[str, np.ndarray, np.ndarray, float, float, bool]] = []
        # 8 Gold Real MS92 rows
        n_gold_real = len(stage0["gold_real_samples"])
        for i in range(8):
            if n_gold_real > 0:
                tag, rgb, gt, _rim, _nk, _oth, tx, ty = gold_ds.get_raw_sample((i * 19) % n_gold_real)
                rows.append((f"GoldReal-{i+1:02d}", rgb, gt, tx, ty, False))
            else:
                rgb, gt, _rim, _nk, _txt, _bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                    sc_fonts, tc_fonts, random.Random(GOLD_VAL_SEED + i), out_size=S
                )
                rows.append((f"GoldFallback-{i+1:02d}", rgb, gt, tx, ty, False))
        # 4 Hard Real JP
        for i in range(4):
            rgb, gt, _rim, _bar, tx, ty, is_neg = val_hard_ds.get_sample_components(i * 41 + 11)
            rows.append((f"JP-Hard-{i+1:02d}", rgb, gt, tx, ty, is_neg))
        # 6 ZH Scanlation
        for i in range(6):
            rgb, gt, _rim, _bar, tx, ty, is_neg = val_zh_ds.get_sample_components(i * 29 + 5)
            rows.append((f"ZH-Scan-{i+1:02d}", rgb, gt, tx, ty, is_neg))
        # 4 Touch45 AA pairs
        g_rng = random.Random(GOLD_VAL_SEED + 4500)
        for i in range(4):
            rgb, gt, _rim, _nk, _oth, tx, ty = synthesize_45deg_touching_pair_v4(
                sc_fonts, tc_fonts, g_rng, out_size=S, line_thickness=(1 if i % 2 == 0 else 2)
            )
            rows.append((f"V4-Touch45-{i+1:02d}", rgb, gt, tx, ty, False))
        # 4 Explosion 24-spike
        for i in range(4):
            rgb, gt, _rim, _nk, _txt, _bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                sc_fonts, tc_fonts, g_rng, out_size=S, force_family="explosion_24spike"
            )
            rows.append((f"V4-Explode24-{i+1:02d}", rgb, gt, tx, ty, False))
        # 4 Black-Bg Uniflash
        for i in range(4):
            rgb, gt, _rim, _nk, _txt, _bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                sc_fonts, tc_fonts, g_rng, out_size=S, force_family="black_bg_uniflash"
            )
            rows.append((f"V4-BlackBg-{i+1:02d}", rgb, gt, tx, ty, False))
        # 2 Open-Comb Stylistic Gaps
        for i in range(2):
            rgb, gt, _rim, _nk, _txt, _bar, _oth, tx, ty = synthesize_v4_pixel_exact_sample(
                sc_fonts, tc_fonts, g_rng, out_size=S, force_family="open_comb_gap"
            )
            rows.append((f"V4-OpenComb-{i+1:02d}", rgb, gt, tx, ty, False))
        # 2 Conjoined TapA / TapB
        conj_rgb, conj_gt, _cr, conj_txt, _cb = v3.synthesize_procedural_extreme_sample(
            sc_fonts, tc_fonts, g_rng, S, force_style="conjoined_chain", force_bg="halftone"
        )
        (cta, cya), (ctb, cyb) = v3.sample_two_extreme_taps(conj_gt, conj_txt, g_rng, S)
        rows.append(("V4-Conj-TapA", conj_rgb, conj_gt, cta, cya, False))
        rows.append(("V4-Conj-TapB", conj_rgb, conj_gt, ctb, cyb, False))
        # 2 Neg / OOD
        rgb_neg, gt_neg, _rn, _bn, tx_n, ty_n, _ = val_neg_ds.get_sample_components(7)
        rows.append(("NEG-Char-01", rgb_neg, gt_neg, tx_n, ty_n, True))
        rgb_ood, tx_o, ty_o = v3.synthesize_ood_emblem_negative(g_rng, S, force_family="typhoon_smiley")
        rows.append(("NEG-OOD-01", rgb_ood, np.zeros((S, S), dtype=np.uint8), tx_o, ty_o, True))
        assert len(rows) == 36, f"Expected 36 gallery rows, got {len(rows)}"

        tile_sz = 200
        pad = 6
        header_h = 34
        cols = 6
        grid_w = cols * tile_sz + (cols + 1) * pad
        grid_h = header_h + len(rows) * (tile_sz + 24 + pad) + pad
        canvas = np.full((grid_h, grid_w, 3), 248, dtype=np.uint8)
        col_titles = [
            "1. Input + Tap",
            "2. v4.4.3 Cutout" if v443_mod is not None else "2. Classic Flood",
            "3. v4 Cutout (W8A32+Cut)",
            "4. ch4 Geodesic",
            "5. ch1 ownRim",
            "6. ch2 neckWall",
        ]
        for ci, title in enumerate(col_titles):
            cv2.putText(canvas, title, (pad + ci * (tile_sz + pad) + 4, 23), cv2.FONT_HERSHEY_SIMPLEX, 0.44, (25, 25, 30), 1, cv2.LINE_AA)

        v4_ious: List[float] = []
        v443_ious: List[float] = []
        gx_v4, gy_v4 = v3.get_grid_xy(S)

        with torch.no_grad():
            for r_idx, (tag, rgb, gt, tx, ty, is_neg) in enumerate(rows):
                inp5 = build_v4_input_5ch(rgb, tx, ty, gx_v4, gy_v4, in_channels=in_ch)
                lgt4 = v4_mod(torch.from_numpy(inp5[None]).to(device))
                p4 = torch.sigmoid(lgt4.float())[0].cpu().numpy()
                p4_st = p4[0]
                p4_rim = p4[1] if p4.shape[0] >= 2 else p4_st
                p4_neck = p4[2] if p4.shape[0] >= 3 else np.zeros_like(p4_st)
                _cut_bin, p4_cut = apply_stage3_neck_wall_cut(p4_st, p4_neck, tx, ty)
                guide = (0.2126 * rgb[:, :, 0] + 0.7152 * rgb[:, :, 1] + 0.0722 * rgb[:, :, 2]).astype(np.float32) / 255.0
                v4_alpha = v3.fast_guided_filter_ref(guide, p4_cut, r=4, eps=1e-3)

                if v443_mod is not None:
                    s3 = v443_mod.spec.input_size
                    rgb3 = cv2.resize(rgb, (s3, s3), interpolation=cv2.INTER_AREA) if s3 != S else rgb
                    sc3 = float(s3) / float(S)
                    gx3, gy3 = v3.get_grid_xy(s3)
                    inp3 = np.empty((4, s3, s3), dtype=np.float32)
                    inp3[0:3] = rgb3.transpose(2, 0, 1).astype(np.float32) * np.float32(1.0 / 255.0)
                    inp3[3] = v3.compute_hybrid_cavity_tap_map(rgb3, tx * sc3, ty * sc3, gx3, gy3)
                    p3_st = torch.sigmoid(v443_mod(torch.from_numpy(inp3[None]).to(device)).float())[0, 0].cpu().numpy()
                    if s3 != S:
                        p3_st = cv2.resize(p3_st, (S, S), interpolation=cv2.INTER_LINEAR)
                    v443_alpha = v3.fast_guided_filter_ref(guide, p3_st, r=4, eps=1e-3)
                else:
                    v443_alpha = v3.classic_flood_baseline(rgb, tx, ty) * 255

                c1 = rgb.copy()
                cv2.drawMarker(c1, (round_half_up(tx), round_half_up(ty)), (235, 30, 30), cv2.MARKER_CROSS, 18, 2, cv2.LINE_AA)
                c2 = v3.composite_on_checker(rgb, v443_alpha)
                c3 = v3.composite_on_checker(rgb, v4_alpha)
                ch4_map = inp5[4] if in_ch >= 5 else inp5[3]
                c4 = cv2.cvtColor(cv2.applyColorMap(np.clip(ch4_map * 255.0, 0, 255).astype(np.uint8), cv2.COLORMAP_TURBO), cv2.COLOR_BGR2RGB)
                c5 = cv2.cvtColor(cv2.applyColorMap(np.clip(p4_rim * 255.0, 0, 255).astype(np.uint8), cv2.COLORMAP_TURBO), cv2.COLOR_BGR2RGB)
                c6 = cv2.cvtColor(cv2.applyColorMap(np.clip(p4_neck * 255.0, 0, 255).astype(np.uint8), cv2.COLORMAP_TURBO), cv2.COLOR_BGR2RGB)

                if is_neg:
                    pk4 = float(p4_st.max())
                    lbl = f"{tag} | NEG v4 max_prob={pk4:.4f} (px={(v4_alpha >= 128).sum()})"
                    lcol = (20, 120, 40) if pk4 < 0.25 else (195, 30, 30)
                else:
                    b4 = (v4_alpha >= 128).astype(np.uint8)
                    b3 = (v443_alpha >= 128).astype(np.uint8)
                    i4 = float((b4 & gt).sum()) / float(max(1, (b4 | gt).sum()))
                    i3 = float((b3 & gt).sum()) / float(max(1, (b3 | gt).sum()))
                    v4_ious.append(i4)
                    v443_ious.append(i3)
                    lbl = f"{tag} | base={i3:.3f} -> v4={i4:.3f} (delta={i4 - i3:+.3f}) | neck_max={float(p4_neck.max()):.2f}"
                    lcol = (20, 20, 24)

                y_top = header_h + r_idx * (tile_sz + 24 + pad)
                cv2.putText(canvas, lbl, (pad + 2, y_top + 16), cv2.FONT_HERSHEY_SIMPLEX, 0.44, lcol, 1, cv2.LINE_AA)
                for ci, tile in enumerate((c1, c2, c3, c4, c5, c6)):
                    xl = pad + ci * (tile_sz + pad)
                    canvas[y_top + 22 : y_top + 22 + tile_sz, xl : xl + tile_sz] = cv2.resize(tile, (tile_sz, tile_sz), interpolation=cv2.INTER_AREA)
                    cv2.rectangle(canvas, (xl, y_top + 22), (xl + tile_sz - 1, y_top + 22 + tile_sz - 1), (180, 182, 190), 1)

        out_png.parent.mkdir(parents=True, exist_ok=True)
        cv2.imwrite(str(out_png), cv2.cvtColor(canvas, cv2.COLOR_RGB2BGR))
        print(f"[OK] Saved 36-row v4 vs v4.4.3 gallery {out_png} ({out_png.stat().st_size:,} B)", flush=True)
        return {
            "gallery_rows": len(rows),
            "gallery_cols": cols,
            "gallery_v4_miou": round(float(np.mean(v4_ious)) if v4_ious else 0.0, 4),
            "gallery_baseline_miou": round(float(np.mean(v443_ious)) if v443_ious else 0.0, 4),
            "compared_with_v443_mabm": bool(v443_mod is not None),
        }

    def run_stage4_arena_eval(
        args: argparse.Namespace,
        stage0: Dict[str, Any],
        val_samples: List[dict],
        val_pages: List[dict],
        sc_fonts: List[Path],
        tc_fonts: List[Path],
        v4_mabm: Path,
        device: torch.device,
        teacher_summary: Optional[Dict[str, Any]] = None,
        distill_meta: Optional[Dict[str, Any]] = None,
        student_summary: Optional[Dict[str, Any]] = None,
    ) -> Dict[str, Any]:
        """Stage 4: Apples-to-apples W8A32 v4 vs v4.4.3 Track-B Arena + 36-row Gallery."""
        work_dir = Path(args.work_dir)
        arena_path = work_dir / "v4_arena_metrics.json"
        summary_path = work_dir / "pipeline_summary.json"
        gallery_path = work_dir / "val_cutout_gallery_v4_vs_v443.png"

        v4_mod = LoadedMabmV4Module(v4_mabm).to(device).eval()
        eval_bs = 32 if device.type == "cuda" else 8
        v4_loaders = _build_val_suite_for_size(
            val_samples=val_samples,
            val_pages=val_pages,
            gold_real_samples=stage0["gold_real_samples"],
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            size=v4_mod.spec.input_size,
            in_channels=v4_mod.spec.in_channels,
            batch_size=eval_bs,
            num_workers=int(args.num_workers),
        )
        print("==> [STAGE 4] Running apples-to-apples v4 (disk-reloaded W8A32) Arena evaluation...", flush=True)
        v4_metrics = evaluate_full_v4_suite(v4_mod, v4_loaders, device, use_neck_cut=True)

        v443_path = Path(args.v443_mabm) if args.v443_mabm else None
        v443_metrics: Optional[Dict[str, Any]] = None
        deltas: Optional[Dict[str, float]] = None
        if v443_path is not None and v443_path.is_file():
            print(f"==> [STAGE 4] Evaluating v4.4.3 Track-B baseline ({v443_path}) on EXACT same benchmarks...", flush=True)
            v443_mod = LoadedMabmV3Module(v443_path).to(device).eval()
            v3_loaders = _build_val_suite_for_size(
                val_samples=val_samples,
                val_pages=val_pages,
                gold_real_samples=stage0["gold_real_samples"],
                sc_fonts=sc_fonts,
                tc_fonts=tc_fonts,
                size=v443_mod.spec.input_size,
                in_channels=4,
                batch_size=eval_bs,
                num_workers=int(args.num_workers),
            )
            v443_metrics = evaluate_full_v4_suite(v443_mod, v3_loaders, device, use_neck_cut=False)
            deltas = {}
            for k in (
                "gold_val_miou",
                "coarse_val_miou",
                "val_45deg_touching_1to2px_leak",
                "val_black_bg_uniflash_iou",
                "val_explosion_rim_recall",
                "val_explosion_touching_hair_leak",
                "val_neg_ood_stage3_fp_rate",
                "val_tap_consistency_iou",
            ):
                if k in v4_metrics and k in v443_metrics:
                    deltas[k] = round(float(v4_metrics[k]) - float(v443_metrics[k]), 5)

        gallery_stats = generate_36row_gallery_v4_vs_v443(
            v4_mabm=v4_mabm,
            v443_mabm=v443_path,
            stage0=stage0,
            val_samples=val_samples,
            val_pages=val_pages,
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            out_png=gallery_path,
            device=device,
        )

        arena = {
            "v4_mabm": str(v4_mabm.name),
            "v4_bytes": int(v4_mabm.stat().st_size),
            "v4_crc32": f"{v4_mod.crc:08x}",
            "v4_spec": v4_mod.spec.to_header_dict(),
            "v4_metrics": v4_metrics,
            "v443_mabm": str(v443_path.name) if (v443_path and v443_path.is_file()) else None,
            "v443_metrics": v443_metrics,
            "v4_minus_v443_deltas": deltas,
            "gallery_stats": gallery_stats,
        }
        arena_path.write_text(json.dumps(arena, indent=2) + "\n", encoding="utf-8")

        pipeline_summary = {
            "version": MABM_VERSION,
            "arch": MABM_ARCH4_ID,
            "mabm_file": v4_mabm.name,
            "mabm_bytes": int(v4_mabm.stat().st_size),
            "crc32Hex": f"{v4_mod.crc:08x}",
            "stage0": {
                "gold_val_seed": stage0["seed"],
                "gold_real_pages": len(stage0["gold_real_page_names"]),
                "gold_real_balloons": len(stage0["gold_real_samples"]),
                "gold_proc_samples": sum(cnt for _, cnt in GOLD_VAL_PROCEDURAL_QUOTAS),
                "crisp_train_pages": len(stage0["crisp_train_page_names"]),
            },
            "teacher_summary": {k: v for k, v in (teacher_summary or {}).items() if k != "history"},
            "distill_meta": distill_meta or {},
            "student_summary": {k: v for k, v in (student_summary or {}).items() if k != "history"},
            "arena": arena,
        }
        summary_path.write_text(json.dumps(pipeline_summary, indent=2) + "\n", encoding="utf-8")
        print(f"[OK] Saved Stage 4 arena {arena_path} & pipeline summary {summary_path}", flush=True)
        return arena


# ------------------------------------------------------------------------------
# 10. CLI Entrypoint
# ------------------------------------------------------------------------------

def build_arg_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="MangaAlpha BubbleMicroUNet v4 (archId=4, W8A32) 4-Stage Pipeline")
    p.add_argument("--stage", choices=("all", "teacher", "relabel", "student", "eval"), default="all")
    p.add_argument("--work-dir", default=str(WORK_DIR))
    p.add_argument("--tmp-dir", default=str(TMP_DIR))
    p.add_argument("--v443-mabm", default="", help="Optional path to v4.4.3 Track-B .mabm for Stage 4 Arena comparison")
    p.add_argument("--input-size", type=int, default=DEFAULT_V4_INPUT_SIZE, choices=ALLOWED_V4_INPUT_SIZES)
    p.add_argument("--channels", default=",".join(str(x) for x in DEFAULT_V4_CHANNELS))
    p.add_argument("--n-bot", type=int, default=DEFAULT_V4_N_BOT, choices=ALLOWED_V4_N_BOT)
    p.add_argument("--cr", type=int, default=DEFAULT_V4_CR)
    p.add_argument("--out-channels", type=int, default=DEFAULT_V4_OUT_CHANNELS, choices=ALLOWED_V4_OUT_CHANNELS)
    p.add_argument("--in-channels", type=int, default=DEFAULT_V4_IN_CHANNELS, choices=ALLOWED_V4_IN_CHANNELS)
    p.add_argument("--d-attn", type=int, default=DEFAULT_V4_D_ATTN)
    p.add_argument(
        "--num-heads",
        type=int,
        default=None,
        help=f"Attention heads (defaults to {DEFAULT_V4_NUM_HEADS} when --d-attn > 0, or 0 when --d-attn 0)",
    )
    p.add_argument("--quant-mode", type=int, default=DEFAULT_V4_QUANT_MODE, choices=ALLOWED_V4_QUANT_MODES)
    p.add_argument("--teacher-size", type=int, default=DEFAULT_TEACHER_SIZE)
    p.add_argument("--teacher-epochs", type=int, default=DEFAULT_TEACHER_EPOCHS)
    p.add_argument("--teacher-samples-per-epoch", type=int, default=DEFAULT_TEACHER_SAMPLES_PER_EPOCH)
    p.add_argument("--teacher-batch-size", type=int, default=16)
    p.add_argument("--teacher-grad-accum", type=int, default=2)
    p.add_argument("--teacher-lr", type=float, default=2.5e-4)
    p.add_argument("--teacher-ckpt", default="")
    p.add_argument("--crisp-train-pages", type=int, default=71)
    p.add_argument("--synth-teacher-pool", type=int, default=50000)
    p.add_argument("--relabel-batch-size", type=int, default=36)
    p.add_argument("--distill-cache-dir", default="")
    p.add_argument("--max-relabel", type=int, default=0)
    p.add_argument("--epochs", type=int, default=DEFAULT_STUDENT_EPOCHS)
    p.add_argument("--qat-epochs", type=int, default=DEFAULT_QAT_EPOCHS)
    p.add_argument("--samples-per-epoch", type=int, default=DEFAULT_STUDENT_SAMPLES_PER_EPOCH)
    p.add_argument("--batch-size", type=int, default=0)
    p.add_argument("--lr", type=float, default=2.4e-3)
    p.add_argument("--num-workers", type=int, default=4)
    p.add_argument("--student-mabm", default="")
    p.add_argument("--selftest-only", action="store_true")
    return p


def arch4_spec_from_args(args: argparse.Namespace) -> Arch4Spec:
    c0, c1, c2, c3, cb = parse_channels_csv_v4(args.channels)
    d_attn = int(args.d_attn)
    if args.num_heads is None:
        num_heads = 0 if d_attn == 0 else DEFAULT_V4_NUM_HEADS
    else:
        num_heads = int(args.num_heads)
    return Arch4Spec(
        input_size=int(args.input_size),
        c0=c0,
        c1=c1,
        c2=c2,
        c3=c3,
        cb=cb,
        n_bot=int(args.n_bot),
        cr=int(args.cr),
        out_channels=int(args.out_channels),
        in_channels=int(args.in_channels),
        d_attn=d_attn,
        num_heads=num_heads,
        quant_mode=int(args.quant_mode),
    )


def run_local_selftest_v4() -> int:
    """Fast CPU self-test covering pure-Python/C++ contracts + PyTorch/export/drift if ML deps installed."""
    spec = Arch4Spec()
    w, b, sc, fb = spec.param_counts()
    assert (w, b, sc, fb) == (DEFAULT_V4_WEIGHT_COUNT, DEFAULT_V4_BIAS_COUNT, DEFAULT_V4_SCALE_COUNT, DEFAULT_V4_FILE_BYTES)
    assert spec.layer_count == 37
    print(f"[SELFTEST] Arch4Spec locked counts OK: W={w:,} B={b:,} SC={sc:,} bytes={fb:,} layers={spec.layer_count}", flush=True)

    # Verify dual-tier v4-Web-Fast (cb=416) & v4-App-Pro (cb=624) pass [8, 768] while cb=772 is rejected.
    web_fast = Arch4Spec(input_size=320, c0=24, c1=36, c2=80, c3=176, cb=416, n_bot=4, cr=24, d_attn=96, num_heads=4, quant_mode=1)
    app_pro = Arch4Spec(input_size=384, c0=28, c1=48, c2=112, c3=256, cb=624, n_bot=4, cr=32, d_attn=128, num_heads=8, quant_mode=1)
    wf_w, wf_b, wf_sc, wf_fb = web_fast.param_counts()
    ap_w, ap_b, ap_sc, ap_fb = app_pro.param_counts()
    assert wf_fb <= 1572864 and ap_fb <= 3145728, f"Dual-tier size exceeded budget: web_fast={wf_fb} app_pro={ap_fb}"
    assert parse_channels_csv_v4("28,48,112,256,624") == (28, 48, 112, 256, 624)
    try:
        Arch4Spec(input_size=384, c0=28, c1=48, c2=112, c3=256, cb=772, n_bot=4, cr=32, d_attn=128, num_heads=8, quant_mode=1)
        raise AssertionError("cb=772 (>768) must raise ValueError")
    except ValueError:
        pass
    print(
        f"[SELFTEST] Dual-tier specs OK: v4-Web-Fast={wf_fb:,} B (W={wf_w:,}), v4-App-Pro={ap_fb:,} B (W={ap_w:,})",
        flush=True,
    )

    # C++ ctypes vs pure-Python ch4 + full 5-channel B&W/Color parity check
    S_sm = 48
    rng = random.Random(1234)
    luma_b = bytes([rng.randint(180, 255) if (i % 17 != 0) else rng.randint(0, 30) for i in range(S_sm * S_sm)])
    py_out = compute_corner_safe_geodesic_ch4_luma_py(luma_b, S_sm, 24.0, 24.0)
    cpp_out = compute_corner_safe_geodesic_ch4_luma_cpp(luma_b, S_sm, 24.0, 24.0)
    if cpp_out is not None:
        max_d = max(abs(a - b_) for a, b_ in zip(py_out, cpp_out))
        assert max_d < 1e-6, f"ch4 C++ vs Python drift {max_d} >= 1e-6"
        print(f"[SELFTEST] C++17 ctypes ch4 vs pure-Python max_abs_diff={max_d:.2e} (< 1e-6) OK!", flush=True)

    # Color-page Chroma Barrier (P95(cMag) >= 28) 5-channel C++17 vs pure-Python parity check
    color_rgba = bytearray(S_sm * S_sm * 4)
    for y in range(S_sm):
        for x in range(S_sm):
            p = (y * S_sm + x) * 4
            dx, dy = x - 24, y - 24
            if dx * dx + dy * dy <= 14 * 14:
                color_rgba[p : p + 4] = bytes((255, 224, 236, 255))
            else:
                color_rgba[p : p + 4] = bytes((218, 240, 228, 255))
    py_col = build_v4_input_5ch_rgba_py(bytes(color_rgba), S_sm, 24.0, 24.0, in_channels=5)
    cpp_col = build_v4_input_5ch_rgba_cpp(bytes(color_rgba), S_sm, 24.0, 24.0, in_channels=5, prefer_repo_core=False)
    if cpp_col is not None:
        max_dc = max(abs(a - b_) for a, b_ in zip(py_col, cpp_col))
        assert max_dc < 1e-6, f"Color-page 5-ch C++ vs Python drift {max_dc} >= 1e-6"
        print(f"[SELFTEST] Color-page 5-ch Chroma Barrier C++ vs Python max_abs_diff={max_dc:.2e} (< 1e-6) OK!", flush=True)

    if HAS_ML_DEPS:
        dev = torch.device("cpu")
        m = BubbleMicroUNetV4(spec).to(dev)
        m.enable_qat(True)
        x = torch.randn(1, 5, 64, 64)
        lgt, aux = m(x, return_aux=True)
        assert lgt.shape == (1, 3, 64, 64) and aux.shape == (1, 1, 64, 64)
        (lgt.sum() + aux.sum()).backward()
        with tempfile.TemporaryDirectory() as td:
            out_m = Path(td) / MABM_V4_FILENAME
            out_g = Path(td) / "manga-bubble-mask-golden.json"
            info = export_mabm_v4_and_golden(m, out_m, out_g, assert_max_drift=0.015)
            print(f"[SELFTEST] Full PyTorch W8A32 export + disk-ref drift={info['w8a32_overall_max_abs_drift']:.6f} OK!", flush=True)
    return 0


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    if args.selftest_only:
        return run_local_selftest_v4()
    if not HAS_ML_DEPS:
        raise RuntimeError(f"ML dependencies (numpy/cv2/torch) are required to run training stages: {_ML_IMPORT_ERROR}")

    # CRITICAL: Lock OpenCV to single-threaded mode BEFORE any cv2 call to prevent Linux fork() mutex deadlocks in DataLoader!
    cv2.setNumThreads(0)
    try:
        cv2.ocl.setUseOpenCL(False)
    except Exception:
        pass

    global WORK_DIR, TMP_DIR
    WORK_DIR = Path(args.work_dir)
    TMP_DIR = Path(args.tmp_dir)
    WORK_DIR.mkdir(parents=True, exist_ok=True)
    TMP_DIR.mkdir(parents=True, exist_ok=True)
    v3.WORK_DIR = WORK_DIR
    v3.TMP_DIR = TMP_DIR

    # Pre-compile C++17 v4 input & ch4 geodesic shared libs in parent before DataLoader forks workers
    cpp_core_ready = _load_bubble_core_v4_cpp_lib() is not None
    cpp_ch4_ready = _load_geodesic_ch4_cpp_lib() is not None
    print(
        f"==> [INIT] OpenCV threads=0, C++17 bubble_core_v4 ready={cpp_core_ready}, inline ch4 ready={cpp_ch4_ready}",
        flush=True,
    )

    spec = arch4_spec_from_args(args)

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    if device.type == "cuda":
        torch.backends.cudnn.benchmark = True
        torch.backends.cuda.matmul.allow_tf32 = True
        torch.backends.cudnn.allow_tf32 = True
    print(f"==> [INIT] BubbleMicroUNet v4 pipeline stage={args.stage} device={device} spec={spec.to_header_dict()}", flush=True)

    hf_token = v3.load_hf_token()
    sc_fonts, tc_fonts = v3.prepare_verified_chinese_fonts()
    train_samples, val_samples, train_pages, val_pages, _data_stats = v3.prepare_manga109_and_ms92(hf_token)

    stage0 = build_stage0_gold_and_crisp_splits(
        train_samples=train_samples,
        val_samples=val_samples,
        n_gold_val_pages=GOLD_VAL_REAL_PAGES,
        n_crisp_train_pages=int(args.crisp_train_pages),
        seed=GOLD_VAL_SEED,
    )

    teacher_ckpt = Path(args.teacher_ckpt) if args.teacher_ckpt else (WORK_DIR / "teacher_best.pt")
    teacher_summary: Optional[Dict[str, Any]] = None
    if args.stage in ("all", "teacher"):
        teacher_ckpt, teacher_summary = run_stage1_train_teacher(args, stage0, train_pages, sc_fonts, tc_fonts, device)
    elif (WORK_DIR / "teacher_metrics.json").is_file():
        teacher_summary = json.loads((WORK_DIR / "teacher_metrics.json").read_text(encoding="utf-8"))

    cache_dir = Path(args.distill_cache_dir) if args.distill_cache_dir else (TMP_DIR / "distill_cache")
    distill_meta: Optional[Dict[str, Any]] = None
    if args.stage in ("all", "relabel"):
        cache_dir, distill_meta = run_stage2_relabel_dataset(args, train_samples, teacher_ckpt, device)
    elif (WORK_DIR / "distill_meta.json").is_file():
        distill_meta = json.loads((WORK_DIR / "distill_meta.json").read_text(encoding="utf-8"))

    v4_mabm = Path(args.student_mabm) if args.student_mabm else (WORK_DIR / MABM_V4_FILENAME)
    student_summary: Optional[Dict[str, Any]] = None
    if args.stage in ("all", "student"):
        _ckpt, v4_mabm, _golden, student_summary = run_stage3_train_student(
            args=args,
            spec=spec,
            stage0=stage0,
            train_samples=train_samples,
            val_samples=val_samples,
            train_pages=train_pages,
            val_pages=val_pages,
            cache_dir=cache_dir if (cache_dir / "distill_cache.idx.npy").is_file() else None,
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            device=device,
        )

    if args.stage in ("all", "eval"):
        run_stage4_arena_eval(
            args=args,
            stage0=stage0,
            val_samples=val_samples,
            val_pages=val_pages,
            sc_fonts=sc_fonts,
            tc_fonts=tc_fonts,
            v4_mabm=v4_mabm,
            device=device,
            teacher_summary=teacher_summary,
            distill_meta=distill_meta,
            student_summary=student_summary,
        )

    return 0


if __name__ == "__main__":
    sys.exit(main())
