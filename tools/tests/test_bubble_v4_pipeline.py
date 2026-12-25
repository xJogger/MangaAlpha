#!/usr/bin/env python3
"""
Fast CPU unit tests for BubbleMicroUNet v4 (`archId=4`) Wave v4-1 pipeline:
  - 64-byte `.mabm` v2/arch4 binary header, locked 588,078-byte W8A32 layout & CRC32
  - Corner-safe Geodesic `ch4` C++17 ctypes (`g++ -O3 -shared -fPIC`) vs pure-Python parity (< 1e-6)
    and 45-degree 1px diagonal corner-safe barrier check
  - `TinyBottleneckMHSA` deterministic 2D SinCos PosEmbed & multi-head attention invariants
  - Per-output-channel W8A32 quantization, QAT FakeQuant STE, export & disk-ref drift (< 0.015)
  - 3-Gate anti-hallucination filter (Gate-A/B/C) & Stage-3 `probNeckWall` semantic barrier cut
  - Stage 0 Gold Val strict isolation (seed 20261214) & OOD selection score hard penalty
"""

from __future__ import annotations

import ast
from collections import deque
import ctypes
import json
import math
import random
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import time
import unittest
import zlib
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple
from unittest import mock

TOOLS_DIR = Path(__file__).resolve().parents[1]
if str(TOOLS_DIR) not in sys.path:
    sys.path.insert(0, str(TOOLS_DIR))

import train_bubble_v4 as v4


def _make_minimal_png(width: int = 16, height: int = 16) -> bytes:
    """Create a valid RGB PNG using only Python stdlib (zlib + struct)."""
    sig = b"\x89PNG\r\n\x1a\n"

    def _chunk(ctype: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(ctype + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + ctype + data + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    raw_rows = b"".join(b"\x00" + (b"\x80\x90\xa0" * width) for _ in range(height))
    idat = zlib.compress(raw_rows, level=1)
    return sig + _chunk(b"IHDR", ihdr) + _chunk(b"IDAT", idat) + _chunk(b"IEND", b"")


def _build_synthetic_valid_mabm_v4(spec: v4.Arch4Spec) -> Tuple[bytes, int]:
    """Synthesize a strictly valid `.mabm` v2/arch4 payload matching exact header & CRC32."""
    exp_w, exp_b, exp_sc, exp_bytes = spec.param_counts()
    if spec.quant_mode == 1:
        scale_u16 = v4.pack_fp16_u16_scalar(0.01)
        scales_bytes = struct.pack("<H", scale_u16) * exp_sc
        weights_bytes = b"\x01" * exp_w
        biases_bytes = struct.pack("<f", 0.0) * exp_b
        payload = scales_bytes + weights_bytes + biases_bytes
    else:
        w_u16 = v4.pack_fp16_u16_scalar(0.01)
        weights_bytes = struct.pack("<H", w_u16) * exp_w
        biases_bytes = struct.pack("<f", 0.0) * exp_b
        payload = weights_bytes + biases_bytes
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    hdr = v4.pack_mabm_v4_header(spec, exp_w, exp_b, exp_sc, crc)
    blob = hdr + payload
    assert len(blob) == exp_bytes
    return blob, crc


class TestArch4BinaryAndMathContract(unittest.TestCase):
    def test_locked_default_counts_and_bytes(self) -> None:
        spec = v4.Arch4Spec()
        w, b, sc, fb = spec.param_counts()
        self.assertEqual(spec.input_size, 384)
        self.assertEqual(spec.channels, (20, 32, 64, 128, 320))
        self.assertEqual(spec.n_bot, 3)
        self.assertEqual(spec.bot_dilations, (1, 2, 4))
        self.assertEqual(spec.cr, 24)
        self.assertEqual(spec.out_channels, 3)
        self.assertEqual(spec.in_channels, 5)
        self.assertEqual(spec.d_attn, 64)
        self.assertEqual(spec.num_heads, 4)
        self.assertEqual(spec.quant_mode, 1)
        self.assertEqual(spec.layer_count, 37)
        self.assertEqual(w, 559148)
        self.assertEqual(b, 4811)
        self.assertEqual(sc, 4811)
        self.assertEqual(fb, 64 + 4811 * 2 + 559148 * 1 + 4811 * 4)
        self.assertEqual(fb, 588078)

    def test_fp16_mode_and_disabled_mhsa_and_nbot4(self) -> None:
        spec_fp16 = v4.Arch4Spec(quant_mode=0)
        w, b, sc, fb = spec_fp16.param_counts()
        self.assertEqual((w, b, sc), (559148, 4811, 0))
        self.assertEqual(fb, 64 + 559148 * 2 + 4811 * 4)

        spec_no_attn = v4.Arch4Spec(d_attn=0, num_heads=0)
        w_na, b_na, sc_na, _ = spec_no_attn.param_counts()
        self.assertEqual(spec_no_attn.layer_count, 35)
        self.assertEqual(w - w_na, 320 * (3 * 64) + 64 * 320)
        self.assertEqual(b - b_na, 3 * 64 + 320)
        self.assertEqual(sc_na, b_na)

        spec_b4 = v4.Arch4Spec(n_bot=4, input_size=256)
        self.assertEqual(spec_b4.bot_dilations, (1, 2, 4, 6))
        self.assertEqual(spec_b4.layer_count, 39)

    def test_header_layout_byte_offsets_and_corruption_guards(self) -> None:
        spec = v4.Arch4Spec()
        blob, crc = _build_synthetic_valid_mabm_v4(spec)
        self.assertEqual(len(blob), 588078)
        self.assertEqual(blob[0:4], b"MABM")
        self.assertEqual(struct.unpack("<IIIIII", blob[4:28]), (2, 4, 384, 559148, 4811, crc))
        self.assertEqual(struct.unpack("<8H", blob[28:44]), (20, 32, 64, 128, 320, 3, 24, 3))
        self.assertEqual(struct.unpack("<4H", blob[44:52]), (5, 64, 4, 1))
        self.assertEqual(struct.unpack("<I", blob[52:56]), (4811,))
        self.assertEqual(blob[56:64], b"\x00" * 8)

        parsed_spec, pw, pb, psc, pcrc, pbytes = v4.parse_mabm_v4_header(blob)
        self.assertEqual(parsed_spec, spec)
        self.assertEqual((pw, pb, psc, pcrc, pbytes), (559148, 4811, 4811, crc, 588078))

        # Non-zero reserved byte [56..63] must fail
        bad_reserved = bytearray(blob)
        bad_reserved[63] = 1
        with self.assertRaises(ValueError):
            v4.parse_mabm_v4_header(bytes(bad_reserved))

        # Corrupted payload byte must trigger CRC32 mismatch
        bad_crc = bytearray(blob)
        bad_crc[100] ^= 0xFF
        with self.assertRaises(ValueError):
            v4.parse_mabm_v4_header(bytes(bad_crc))

        # Invalid spec values must fail
        with self.assertRaises(ValueError):
            v4.Arch4Spec(input_size=250)
        with self.assertRaises(ValueError):
            v4.Arch4Spec(c0=21)
        with self.assertRaises(ValueError):
            v4.Arch4Spec(quant_mode=2)

    def test_arch4_spec_strict_bounds_parity_with_cpp_ts_and_cli(self) -> None:
        # Positive boundary checks matching bubbleComputeArch4ParamCounts & computeArch4MabmParamCounts
        for inp_sz in (256, 320, 384):
            s = v4.Arch4Spec(input_size=inp_sz)
            self.assertEqual(s.input_size, inp_sz)
        for n_bot in (1, 2, 3, 4):
            self.assertEqual(v4.Arch4Spec(n_bot=n_bot).n_bot, n_bot)
        for out_ch in (1, 2, 3):
            self.assertEqual(v4.Arch4Spec(out_channels=out_ch).out_channels, out_ch)
        for quant_mode in (0, 1):
            self.assertEqual(v4.Arch4Spec(quant_mode=quant_mode).quant_mode, quant_mode)
        self.assertEqual(
            v4.Arch4Spec(c0=8, c1=512, c2=16, c3=24, cb=32, cr=8, d_attn=16, num_heads=1).channels,
            (8, 512, 16, 24, 32),
        )
        self.assertEqual(
            v4.Arch4Spec(cr=128, d_attn=128, num_heads=8).d_attn,
            128,
        )
        for heads in (1, 2, 4, 8):
            self.assertEqual(v4.Arch4Spec(d_attn=16, num_heads=heads).num_heads, heads)
        self.assertEqual(v4.Arch4Spec(d_attn=0, num_heads=0).num_heads, 0)
        self.assertEqual(v4.parse_channels_csv_v4("8,16,32,64,512"), (8, 16, 32, 64, 512))

        # Negative checks: input_size, channels, cr, n_bot, out_channels, in_channels, d_attn, num_heads, quant_mode
        invalid_kwargs_cases = [
            {"input_size": 192},
            {"input_size": 240},
            {"input_size": 272},
            {"input_size": 512},
            # Main channels must be multiples of 4 in [8, 768]
            {"c0": 4},
            {"c0": 10},
            {"c0": 18},
            {"c0": 772},
            {"c1": 6},
            {"c2": 14},
            {"c3": 776},
            {"cb": 1024},
            # cr must be a multiple of 4 in [8, 128]
            {"cr": 4},
            {"cr": 10},
            {"cr": 14},
            {"cr": 132},
            {"cr": 256},
            # n_bot in {1, 2, 3, 4}
            {"n_bot": 0},
            {"n_bot": 5},
            # out_channels in {1, 2, 3}
            {"out_channels": 0},
            {"out_channels": 4},
            # in_channels strictly == 5 (4 must now be rejected!)
            {"in_channels": 4},
            {"in_channels": 3},
            {"in_channels": 6},
            # d_attn == 0 requires num_heads == 0
            {"d_attn": 0, "num_heads": 4},
            {"d_attn": 0, "num_heads": 1},
            {"d_attn": 0, "num_heads": 2},
            {"d_attn": 0, "num_heads": -1},
            # d_attn > 0 requires d_attn in [16, 128], multiple of 4, num_heads in {1, 2, 4, 8}, d_attn % num_heads == 0
            {"d_attn": -4, "num_heads": 4},
            {"d_attn": 8, "num_heads": 4},
            {"d_attn": 12, "num_heads": 4},
            {"d_attn": 18, "num_heads": 2},
            {"d_attn": 132, "num_heads": 4},
            {"d_attn": 256, "num_heads": 4},
            {"d_attn": 64, "num_heads": 0},
            {"d_attn": 64, "num_heads": 3},
            {"d_attn": 48, "num_heads": 6},
            {"d_attn": 64, "num_heads": 16},
            {"d_attn": 20, "num_heads": 8},
            # quant_mode in {0, 1}
            {"quant_mode": -1},
            {"quant_mode": 2},
            # bool is a subclass of int in Python and must not sneak through
            {"n_bot": True},
            {"quant_mode": False},
        ]
        for bad_kw in invalid_kwargs_cases:
            with self.subTest(bad_kw=bad_kw):
                with self.assertRaises(ValueError):
                    v4.Arch4Spec(**bad_kw)

        # parse_channels_csv_v4 negative cases
        for bad_csv in ("4,32,64,128,320", "10,32,64,128,320", "20,32,64,128,772", "20,32,64,128"):
            with self.subTest(bad_csv=bad_csv):
                with self.assertRaises(ValueError):
                    v4.parse_channels_csv_v4(bad_csv)

        # parse_mabm_v4_header must reject crafted raw 64B headers violating strict C++/TS bounds
        def _pack_raw_header(
            inp_sz: int = 384,
            c0: int = 20,
            cr: int = 24,
            in_ch: int = 5,
            d_attn: int = 64,
            num_heads: int = 4,
            quant_mode: int = 1,
        ) -> bytes:
            return struct.pack(
                "<4sIIIIII8H4HI8x",
                b"MABM",
                2,
                4,
                inp_sz,
                1,
                1,
                0,
                c0,
                32,
                64,
                128,
                320,
                3,
                cr,
                3,
                in_ch,
                d_attn,
                num_heads,
                quant_mode,
                1,
            )

        for raw_hdr in (
            _pack_raw_header(in_ch=4),
            _pack_raw_header(d_attn=0, num_heads=4),
            _pack_raw_header(c0=18),
            _pack_raw_header(cr=132),
            _pack_raw_header(d_attn=8, num_heads=4),
            _pack_raw_header(d_attn=256, num_heads=4),
            _pack_raw_header(d_attn=64, num_heads=16),
        ):
            with self.assertRaises(ValueError):
                v4.parse_mabm_v4_header(raw_hdr)

        # CLI arch4_spec_from_args: --d-attn 0 normalizes omitted --num-heads to 0, but explicit --num-heads 4 fails!
        parser = v4.build_arg_parser()
        default_spec = v4.arch4_spec_from_args(parser.parse_args([]))
        self.assertEqual((default_spec.d_attn, default_spec.num_heads, default_spec.in_channels), (64, 4, 5))

        no_attn_auto = v4.arch4_spec_from_args(parser.parse_args(["--d-attn", "0"]))
        self.assertEqual((no_attn_auto.d_attn, no_attn_auto.num_heads), (0, 0))

        no_attn_explicit = v4.arch4_spec_from_args(parser.parse_args(["--d-attn", "0", "--num-heads", "0"]))
        self.assertEqual((no_attn_explicit.d_attn, no_attn_explicit.num_heads), (0, 0))

        with self.assertRaises(ValueError):
            v4.arch4_spec_from_args(parser.parse_args(["--d-attn", "0", "--num-heads", "4"]))
        with self.assertRaises(ValueError):
            v4.arch4_spec_from_args(parser.parse_args(["--d-attn", "256"]))
        with self.assertRaises(ValueError):
            v4.arch4_spec_from_args(parser.parse_args(["--channels", "18,32,64,128,320"]))
        with self.assertRaises(SystemExit):
            parser.parse_args(["--in-channels", "4"])

    def test_w8a32_per_channel_quantization_invariants(self) -> None:
        rows = [
            [0.0, 0.0, 0.0, 0.0],
            [1e-9, -1e-9, 0.0, 5e-10],
            [-1.25, 0.625, 0.0, 1.25],
            [0.37, -0.88, 0.14, -0.05],
        ]
        scales_u16, q_rows = v4.quantize_per_channel_w8a32_py(rows)
        self.assertEqual(len(scales_u16), len(rows))
        for r_idx, (sc_u16, q_row, orig) in enumerate(zip(scales_u16, q_rows, rows)):
            sc_f = v4.unpack_fp16_u16_scalar(sc_u16)
            self.assertTrue(math.isfinite(sc_f), f"row {r_idx} scale not finite")
            self.assertGreater(sc_f, 0.0, f"row {r_idx} scale must be strictly > 0")
            for qv, ov in zip(q_row, orig):
                self.assertGreaterEqual(qv, -127)
                self.assertLessEqual(qv, 127)
                deq = qv * sc_f
                self.assertLessEqual(abs(deq - ov), 0.55 * sc_f + 1e-6)


class TestCornerSafeGeodesicCh4(unittest.TestCase):
    def test_cpp_ctypes_matches_pure_python_under_1e6_and_blocks_45deg_leak(self) -> None:
        S = 64
        # Build white canvas with a strict 1px 45-degree diagonal black wall (x + y == S - 1)
        luma = bytearray([250] * (S * S))
        for y in range(S):
            x = (S - 1) - y
            luma[y * S + x] = 8
        # Add minor interior ink speckles
        rng = random.Random(2026)
        for _ in range(40):
            rx, ry = rng.randint(4, S - 5), rng.randint(4, S - 5)
            luma[ry * S + rx] = rng.randint(10, 80)

        tap_x, tap_y = 14.3, 14.7
        py_ch4 = v4.compute_corner_safe_geodesic_ch4_luma_py(bytes(luma), S, tap_x, tap_y)
        with tempfile.TemporaryDirectory() as td:
            cpp_ch4 = v4.compute_corner_safe_geodesic_ch4_luma_cpp(bytes(luma), S, tap_x, tap_y, cache_dir=Path(td))
            self.assertIsNotNone(cpp_ch4, "g++ should compile libma_geodesic_ch4.so cleanly on Linux")
            assert cpp_ch4 is not None
            max_diff = max(abs(a - b) for a, b in zip(py_ch4, cpp_ch4))
            self.assertLess(max_diff, 1e-6, f"C++ vs pure-Python ch4 drift {max_diff} >= 1e-6")

        # Verify exact 1.0 at tap pixel
        itx = int(math.floor(tap_x + 0.5))
        ity = int(math.floor(tap_y + 0.5))
        self.assertAlmostEqual(py_ch4[ity * S + itx], 1.0, places=6)

        # Verify corner-safe barrier strongly blocks across the 1px 45-deg black diagonal!
        same_side = py_ch4[20 * S + 20]
        other_side = py_ch4[44 * S + 44]
        self.assertGreater(same_side, 0.50)
        self.assertLess(other_side, 0.25)
        self.assertGreater(same_side - other_side, 0.35)

    def test_rgb_to_bt709_and_384_speed(self) -> None:
        S = 384
        rgb = bytes([240, 235, 225] * (S * S))
        luma = v4.rgb_bytes_to_bt709_luma_bytes(rgb, S)
        exp_luma = (54 * 240 + 183 * 235 + 19 * 225 + 128) >> 8
        self.assertEqual(luma[0], exp_luma)

        lib = v4._load_geodesic_ch4_cpp_lib()
        self.assertIsNotNone(lib)
        assert lib is not None
        import ctypes

        in_rgb = (ctypes.c_uint8 * len(rgb)).from_buffer_copy(rgb)
        in_luma = (ctypes.c_uint8 * len(luma)).from_buffer_copy(luma)
        out_rgb = (ctypes.c_float * (S * S))()
        out_luma = (ctypes.c_float * (S * S))()

        t0 = time.perf_counter()
        rc1 = lib.ma_compute_corner_safe_geodesic_ch4_rgb(in_rgb, S, ctypes.c_float(192.0), ctypes.c_float(192.0), out_rgb)
        dt_ms = (time.perf_counter() - t0) * 1000.0
        rc2 = lib.ma_compute_corner_safe_geodesic_ch4_luma(in_luma, S, ctypes.c_float(192.0), ctypes.c_float(192.0), out_luma)
        self.assertEqual(rc1, 0)
        self.assertEqual(rc2, 0)
        max_d = max(abs(out_rgb[i] - out_luma[i]) for i in range(0, S * S, 37))
        self.assertEqual(max_d, 0.0)
        self.assertLess(dt_ms, 50.0, f"C++ 384x384 ch4 unexpectedly slow: {dt_ms:.2f}ms")


def _f32(x: float) -> float:
    return struct.unpack("<f", struct.pack("<f", x))[0]


def _round_half_up_py(x: float) -> int:
    return int(math.floor(x + 0.5))


def _is_panel_wide_cavity_leak_py(
    mask: bytearray,
    area: int,
    min_x: int,
    max_x: int,
    min_y: int,
    max_y: int,
    S: int,
) -> bool:
    """Pure-Python exact mirror of C++17 `isPanelWideCavityLeak` & `kaggle_train_bubble_micro_unet._is_panel_wide_cavity_leak`."""
    cav_box_w = max_x - min_x + 1
    cav_box_h = max_y - min_y + 1
    cav_fill_ratio = _f32(_f32(float(area)) / _f32(float(max(1, cav_box_w * cav_box_h))))
    last = S - 1
    cav_perim = 0
    for y in range(min_y, max_y + 1):
        row_off = y * S
        for x in range(min_x, max_x + 1):
            idx = row_off + x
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
        pi_f = _f32(3.14159265358979323846)
        area_f = _f32(float(area))
        perim_f = _f32(float(cav_perim))
        cav_compactness = _f32(_f32(_f32(4.0) * pi_f * area_f) / _f32(perim_f * perim_f))
    else:
        cav_compactness = 0.0
    plane_n = S * S
    if cav_box_w * 100 >= S * 78 and cav_box_h * 100 >= S * 55 and cav_fill_ratio < _f32(0.52):
        return True
    if area * 100 >= plane_n * 38 and cav_compactness < _f32(0.085):
        return True
    if cav_compactness < _f32(0.055):
        return True
    return False


def _compute_hybrid_cavity_tap_map_pure_py(
    rgba: bytes,
    S: int,
    tx: float,
    ty: float,
) -> Tuple[List[float], bool, bytearray, bool]:
    """Pure-Python bit-exact mirror of `compute_hybrid_cavity_tap_map` / C++17 `bubbleBuildMicroUNetInputRgbaV4` ch3."""
    s_ratio = _f32(float(S) * _f32(1.0 / 256.0))
    s_ratio2 = _f32(s_ratio * s_ratio)
    plane_n = S * S
    last = S - 1

    white = bytearray(plane_n)
    for i in range(plane_n):
        r = rgba[i * 4]
        g = rgba[i * 4 + 1]
        b = rgba[i * 4 + 2]
        luma = (54 * r + 183 * g + 19 * b + 128) >> 8
        if luma >= 192:
            white[i] = 1

    white_core = bytearray(white)
    for y in range(1, last):
        row = y * S
        for x in range(1, last):
            idx = row + x
            if white[idx] and white[idx - 1] and white[idx + 1] and white[idx - S] and white[idx + S]:
                white_core[idx] = 1
            else:
                white_core[idx] = 0

    tx_f = _f32(tx)
    ty_f = _f32(ty)
    itx = max(0, min(last, _round_half_up_py(tx_f)))
    ity = max(0, min(last, _round_half_up_py(ty_f)))
    seed_r = _round_half_up_py(12.0 * s_ratio)
    min_valid_area = _round_half_up_py(48.0 * s_ratio2)
    max_valid_area = _round_half_up_py(44000.0 * s_ratio2)
    max_enclosed_area = _round_half_up_py(1024.0 * s_ratio2)
    max_enclosed_dim = _round_half_up_py(56.0 * s_ratio)
    min_parent_area = _round_half_up_py(96.0 * s_ratio2)
    escape_pad = _round_half_up_py(5.0 * s_ratio)
    dil_r = _round_half_up_py(2.0 * s_ratio)

    found = False
    sx, sy = itx, ity
    if white_core[ity * S + itx]:
        found = True
    else:
        best_d2 = 1 << 30
        for py in range(max(0, ity - seed_r), min(last, ity + seed_r) + 1):
            row = py * S
            dy2 = (py - ity) * (py - ity)
            for px in range(max(0, itx - seed_r), min(last, itx + seed_r) + 1):
                if white_core[row + px]:
                    d2 = (px - itx) * (px - itx) + dy2
                    if d2 < best_d2:
                        best_d2 = d2
                        sx, sy = px, py
                        found = True

    def run_bfs8(seed_x: int, seed_y: int, mark: bytearray) -> Tuple[List[int], int, int, int, int, int, int]:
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

    valid_cavity = False
    escaped_parent = False
    cx_eff = tx_f
    cy_eff = ty_f
    cav_hint = bytearray(plane_n)

    if found:
        comp_core = bytearray(plane_n)
        pixels, min_x, max_x, min_y, max_y, sum_x, sum_y = run_bfs8(sx, sy, comp_core)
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
                    p_pix, p_min_x, p_max_x, p_min_y, p_max_y, _psx, _psy = run_bfs8(px, py, seen)
                    p_area = len(p_pix)
                    if p_area <= area_core * 2:
                        continue
                    if p_area < min_parent_area or p_area > max_valid_area:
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
                        for idx_p in p_pix:
                            cand_mask[idx_p] = 1
                        leaked = _is_panel_wide_cavity_leak_py(
                            cand_mask, p_area, p_min_x, p_max_x, p_min_y, p_max_y, S
                        )
                        for idx_p in p_pix:
                            cand_mask[idx_p] = 0
                        if leaked:
                            continue
                        best_parent_area = p_area
                        best_parent_seed = (px, py)
            if best_parent_area > 0 and best_parent_seed is not None:
                comp_core = bytearray(plane_n)
                pixels, min_x, max_x, min_y, max_y, sum_x, sum_y = run_bfs8(
                    best_parent_seed[0], best_parent_seed[1], comp_core
                )
                area_core = len(pixels)
                escaped_parent = True

        spans_lr = min_x <= 1 and max_x >= S - 2
        spans_tb = min_y <= 1 and max_y >= S - 2
        if (
            min_valid_area <= area_core <= max_valid_area
            and not spans_lr
            and not spans_tb
            and not _is_panel_wide_cavity_leak_py(comp_core, area_core, min_x, max_x, min_y, max_y, S)
        ):
            valid_cavity = True
            mean_x = _f32(float(sum_x) / float(area_core))
            mean_y = _f32(float(sum_y) / float(area_core))
            cx_eff = _f32(_f32(_f32(1.0 - 0.45) * tx_f) + _f32(_f32(0.45) * mean_x))
            cy_eff = _f32(_f32(_f32(1.0 - 0.45) * ty_f) + _f32(_f32(0.45) * mean_y))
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

    sigma_near = _f32(_f32(14.0) * s_ratio)
    sigma_far = _f32(_f32(56.0) * s_ratio)
    denom_near = _f32(_f32(2.0) * _f32(sigma_near * sigma_near))
    denom_far = _f32(_f32(2.0) * _f32(sigma_far * sigma_far))
    w_near = _f32(0.28)
    w_far = _f32(0.42)
    w_cav = _f32(0.30)

    out_ch3: List[float] = [0.0] * plane_n
    for y in range(S):
        yf = _f32(float(y))
        dy_t = _f32(yf - ty_f)
        dy_t2 = _f32(dy_t * dy_t)
        dy_e = _f32(yf - cy_eff)
        dy_e2 = _f32(dy_e * dy_e)
        r_off = y * S
        for x in range(S):
            xf = _f32(float(x))
            dx_t = _f32(xf - tx_f)
            d2_t = _f32(_f32(dx_t * dx_t) + dy_t2)
            dx_e = _f32(xf - cx_eff)
            d2_e = _f32(_f32(dx_e * dx_e) + dy_e2)
            idx = r_off + x
            cav_add = w_cav if (valid_cavity and cav_hint[idx]) else 0.0
            out_ch3[idx] = _f32(
                _f32(w_near * _f32(math.exp(-d2_t / denom_near)))
                + _f32(w_far * _f32(math.exp(-d2_e / denom_far)))
                + cav_add
            )
    return out_ch3, valid_cavity, cav_hint, escaped_parent


def _compile_bubble_core_shared_lib(out_dir: Path) -> ctypes.CDLL:
    """Compile real C++17 `bubble_micro_unet_core.cpp` + `bubble_detector_core.cpp` into a shared lib for parity tests."""
    repo_root = TOOLS_DIR.parent
    jni_dir = repo_root / "android" / "app" / "src" / "main" / "jni"
    compiler = shutil.which("clang++") or shutil.which("g++")
    if not compiler:
        raise RuntimeError("No C++17 compiler (clang++/g++) found for C++ parity verification")
    so_path = out_dir / "libma_bubble_core_parity.so"
    proc = subprocess.run(
        [
            compiler,
            "-O2",
            "-std=c++17",
            "-shared",
            "-fPIC",
            f"-I{jni_dir}",
            str(jni_dir / "bubble_micro_unet_core.cpp"),
            str(jni_dir / "bubble_detector_core.cpp"),
            "-o",
            str(so_path),
            "-lm",
        ],
        capture_output=True,
        text=True,
        timeout=120,
    )
    if proc.returncode != 0 or not so_path.is_file():
        raise RuntimeError(f"Failed to compile C++17 parity lib: {proc.stderr}")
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
    return lib


def _make_rgba_buf(S: int, fill_val: int) -> bytearray:
    buf = bytearray(S * S * 4)
    for i in range(S * S):
        buf[i * 4 + 0] = fill_val
        buf[i * 4 + 1] = fill_val
        buf[i * 4 + 2] = fill_val
        buf[i * 4 + 3] = 255
    return buf


def _fill_rect_rgba(buf: bytearray, S: int, x0: int, y0: int, w: int, h: int, val: int) -> None:
    xa, xb = max(0, x0), min(S, x0 + w)
    ya, yb = max(0, y0), min(S, y0 + h)
    for y in range(ya, yb):
        r_off = y * S * 4
        for x in range(xa, xb):
            p = r_off + x * 4
            buf[p] = val
            buf[p + 1] = val
            buf[p + 2] = val
            buf[p + 3] = 255


def _fill_ellipse_rgba(buf: bytearray, S: int, cx: int, cy: int, rx: int, ry: int, val: int) -> None:
    xa, xb = max(0, cx - rx - 1), min(S - 1, cx + rx + 1)
    ya, yb = max(0, cy - ry - 1), min(S - 1, cy + ry + 1)
    inv_rx = 1.0 / max(1.0, float(rx))
    inv_ry = 1.0 / max(1.0, float(ry))
    for y in range(ya, yb + 1):
        dy = (y - cy) * inv_ry
        dy2 = dy * dy
        r_off = y * S * 4
        for x in range(xa, xb + 1):
            dx = (x - cx) * inv_rx
            if dx * dx + dy2 <= 1.0:
                p = r_off + x * 4
                buf[p] = val
                buf[p + 1] = val
                buf[p + 2] = val
                buf[p + 3] = 255


def _build_analytic_golden_rgba_py(S: int) -> Tuple[bytearray, float, float]:
    """Exact mirror of `build_analytic_golden_input_v3(S)` canvas & tap coordinates."""
    s_ratio = float(S) / 256.0
    buf = _make_rgba_buf(S, 255)
    ec_x = 128.0 * s_ratio
    ec_y = 124.0 * s_ratio
    ea_x = 72.0 * s_ratio
    ea_y = 92.0 * s_ratio
    col0_a, col0_b = 106.0 * s_ratio, 114.0 * s_ratio
    col1_a, col1_b = 138.0 * s_ratio, 146.0 * s_ratio
    sy0, sy1 = 74.0 * s_ratio, 172.0 * s_ratio
    sy0_i = _round_half_up_py(sy0)
    dash_p = max(2, _round_half_up_py(14.0 * s_ratio))
    dash_on = max(1, _round_half_up_py(10.0 * s_ratio))
    for y in range(S):
        dy = (float(y) - ec_y) / ea_y
        dy2 = dy * dy
        in_sy = (y >= sy0) and (y <= sy1) and (((y - sy0_i) % dash_p) < dash_on)
        r_off = y * S * 4
        for x in range(S):
            dx = (float(x) - ec_x) / ea_x
            d2 = dx * dx + dy2
            if 0.94 <= d2 <= 1.06:
                p = r_off + x * 4
                buf[p] = buf[p + 1] = buf[p + 2] = 0
            elif in_sy and ((col0_a <= x <= col0_b) or (col1_a <= x <= col1_b)):
                p = r_off + x * 4
                buf[p] = buf[p + 1] = buf[p + 2] = 20
    return buf, ec_x, ec_y


def _build_broken_corridor_rgba_py(S: int) -> Tuple[bytearray, float, float, float, float]:
    """Build [14..S-15] panel corridor with broken small bubble + enclosed '回' kanji."""
    s_ratio = float(S) / 256.0
    buf = _make_rgba_buf(S, 12)
    m = 14
    _fill_rect_rgba(buf, S, m, m, S - 2 * m, S - 2 * m, 252)
    # 4px black inner panel frame
    _fill_rect_rgba(buf, S, m, m, S - 2 * m, 4, 10)
    _fill_rect_rgba(buf, S, m, S - m - 4, S - 2 * m, 4, 10)
    _fill_rect_rgba(buf, S, m, m, 4, S - 2 * m, 10)
    _fill_rect_rgba(buf, S, S - m - 4, m, 4, S - 2 * m, 10)

    # Dark character torso + side furniture silhouettes with >= 10px open walkways
    # so the leaking corridor stays connected around [18..S-19] while cavFillRatio < 0.52
    # for both S=256 (~0.41) and S=384 (~0.47).
    _fill_rect_rgba(
        buf,
        S,
        _round_half_up_py(56.0 * s_ratio),
        _round_half_up_py(112.0 * s_ratio),
        _round_half_up_py(144.0 * s_ratio),
        _round_half_up_py(116.0 * s_ratio),
        18,
    )
    _fill_rect_rgba(
        buf,
        S,
        _round_half_up_py(24.0 * s_ratio),
        _round_half_up_py(136.0 * s_ratio),
        _round_half_up_py(22.0 * s_ratio),
        _round_half_up_py(90.0 * s_ratio),
        24,
    )
    _fill_rect_rgba(
        buf,
        S,
        _round_half_up_py(210.0 * s_ratio),
        _round_half_up_py(136.0 * s_ratio),
        _round_half_up_py(22.0 * s_ratio),
        _round_half_up_py(90.0 * s_ratio),
        24,
    )
    # Left & right closed neighbor bubbles
    _fill_ellipse_rgba(
        buf, S, _round_half_up_py(48.0 * s_ratio), _round_half_up_py(74.0 * s_ratio),
        _round_half_up_py(28.0 * s_ratio), _round_half_up_py(36.0 * s_ratio), 10
    )
    _fill_ellipse_rgba(
        buf, S, _round_half_up_py(48.0 * s_ratio), _round_half_up_py(74.0 * s_ratio),
        _round_half_up_py(25.0 * s_ratio), _round_half_up_py(33.0 * s_ratio), 252
    )
    _fill_ellipse_rgba(
        buf, S, _round_half_up_py(208.0 * s_ratio), _round_half_up_py(74.0 * s_ratio),
        _round_half_up_py(28.0 * s_ratio), _round_half_up_py(36.0 * s_ratio), 10
    )
    _fill_ellipse_rgba(
        buf, S, _round_half_up_py(208.0 * s_ratio), _round_half_up_py(74.0 * s_ratio),
        _round_half_up_py(25.0 * s_ratio), _round_half_up_py(33.0 * s_ratio), 252
    )
    # Middle small bubble with bottom-left 5px breach opening into corridor
    mcx, mcy = S // 2, _round_half_up_py(60.0 * s_ratio)
    mrx, mry = _round_half_up_py(32.0 * s_ratio), _round_half_up_py(25.0 * s_ratio)
    _fill_ellipse_rgba(buf, S, mcx, mcy, mrx, mry, 10)
    _fill_ellipse_rgba(buf, S, mcx, mcy, max(4, mrx - 3), max(4, mry - 3), 252)
    breach_w = max(5, _round_half_up_py(5.0 * s_ratio))
    breach_y0 = mcy + mry - _round_half_up_py(10.0 * s_ratio)
    breach_h = _round_half_up_py(18.0 * s_ratio)
    _fill_rect_rgba(buf, S, mcx - mrx // 2 - breach_w // 2, breach_y0, breach_w, breach_h, 252)

    # Enclosed '回' kanji box symmetrically centered at (mcx, mcy) inside broken bubble
    kh = _round_half_up_py(7.0 * s_ratio)
    kt = max(2, _round_half_up_py(2.0 * s_ratio))
    _fill_rect_rgba(buf, S, mcx - kh, mcy - kh, 2 * kh + 1, 2 * kh + 1, 10)
    _fill_rect_rgba(buf, S, mcx - kh + kt, mcy - kh + kt, 2 * (kh - kt) + 1, 2 * (kh - kt) + 1, 252)

    open_tx = float(mcx + _round_half_up_py(15.0 * s_ratio))
    open_ty = float(mcy)
    return buf, open_tx, open_ty, float(mcx), float(mcy)


class TestCavHintPanelWideLeakCircuitBreaker(unittest.TestCase):
    def test_kaggle_trainer_defines_and_wires_surgery_a_leak_guard(self) -> None:
        src_path = TOOLS_DIR / "kaggle_train_bubble_micro_unet.py"
        src = src_path.read_text(encoding="utf-8")
        tree = ast.parse(src, filename=str(src_path))
        fn_map = {n.name: n for n in tree.body if isinstance(n, ast.FunctionDef)}
        self.assertIn("_is_panel_wide_cavity_leak", fn_map)
        self.assertIn("compute_hybrid_cavity_tap_map", fn_map)

        # Verify Surgery A thresholds are locked inside _is_panel_wide_cavity_leak
        leak_src = ast.get_source_segment(src, fn_map["_is_panel_wide_cavity_leak"]) or ""
        for token in ("78", "55", "0.52", "38", "0.085", "0.055"):
            self.assertIn(token, leak_src, f"Missing Surgery A constant {token} in _is_panel_wide_cavity_leak")

        # Verify compute_hybrid_cavity_tap_map calls _is_panel_wide_cavity_leak in BOTH R8-a & final valid_cavity
        calls = [
            node
            for node in ast.walk(fn_map["compute_hybrid_cavity_tap_map"])
            if isinstance(node, ast.Call)
            and isinstance(node.func, ast.Name)
            and node.func.id == "_is_panel_wide_cavity_leak"
        ]
        self.assertGreaterEqual(len(calls), 2, f"Expected >=2 Surgery A calls (R8-a + Step 5), got {len(calls)}")

    def test_surgery_a_normal_golden_and_broken_corridor_exact_cpp_parity(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            lib = _compile_bubble_core_shared_lib(Path(td))

            def run_cpp_ch3(rgba: bytearray, S: int, tx: float, ty: float) -> List[float]:
                c_rgba = (ctypes.c_uint8 * len(rgba)).from_buffer_copy(rgba)
                c_out = (ctypes.c_float * (5 * S * S))()
                rc = lib.bubbleBuildMicroUNetInputRgbaV4(
                    c_rgba, S * 4, S, 5, ctypes.c_float(tx), ctypes.c_float(ty), 0, c_out
                )
                self.assertEqual(rc, 0, f"bubbleBuildMicroUNetInputRgbaV4 failed: rc={rc}")
                off = 3 * S * S
                return [float(c_out[off + i]) for i in range(S * S)]

            # 1. Normal closed oval bubble (S=256) -> valid_cavity=True, exact pixel-for-pixel C++ parity
            normal_rgba = _make_rgba_buf(256, 200)
            _fill_ellipse_rgba(normal_rgba, 256, 128, 128, 62, 54, 12)
            _fill_ellipse_rgba(normal_rgba, 256, 128, 128, 58, 50, 252)
            py_ch3, valid_c, cav_h, esc = _compute_hybrid_cavity_tap_map_pure_py(normal_rgba, 256, 128.0, 128.0)
            cpp_ch3 = run_cpp_ch3(normal_rgba, 256, 128.0, 128.0)
            self.assertTrue(valid_c)
            self.assertFalse(esc)
            self.assertEqual(cav_h[128 * 256 + 128], 1)
            self.assertEqual(cav_h[8 * 256 + 8], 0)
            max_diff_norm = max(abs(a - b) for a, b in zip(py_ch3, cpp_ch3))
            self.assertLess(max_diff_norm, 1e-6, f"Normal bubble C++/Py ch3 drift {max_diff_norm}")

            # 2. Existing golden analytic fixture (S=384) -> must NOT trip circuit breaker & exact C++ parity
            golden_rgba, gx_t, gy_t = _build_analytic_golden_rgba_py(384)
            py_g, valid_g, cav_g, _esc_g = _compute_hybrid_cavity_tap_map_pure_py(golden_rgba, 384, gx_t, gy_t)
            cpp_g = run_cpp_ch3(golden_rgba, 384, gx_t, gy_t)
            self.assertTrue(valid_g, "Golden analytic v4 bubble must NOT trigger Surgery A circuit breaker")
            self.assertEqual(cav_g[_round_half_up_py(gy_t) * 384 + _round_half_up_py(gx_t)], 1)
            self.assertEqual(cav_g[8 * 384 + 8], 0)
            max_diff_golden = max(abs(a - b) for a, b in zip(py_g, cpp_g))
            self.assertLess(max_diff_golden, 1e-6, f"Golden S=384 C++/Py ch3 drift {max_diff_golden}")

            # 3. Broken small bubble leaking into [14..S-15] panel corridor (S=256 & S=384) ->
            #    trips circuit breaker on BOTH open tap & R8-a '回' tap, distant corridor cav_hint == 0,
            #    and matches C++17 pixel-for-pixel (< 1e-6)!
            for S in (256, 384):
                corridor_rgba, open_tx, open_ty, kanji_tx, kanji_ty = _build_broken_corridor_rgba_py(S)
                far_idx = (S - 24) * S + (S - 24)

                # 3a. Open-cavity tap inside broken bubble -> panelWideLeak trips!
                py_lk, valid_lk, cav_lk, _ = _compute_hybrid_cavity_tap_map_pure_py(corridor_rgba, S, open_tx, open_ty)
                cpp_lk = run_cpp_ch3(corridor_rgba, S, open_tx, open_ty)
                self.assertFalse(valid_lk, f"S={S}: broken corridor open tap must trip panelWideLeak")
                self.assertEqual(cav_lk[far_idx], 0, f"S={S}: distant corridor must have cav_hint == 0")
                max_diff_lk = max(abs(a - b) for a, b in zip(py_lk, cpp_lk))
                self.assertLess(max_diff_lk, 1e-6, f"S={S} corridor open-tap C++/Py ch3 drift {max_diff_lk}")

                # 3b. Enclosed '回' kanji tap inside broken bubble -> R8-a must skip leaking corridor parent!
                py_rk, _valid_rk, cav_rk, esc_rk = _compute_hybrid_cavity_tap_map_pure_py(
                    corridor_rgba, S, kanji_tx, kanji_ty
                )
                cpp_rk = run_cpp_ch3(corridor_rgba, S, kanji_tx, kanji_ty)
                self.assertFalse(esc_rk, f"S={S}: R8-a must NOT escape into leaking panel corridor")
                self.assertEqual(cav_rk[far_idx], 0, f"S={S}: distant corridor must have cav_hint == 0 on R8-a tap")
                max_diff_rk = max(abs(a - b) for a, b in zip(py_rk, cpp_rk))
                self.assertLess(max_diff_rk, 1e-6, f"S={S} corridor R8-a C++/Py ch3 drift {max_diff_rk}")


def _make_color_circle_rgba(
    S: int,
    bg_rgb: Tuple[int, int, int],
    fg_rgb: Tuple[int, int, int],
    cx: int,
    cy: int,
    radius: int,
) -> bytearray:
    buf = bytearray(S * S * 4)
    br, bg, bb = bg_rgb
    fr, fg, fb = fg_rgb
    r2 = radius * radius
    for y in range(S):
        dy = y - cy
        dy2 = dy * dy
        row = y * S * 4
        for x in range(S):
            dx = x - cx
            p = row + x * 4
            if dx * dx + dy2 <= r2:
                buf[p] = fr
                buf[p + 1] = fg
                buf[p + 2] = fb
            else:
                buf[p] = br
                buf[p + 1] = bg
                buf[p + 2] = bb
            buf[p + 3] = 255
    return buf


class TestColorPageChromaBarrierParity(unittest.TestCase):
    def test_train_v4_wires_color_chroma_barrier_cpp_and_python_fallback(self) -> None:
        src_path = TOOLS_DIR / "train_bubble_v4.py"
        src = src_path.read_text(encoding="utf-8")
        self.assertIn("def _load_bubble_core_v4_cpp_lib(", src)
        self.assertIn("bubbleBuildMicroUNetInputRgbaV4", src)
        self.assertIn("def build_v4_input_5ch_rgba_py(", src)
        self.assertIn("def build_v4_input_5ch_rgba_cpp(", src)
        # Ensure build_v4_input_5ch calls bubbleBuildMicroUNetInputRgbaV4 and falls back to build_v4_input_5ch_rgba_py
        m = re.search(r"def build_v4_input_5ch\([\s\S]+?\n    def build_analytic_golden_input_v4\(", src)
        self.assertIsNotNone(m, "build_v4_input_5ch definition not found")
        body = m.group(0)
        self.assertIn("bubbleBuildMicroUNetInputRgbaV4", body)
        self.assertIn("ma_build_v4_input_rgb", body)
        self.assertIn("build_v4_input_5ch_rgba_py", body)
        self.assertNotIn("v3.compute_hybrid_cavity_tap_map", body)

    def test_bw_0_lsb_and_color_page_5ch_cpp_vs_python_parity(self) -> None:
        S = 256
        plane_n = S * S
        with tempfile.TemporaryDirectory() as td:
            td_path = Path(td)
            ref_lib = _compile_bubble_core_shared_lib(td_path)

            def run_ref_cpp(rgba: bytes, tx: float, ty: float, invert_luma: int = 0) -> List[float]:
                c_rgba = (ctypes.c_uint8 * len(rgba)).from_buffer_copy(rgba)
                c_out = (ctypes.c_float * (5 * plane_n))()
                rc = ref_lib.bubbleBuildMicroUNetInputRgbaV4(
                    c_rgba, S * 4, S, 5, ctypes.c_float(tx), ctypes.c_float(ty), invert_luma, c_out
                )
                self.assertEqual(rc, 0, f"bubbleBuildMicroUNetInputRgbaV4 failed: rc={rc}")
                return list(c_out)

            # 1. B&W page (P95(cMag) == 0 < 28, invert_luma=0 and 1):
            #    all 5 channels match real C++17 (< 1e-6), AND ch4 is 0-LSB identical to luma-only ch4!
            bw_rgba = _make_rgba_buf(S, 210)
            _fill_ellipse_rgba(bw_rgba, S, 128, 128, 60, 52, 12)
            _fill_ellipse_rgba(bw_rgba, S, 128, 128, 56, 48, 250)
            bw_bytes = bytes(bw_rgba)
            for inv in (0, 1):
                ref_5ch = run_ref_cpp(bw_bytes, 128.0, 128.0, invert_luma=inv)
                repo_cpp = v4.build_v4_input_5ch_rgba_cpp(
                    bw_bytes, S, 128.0, 128.0, in_channels=5, invert_luma=inv, prefer_repo_core=True, cache_dir=td_path
                )
                inline_cpp = v4.build_v4_input_5ch_rgba_cpp(
                    bw_bytes, S, 128.0, 128.0, in_channels=5, invert_luma=inv, prefer_repo_core=False, cache_dir=td_path
                )
                py_5ch = v4.build_v4_input_5ch_rgba_py(bw_bytes, S, 128.0, 128.0, in_channels=5, invert_luma=inv)
                self.assertIsNotNone(repo_cpp)
                self.assertIsNotNone(inline_cpp)
                assert repo_cpp is not None and inline_cpp is not None
                self.assertEqual(max(abs(a - b) for a, b in zip(ref_5ch, repo_cpp)), 0.0)
                self.assertLess(max(abs(a - b) for a, b in zip(ref_5ch, inline_cpp)), 1e-6)
                self.assertLess(max(abs(a - b) for a, b in zip(ref_5ch, py_5ch)), 1e-6)
                # Verify 0-LSB unchanged vs luma-only geodesic ch4
                luma_bw = bytes(
                    (255 - bw_bytes[i * 4]) if inv else bw_bytes[i * 4]
                    for i in range(plane_n)
                )
                luma_only_ch4 = v4.compute_corner_safe_geodesic_ch4_luma_cpp(
                    luma_bw, S, 128.0, 128.0, cache_dir=td_path
                )
                self.assertIsNotNone(luma_only_ch4)
                assert luma_only_ch4 is not None
                self.assertEqual(
                    ref_5ch[4 * plane_n : 5 * plane_n],
                    luma_only_ch4,
                    f"B&W inv={inv} ch4 must be 0-LSB identical to luma-only geodesic",
                )

            # 2. Isoluminant pastel color page (P95(cMag) >= 28):
            #    Pink (255,224,236) bubble (r=64) on sage (218,240,228) bg (BT.709 luma ~234 vs ~235, zero dark outline!).
            iso_bytes = bytes(_make_color_circle_rgba(S, (218, 240, 228), (255, 224, 236), 128, 128, 64))
            ref_iso = run_ref_cpp(iso_bytes, 128.0, 128.0, invert_luma=0)
            repo_iso = v4.build_v4_input_5ch_rgba_cpp(
                iso_bytes, S, 128.0, 128.0, in_channels=5, prefer_repo_core=True, cache_dir=td_path
            )
            inline_iso = v4.build_v4_input_5ch_rgba_cpp(
                iso_bytes, S, 128.0, 128.0, in_channels=5, prefer_repo_core=False, cache_dir=td_path
            )
            py_iso = v4.build_v4_input_5ch_rgba_py(iso_bytes, S, 128.0, 128.0, in_channels=5, invert_luma=0)
            self.assertIsNotNone(repo_iso)
            self.assertIsNotNone(inline_iso)
            assert repo_iso is not None and inline_iso is not None
            self.assertEqual(max(abs(a - b) for a, b in zip(ref_iso, repo_iso)), 0.0)
            for ch in range(5):
                sl = slice(ch * plane_n, (ch + 1) * plane_n)
                d_inline = max(abs(a - b) for a, b in zip(ref_iso[sl], inline_iso[sl]))
                d_py = max(abs(a - b) for a, b in zip(ref_iso[sl], py_iso[sl]))
                self.assertLess(d_inline, 1e-6, f"Isoluminant color ch{ch} inline C++ drift {d_inline}")
                self.assertLess(d_py, 1e-6, f"Isoluminant color ch{ch} pure-Python drift {d_py}")

            # Verify chroma barrier actually activates on isoluminant color page (matches host_bubble_detector_test.cpp):
            # ch3 boosts inside pink bubble vs outside, and ch4 drops sharply across the r=64 border vs luma-only geodesic!
            in_idx = 128 * S + 158
            just_in_idx = 128 * S + 184
            just_out_idx = 128 * S + 200
            out_idx = 128 * S + 220
            ch3_in = py_iso[3 * plane_n + in_idx]
            ch3_out = py_iso[3 * plane_n + out_idx]
            self.assertGreater(ch3_in - ch3_out, 0.35, f"Expected color ch3 cavity boost inside pink bubble ({ch3_in} vs {ch3_out})")
            iso_rgb = bytes(iso_bytes[i * 4 + c] for i in range(plane_n) for c in range(3))
            iso_luma = v4.rgb_bytes_to_bt709_luma_bytes(iso_rgb, S)
            iso_luma_ch4 = v4.compute_corner_safe_geodesic_ch4_luma_cpp(iso_luma, S, 128.0, 128.0, cache_dir=td_path)
            assert iso_luma_ch4 is not None
            luma_drop = iso_luma_ch4[just_in_idx] - iso_luma_ch4[just_out_idx]
            chroma_drop = py_iso[4 * plane_n + just_in_idx] - py_iso[4 * plane_n + just_out_idx]
            self.assertGreater(
                chroma_drop,
                luma_drop * 2.0,
                f"Expected sharp chromaWall geodesic drop across r=64 border (chroma={chroma_drop:.3f} vs luma={luma_drop:.3f})",
            )
            self.assertGreater(
                iso_luma_ch4[just_out_idx] - py_iso[4 * plane_n + just_out_idx],
                0.12,
                f"Expected chromaWall geodesic drop outside border (luma={iso_luma_ch4[just_out_idx]:.3f}, color={py_iso[4 * plane_n + just_out_idx]:.3f})",
            )

            # 3. Darker colored bubble (luma=185 < 192) on teal bg, both invert_luma=0 and 1
            dark_color = bytes(_make_color_circle_rgba(S, (120, 185, 210), (240, 175, 120), 128, 128, 50))
            for inv in (0, 1):
                ref_dc = run_ref_cpp(dark_color, 128.0, 128.0, invert_luma=inv)
                inline_dc = v4.build_v4_input_5ch_rgba_cpp(
                    dark_color, S, 128.0, 128.0, in_channels=5, invert_luma=inv, prefer_repo_core=False, cache_dir=td_path
                )
                py_dc = v4.build_v4_input_5ch_rgba_py(dark_color, S, 128.0, 128.0, in_channels=5, invert_luma=inv)
                assert inline_dc is not None
                self.assertLess(max(abs(a - b) for a, b in zip(ref_dc, inline_dc)), 1e-6)
                self.assertLess(max(abs(a - b) for a, b in zip(ref_dc, py_dc)), 1e-6)

            # 4. White bubble on bright colorful cyan background (!usedColorSimilarity branch: chromaWall still masks white[] & ch4)
            white_on_cyan = bytes(_make_color_circle_rgba(S, (80, 245, 245), (252, 252, 252), 128, 128, 50))
            ref_wc = run_ref_cpp(white_on_cyan, 128.0, 128.0, invert_luma=0)
            inline_wc = v4.build_v4_input_5ch_rgba_cpp(
                white_on_cyan, S, 128.0, 128.0, in_channels=5, prefer_repo_core=False, cache_dir=td_path
            )
            py_wc = v4.build_v4_input_5ch_rgba_py(white_on_cyan, S, 128.0, 128.0, in_channels=5, invert_luma=0)
            assert inline_wc is not None
            self.assertLess(max(abs(a - b) for a, b in zip(ref_wc, inline_wc)), 1e-6)
            self.assertLess(max(abs(a - b) for a, b in zip(ref_wc, py_wc)), 1e-6)
            # Inside white bubble gets cavity boost; bright cyan background outside does NOT leak cav_hint!
            self.assertGreater(py_wc[3 * plane_n + (128 * S + 145)] - py_wc[3 * plane_n + (128 * S + 210)], 0.35)


class TestTinyMHSAAndThreeGateAndGoldIsolation(unittest.TestCase):
    def test_2d_sincos_posembed_and_mhsa_invariants(self) -> None:
        pe16 = v4.build_2d_sincos_posembed_py(16, 16, 64)
        pe24 = v4.build_2d_sincos_posembed_py(24, 24, 64)
        self.assertEqual(len(pe16), 64)
        self.assertEqual(len(pe16[0]), 256)
        self.assertEqual(len(pe24[0]), 576)

        # Resolution invariance: (y=8, x=8) in 16x16 == (y=12, x=12) in 24x24 == physical (12.0, 12.0)
        pos16 = 8 * 16 + 8
        pos24 = 12 * 24 + 12
        for c in range(64):
            self.assertAlmostEqual(pe16[c][pos16], pe24[c][pos24], places=10)

        # Unit circle identity sin^2 + cos^2 == 1
        for k in range(16):
            self.assertAlmostEqual(pe24[k][pos24] ** 2 + pe24[16 + k][pos24] ** 2, 1.0, places=10)
            self.assertAlmostEqual(pe24[32 + k][pos24] ** 2 + pe24[48 + k][pos24] ** 2, 1.0, places=10)

        # Constant V across tokens must produce exact V output (softmax row sums == 1, V untouched by pe!)
        h, w, d_attn = 4, 4, 16
        n = h * w
        rng = random.Random(7)
        q_in = [[rng.uniform(-1.0, 1.0) for _ in range(n)] for _ in range(d_attn)]
        k_in = [[rng.uniform(-1.0, 1.0) for _ in range(n)] for _ in range(d_attn)]
        v_const = [[float(c) * 0.25 - 1.5 for _ in range(n)] for c in range(d_attn)]
        out = v4.ref_mhsa_attention_py(q_in, k_in, v_const, h, w, num_heads=4)
        for c in range(d_attn):
            for i in range(n):
                self.assertAlmostEqual(out[c][i], v_const[c][i], places=6)

    def test_three_gate_scalar_thresholds(self) -> None:
        ok = v4.evaluate_three_gate_scalars_py(900, 1000, 950, 1000, (0.98, 0.97, 0.965))
        self.assertTrue(ok["gate_a_pass"])
        self.assertTrue(ok["gate_b_pass"])

        low_iou = v4.evaluate_three_gate_scalars_py(810, 1000, 950, 1000, (0.98, 0.98, 0.98))
        self.assertFalse(low_iou["gate_a_pass"])

        shrink = v4.evaluate_three_gate_scalars_py(850, 1000, 770, 1000, (0.98, 0.98, 0.98))
        self.assertFalse(shrink["gate_a_pass"])

        bloat = v4.evaluate_three_gate_scalars_py(850, 1000, 1290, 1000, (0.98, 0.98, 0.98))
        self.assertFalse(bloat["gate_a_pass"])

        low_pw = v4.evaluate_three_gate_scalars_py(900, 1000, 950, 1000, (0.99, 0.98, 0.955))
        self.assertTrue(low_pw["gate_a_pass"])
        self.assertFalse(low_pw["gate_b_pass"])

    def test_gold_val_isolation_and_selection_score_ood_penalty(self) -> None:
        self.assertEqual(v4.GOLD_VAL_SEED, 20261214)
        self.assertEqual(sum(cnt for _, cnt in v4.GOLD_VAL_PROCEDURAL_QUOTAS), 120)

        train_books = [f"train_b{i}" for i in range(80)]
        val_scores = [(f"val_b{i % 7}/p{i:03d}.jpg", f"val_b{i % 7}", 0.5 + 0.01 * i, 4 + (i % 5)) for i in range(40)]
        pick1 = v4.select_gold_val_page_names_deterministic(val_scores, train_books, n_pages=16, seed=v4.GOLD_VAL_SEED)
        pick2 = v4.select_gold_val_page_names_deterministic(val_scores, train_books, n_pages=16, seed=v4.GOLD_VAL_SEED)
        self.assertEqual(len(pick1), 16)
        self.assertEqual(pick1, pick2)
        self.assertEqual(pick1[0], "val_b4/p039.jpg")

        # Attempting to pass a train book page into Gold Val MUST immediately fail closed!
        leaked_scores = val_scores + [("train_b0/leak.jpg", "train_b0", 9.99, 10)]
        with self.assertRaises(ValueError):
            v4.select_gold_val_page_names_deterministic(leaked_scores, train_books, n_pages=16)

        # Selection score hard penalty at val_neg_ood_stage3_fp_rate > 0.005
        s_clean = v4.compute_v4_selection_score(0.96, 0.93, 0.95, 0.95, 0.2, 0.01, 0.95, 0.0050)
        s_breach = v4.compute_v4_selection_score(0.96, 0.93, 0.95, 0.95, 0.2, 0.01, 0.95, 0.0051)
        self.assertGreater(s_clean - s_breach, 0.15)



class TestRedLinePrivacyHygiene(unittest.TestCase):
    def test_zero_private_paths_ips_ports_or_tokens_in_wave_files(self) -> None:
        owned = [
            TOOLS_DIR / "train_bubble_v4.py",
            Path(__file__).resolve(),
        ]
        # Construct forbidden patterns dynamically so this test itself never contains forbidden literals
        bad_patterns = [
            ("/" + "home" + "/" + "tal", "private home path"),
            ("192." + "168.", "LAN IP"),
            ("260" + "70", "private port"),
            (r"hf_[A-Za-z0-9]{20,}", "literal HF token"),
        ]
        for path in owned:
            txt = path.read_text(encoding="utf-8")
            for pat, desc in bad_patterns:
                if pat.startswith("hf_"):
                    m = re.search(pat, txt)
                    self.assertIsNone(m, f"Found {desc} in {path.name}")
                else:
                    self.assertNotIn(pat, txt, f"Found {desc} in {path.name}")


@unittest.skipUnless(v4.HAS_ML_DEPS, "PyTorch/OpenCV/NumPy ML deps not installed in this environment")
class TestPyTorchV4FullEndToEnd(unittest.TestCase):
    def test_bubble_v4_qat_export_reload_and_drift(self) -> None:
        import numpy as np
        import torch

        torch.manual_seed(42)
        spec = v4.Arch4Spec(input_size=256)
        model = v4.BubbleMicroUNetV4(spec)
        model.train()
        model.enable_qat(True)

        x = torch.randn(2, 5, 64, 64)
        logits, aux = model(x, return_aux=True)
        self.assertEqual(tuple(logits.shape), (2, 3, 64, 64))
        self.assertEqual(tuple(aux.shape), (2, 1, 64, 64))
        loss = (logits ** 2).mean() + (aux ** 2).mean()
        loss.backward()
        self.assertIsNotNone(model.enc0_conv.weight.grad)
        self.assertIsNotNone(model.mhsa.qkv.weight.grad)
        self.assertIsNotNone(model.mhsa.proj.weight.grad)
        self.assertIsNotNone(model.head.weight.grad)

        with tempfile.TemporaryDirectory() as td:
            out_m = Path(td) / v4.MABM_V4_FILENAME
            out_g = Path(td) / "manga-bubble-mask-golden.json"
            info = v4.export_mabm_v4_and_golden(model, out_m, out_g, assert_max_drift=0.015)
            self.assertEqual(info["mabm_bytes"], 588078)
            self.assertLess(info["w8a32_max_abs_drift_vs_qat"], 0.015)
            self.assertLess(info["w8a32_overall_mean_abs_drift"], 0.005)

            # Verify LoadedMabmV4Module matches run_mabm_v4_disk_reference_forward closely
            inp5, _ = v4.build_analytic_golden_input_v4(spec.input_size, spec.in_channels)
            p_ref = v4.run_mabm_v4_disk_reference_forward(out_m, inp5)
            mod = v4.LoadedMabmV4Module(out_m).eval()
            with torch.no_grad():
                p_mod = torch.sigmoid(mod(torch.from_numpy(inp5[None])))[0].numpy()
            self.assertLess(float(np.max(np.abs(p_ref - p_mod))), 1e-4)

    def test_three_gate_numpy_filter_and_distill_cache_roundtrip(self) -> None:
        import numpy as np

        S = 64
        gc = np.zeros((S, S), dtype=np.uint8)
        gc[12:52, 12:52] = 1
        txt_core = np.zeros((S, S), dtype=np.uint8)
        txt_core[26:36, 26:36] = 1
        luma = np.full((S, S), 250, dtype=np.uint8)
        luma[12, 12:52] = 10  # real dark top border
        page_neck = np.zeros((S, S), dtype=np.uint8)
        page_neck[12:52, 51:54] = 1

        # Case 1: Gate-A pass + Gate-B partial pixel disagreement + Gate-C kanji hole & inkless rim
        p3 = np.zeros((3, 3, S, S), dtype=np.float32)
        p3[:, 0, 12:52, 12:52] = 0.95
        p3[:, 0, 28:32, 28:32] = 0.10  # hallucinated kanji hole inside text_core
        p3[0, 0, 15, 15] = 0.95
        p3[1, 0, 15, 15] = 0.55  # spread=0.40 > 0.25 -> weight 51/255
        p3[:, 1, 12, 16:40] = 0.85  # real rim near dark border (must survive!)
        p3[:, 1, 40, 40] = 0.85  # inkless rim far from dark gradient (must be suppressed!)

        packed, info = v4.apply_three_gate_filter(p3, gc, txt_core, luma, page_neck)
        self.assertTrue(info["gate_a_pass"])
        self.assertEqual(int(packed[3, 15, 15]), 51)
        self.assertGreaterEqual(int(packed[0, 30, 30]), 240)  # hole filled
        self.assertGreaterEqual(int(packed[1, 12, 25]), 200)  # real rim preserved
        self.assertEqual(int(packed[1, 40, 40]), 0)  # inkless rim suppressed
        self.assertEqual(int(packed[2, 30, 52]), 255)  # page_real_neck merged

        # Case 2: Gate-A failure falls back to G_coarse with ±3px band ignore_mask (weight=0)
        p3_bad = np.zeros((3, 3, S, S), dtype=np.float32)
        p3_bad[:, 0, 0:10, 0:10] = 0.95
        packed_bad, info_bad = v4.apply_three_gate_filter(p3_bad, gc, txt_core, luma, page_neck)
        self.assertFalse(info_bad["gate_a_pass"])
        self.assertEqual(int(packed_bad[3, 12, 30]), 0)
        self.assertEqual(int(packed_bad[3, 30, 30]), 255)

        # Indexed zlib cache roundtrip
        with tempfile.TemporaryDirectory() as td:
            cdir = Path(td)
            wr = v4.DistillCacheWriter(cdir, size=S, count=2)
            wr.write_entry(0, packed, 10, 20, 100, 3)
            wr.write_entry(1, packed_bad, 30, 40, 120, 0)
            wr.close()
            rd = v4.DistillCacheReader(cdir, size=S)
            a0, rx0, ry0, sp0, fl0 = rd.read_entry(0)
            self.assertEqual((rx0, ry0, sp0, fl0), (10, 20, 100, 3))
            self.assertTrue(np.array_equal(a0, packed))
            rd.close()

    def test_stage3_neck_wall_semantic_barrier_cut(self) -> None:
        import numpy as np

        S = 64
        prob_st = np.zeros((S, S), dtype=np.float32)
        prob_st[10:34, 10:34] = 0.92  # bubble A (tapped)
        prob_st[30:54, 30:54] = 0.92  # bubble B (touching diagonally!)
        prob_neck = np.zeros((S, S), dtype=np.float32)
        for k in range(20, 44):
            y = 63 - k
            if 0 <= y < S:
                prob_neck[y, k] = 0.90  # semantic wall between A and B

        cut_bin, _ = v4.apply_stage3_neck_wall_cut(prob_st, prob_neck, 18.0, 18.0)
        self.assertEqual(int(cut_bin[18, 18]), 1)
        self.assertEqual(int(cut_bin[45, 45]), 0)

        # Open-white conjoined (prob_neck == 0) must remain completely connected!
        no_cut_bin, _ = v4.apply_stage3_neck_wall_cut(prob_st, np.zeros_like(prob_neck), 18.0, 18.0)
        self.assertEqual(int(no_cut_bin[18, 18]), 1)
        self.assertEqual(int(no_cut_bin[45, 45]), 1)

    def test_v3_compute_hybrid_cavity_tap_map_surgery_a_cpp_parity(self) -> None:
        import numpy as np
        import kaggle_train_bubble_micro_unet as v3

        v3.verify_hybrid_cavity_ch4_unit(256)
        v3.verify_hybrid_cavity_ch4_unit(384)
        with tempfile.TemporaryDirectory() as td:
            lib = _compile_bubble_core_shared_lib(Path(td))
            for S in (256, 384):
                corridor_rgba, open_tx, open_ty, kanji_tx, kanji_ty = _build_broken_corridor_rgba_py(S)
                rgb_np = np.frombuffer(corridor_rgba, dtype=np.uint8).reshape(S, S, 4)[:, :, :3].copy()
                for tx, ty, check_no_valid in ((open_tx, open_ty, True), (kanji_tx, kanji_ty, False)):
                    ch3_py, valid_c, cav_h, _cx, _cy, esc = v3.compute_hybrid_cavity_tap_map(
                        rgb_np, tx, ty, return_debug=True
                    )
                    if check_no_valid:
                        self.assertFalse(valid_c)
                    else:
                        self.assertFalse(esc)
                    self.assertEqual(int(cav_h[S - 24, S - 24]), 0)
                    c_rgba = (ctypes.c_uint8 * len(corridor_rgba)).from_buffer_copy(corridor_rgba)
                    c_out = (ctypes.c_float * (5 * S * S))()
                    rc = lib.bubbleBuildMicroUNetInputRgbaV4(
                        c_rgba, S * 4, S, 5, ctypes.c_float(tx), ctypes.c_float(ty), 0, c_out
                    )
                    self.assertEqual(rc, 0)
                    cpp_ch3 = np.ctypeslib.as_array(c_out)[3 * S * S : 4 * S * S].reshape(S, S)
                    max_diff = float(np.max(np.abs(ch3_py - cpp_ch3)))
                    self.assertLess(max_diff, 1e-6, f"S={S} direct v3 vs C++17 drift {max_diff}")


if __name__ == "__main__":
    unittest.main()
