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

import json
import math
import random
import re
import struct
import sys
import tempfile
import time
import unittest
import zlib
from pathlib import Path
from typing import Any, Dict, List, Tuple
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
            # Main channels must be multiples of 4 in [8, 512]
            {"c0": 4},
            {"c0": 10},
            {"c0": 18},
            {"c0": 516},
            {"c1": 6},
            {"c2": 14},
            {"c3": 520},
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
        for bad_csv in ("4,32,64,128,320", "10,32,64,128,320", "20,32,64,128,516", "20,32,64,128"):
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


if __name__ == "__main__":
    unittest.main()
