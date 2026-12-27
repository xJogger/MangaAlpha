"""Unit tests for Android real-bubble prechecks, corpus matrix planning, and CLI validation."""

from __future__ import annotations

import json
import os
from pathlib import Path
import struct
import tempfile
import unittest
from zipfile import ZIP_STORED, ZipFile
import zlib

from android_harness import real_bubble_runner, smoke_runner
from android_harness.png_io import encode_png_rgb
from android_harness.real_bubble_runner import (
    MIN_MEMTOTAL_KB,
    REQUIRED_MABM_ASSET,
    check_corpus_presence,
    compute_arch4_expected_layout,
    compute_arch5_expected_layout,
    load_corpus_and_plan_cbz,
    map_normalized_to_screen,
    select_execution_matrix,
    validate_apk_precheck,
    validate_emulator_ram,
    validate_mabm_v4_384,
)
from android_harness.server_fixture import resolve_git_short_commit


def _make_synthetic_mabm_v4(
    *,
    arch_id: int = 4,
    input_size: int = 384,
    corrupt_crc: bool = False,
) -> bytes:
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = 8, 8, 8, 8, 8, 1, 8, 3
    in_ch, d_attn, num_heads, quant_mode = 5, 16, 4, 1
    w, b, exp_scales, _ = compute_arch4_expected_layout(
        c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
    )
    payload = bytes(exp_scales * 2 + w * 1 + b * 4)
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    if corrupt_crc:
        crc ^= 0x1
    header = bytearray(64)
    header[0:4] = b"MABM"
    struct.pack_into("<6I", header, 4, 2, arch_id, input_size, w, b, crc)
    struct.pack_into("<8H", header, 28, c0, c1, c2, c3, cb, n_bot, cr, out_ch)
    struct.pack_into("<4H", header, 44, in_ch, d_attn, num_heads, quant_mode)
    struct.pack_into("<I", header, 52, exp_scales)
    return bytes(header) + payload


def _make_synthetic_mabm_v5(
    *,
    input_size: int = 384,
    c0: int = 20,
    c1: int = 36,
    c2: int = 80,
    c3: int = 176,
    cb: int = 400,
    n_bot: int = 4,
    cr: int = 24,
    out_ch: int = 3,
    in_ch: int = 5,
    d_attn: int = 96,
    num_heads: int = 4,
    quant_mode: int = 2,
    corrupt_crc: bool = False,
    reserved_nonzero: bool = False,
    weight_delta: int = 0,
    inject_int8_min: bool = False,
) -> bytes:
    w, b, exp_scales, _ = compute_arch5_expected_layout(
        c0, c1, c2, c3, cb, n_bot, cr, out_ch, in_ch, d_attn, quant_mode
    )
    payload = bytearray(exp_scales * 2 + w + b * 4)
    if inject_int8_min:
        payload[exp_scales * 2] = 0x80
    crc = zlib.crc32(payload) & 0xFFFFFFFF
    if corrupt_crc:
        crc ^= 0x1
    header = bytearray(64)
    header[0:4] = b"MABM"
    struct.pack_into("<6I", header, 4, 2, 5, input_size, w + weight_delta, b, crc)
    struct.pack_into("<8H", header, 28, c0, c1, c2, c3, cb, n_bot, cr, out_ch)
    struct.pack_into("<4H", header, 44, in_ch, d_attn, num_heads, quant_mode)
    struct.pack_into("<I", header, 52, exp_scales)
    if reserved_nonzero:
        header[63] = 1
    return bytes(header) + bytes(payload)


def _make_synthetic_png_bytes(width: int, height: int, seed: int = 1) -> bytes:
    rgb = bytearray(width * height * 3)
    for y in range(height):
        for x in range(width):
            off = (y * width + x) * 3
            if ((x // 24) + (y // 24) + seed) % 2 == 0:
                rgb[off] = 240
                rgb[off + 1] = 240
                rgb[off + 2] = 240
            else:
                rgb[off] = (30 + seed * 17) & 0xFF
                rgb[off + 1] = (40 + seed * 29) & 0xFF
                rgb[off + 2] = (50 + seed * 41) & 0xFF
    return encode_png_rgb(width, height, rgb)


class RealBubbleHarnessTests(unittest.TestCase):
    def test_apk_precheck_accepts_dual_abi_x86_64_and_rejects_arm64_only_or_bad_mabm(self) -> None:
        valid_mabm = _make_synthetic_mabm_v4(arch_id=4, input_size=384)
        with tempfile.TemporaryDirectory(prefix="ma-rb-apk-test-") as td:
            root = Path(td)

            good_apk = root / "app-standard-debug.apk"
            with ZipFile(good_apk, "w", compression=ZIP_STORED) as zf:
                zf.writestr("lib/arm64-v8a/libmangaresample.so", b"\x7fELFarm64")
                zf.writestr("lib/arm64-v8a/libgojni.so", b"\x7fELFarm64go")
                zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
            info = validate_apk_precheck(good_apk)
            self.assertIn("x86_64", info["abis"])
            self.assertEqual(info["mabm"]["arch"], 4)
            self.assertEqual(info["mabm"]["inputSize"], 384)

            arm64_apk = root / "mangaalpha-arm64.apk"
            with ZipFile(arm64_apk, "w", compression=ZIP_STORED) as zf:
                zf.writestr("lib/arm64-v8a/libmangaresample.so", b"\x7fELFarm64")
                zf.writestr("lib/arm64-v8a/libgojni.so", b"\x7fELFarm64go")
                zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
            with self.assertRaises(RuntimeError) as ctx:
                validate_apk_precheck(arm64_apk)
            self.assertIn(":app:assembleStandardDebug", str(ctx.exception))
            self.assertIn("严禁对 x86_64 KVM 模拟器传入纯 ARM64 包", str(ctx.exception))

            partial_apk = root / "partial-x86.apk"
            with ZipFile(partial_apk, "w", compression=ZIP_STORED) as zf:
                zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                zf.writestr(REQUIRED_MABM_ASSET, valid_mabm)
            with self.assertRaises(RuntimeError) as ctx2:
                validate_apk_precheck(partial_apk)
            self.assertIn("lib/x86_64/libgojni.so", str(ctx2.exception))

            no_mabm_apk = root / "no-mabm.apk"
            with ZipFile(no_mabm_apk, "w", compression=ZIP_STORED) as zf:
                zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
            with self.assertRaises(RuntimeError) as ctx3:
                validate_apk_precheck(no_mabm_apk)
            self.assertIn(REQUIRED_MABM_ASSET, str(ctx3.exception))

            for label, bad_blob in (
                ("wrong_size_256", _make_synthetic_mabm_v4(arch_id=4, input_size=256)),
                ("wrong_arch_3", _make_synthetic_mabm_v4(arch_id=3, input_size=384)),
                ("corrupt_crc", _make_synthetic_mabm_v4(arch_id=4, input_size=384, corrupt_crc=True)),
            ):
                with self.subTest(case=label):
                    bad_apk = root / f"{label}.apk"
                    with ZipFile(bad_apk, "w", compression=ZIP_STORED) as zf:
                        zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                        zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                        zf.writestr(REQUIRED_MABM_ASSET, bad_blob)
                    with self.assertRaises(RuntimeError):
                        validate_apk_precheck(bad_apk)

    def test_mabm_validator_supports_arch5_quant_modes_and_rejects_bad_payloads(self) -> None:
        # Exact StripDW delta vs arch=4 on matching %4 channels: +30*(c1+c2) weights, +2*(c1+c2) biases/scales.
        w4, b4, s4, _ = compute_arch4_expected_layout(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 1)
        w5, b5, s5, _ = compute_arch5_expected_layout(20, 36, 80, 176, 400, 4, 24, 3, 5, 96, 2)
        self.assertEqual(w5, w4 + 30 * (36 + 80))
        self.assertEqual(b5, b4 + 2 * (36 + 80))
        self.assertEqual(s5, b5)

        for label, blob, exp_q in (
            ("arch5_unified_q2", _make_synthetic_mabm_v5(quant_mode=2), 2),
            ("arch5_even22_q2", _make_synthetic_mabm_v5(c0=22, c1=40, c2=92, c3=208, cb=480, quant_mode=2), 2),
            ("arch5_unified_q1", _make_synthetic_mabm_v5(quant_mode=1), 1),
        ):
            with self.subTest(case=label):
                parsed = validate_mabm_v4_384(blob, label)
                self.assertEqual(parsed["arch"], 5)
                self.assertEqual(parsed["inputSize"], 384)
                self.assertEqual(parsed["quantMode"], exp_q)

        with tempfile.TemporaryDirectory(prefix="ma-rb-apk-v5-test-") as td:
            apk_v5 = Path(td) / "app-standard-v5.apk"
            with ZipFile(apk_v5, "w", compression=ZIP_STORED) as zf:
                zf.writestr("lib/x86_64/libmangaresample.so", b"\x7fELFx86_64")
                zf.writestr("lib/x86_64/libgojni.so", b"\x7fELFx86_64go")
                zf.writestr(REQUIRED_MABM_ASSET, _make_synthetic_mabm_v5(c0=22, quant_mode=2))
            info_v5 = validate_apk_precheck(apk_v5)
            self.assertEqual(info_v5["mabm"]["arch"], 5)
            self.assertEqual(info_v5["mabm"]["quantMode"], 2)

        for label, bad_blob in (
            ("arch5_wrong_size_320", _make_synthetic_mabm_v5(input_size=320)),
            ("arch5_invalid_q0", _make_synthetic_mabm_v5(quant_mode=0)),
            ("arch5_invalid_q3", _make_synthetic_mabm_v5(quant_mode=3)),
            ("arch5_odd_c0", _make_synthetic_mabm_v5(c0=21)),
            ("arch5_reserved_nonzero", _make_synthetic_mabm_v5(reserved_nonzero=True)),
            ("arch5_bad_weight_count", _make_synthetic_mabm_v5(weight_delta=-1)),
            ("arch5_bad_crc", _make_synthetic_mabm_v5(corrupt_crc=True)),
            ("arch5_w8a8_int8_min", _make_synthetic_mabm_v5(quant_mode=2, inject_int8_min=True)),
        ):
            with self.subTest(case=label):
                with self.assertRaises(RuntimeError):
                    validate_mabm_v4_384(bad_blob, label)

    def test_emulator_ram_precheck_threshold(self) -> None:
        ok_4352 = validate_emulator_ram("MemTotal:        4456448 kB\nMemFree:         2000000 kB\n")
        self.assertEqual(ok_4352["memTotalKb"], 4456448)

        ok_exact = validate_emulator_ram(f"MemTotal: {MIN_MEMTOTAL_KB} kB\n")
        self.assertEqual(ok_exact["memTotalKb"], MIN_MEMTOTAL_KB)

        with self.assertRaises(RuntimeError) as low_ctx:
            validate_emulator_ram(f"MemTotal: {MIN_MEMTOTAL_KB - 1} kB\n")
        self.assertIn("ANDROID_EMU_WRAPPER", str(low_ctx.exception))
        self.assertIn("--api 34 --memory 4352 --cores 4", str(low_ctx.exception))

        with self.assertRaises(RuntimeError) as two_gb_ctx:
            validate_emulator_ram("MemTotal:        2097152 kB\n")
        self.assertIn("4GB", str(two_gb_ctx.exception))

        with self.assertRaises(RuntimeError):
            validate_emulator_ram("MemTotal:        4456448 kB\n", low_ram_prop="true")

        with self.assertRaises(RuntimeError):
            validate_emulator_ram("MemFree: 1234 kB\n")

    def test_corpus_presence_skip_vs_require(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-rb-corpus-check-") as td:
            missing_dir = Path(td) / "does-not-exist"
            present, msg = check_corpus_presence(missing_dir, require_corpus=False)
            self.assertFalse(present)
            self.assertIn("[SKIP]", msg)

            with self.assertRaises(RuntimeError):
                check_corpus_presence(missing_dir, require_corpus=True)

            empty_dir = Path(td) / "empty-dir"
            empty_dir.mkdir()
            present2, msg2 = check_corpus_presence(empty_dir, require_corpus=False)
            self.assertFalse(present2)
            self.assertIn("[SKIP]", msg2)
            with self.assertRaises(RuntimeError):
                check_corpus_presence(empty_dir, require_corpus=True)

            (empty_dir / "manifest.json").write_text("{}", encoding="utf-8")
            present3, _ = check_corpus_presence(empty_dir, require_corpus=True)
            self.assertTrue(present3)

    def test_manifest_cbz_assembly_and_dual_mode_execution_matrix(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-rb-manifest-test-") as td:
            corpus = Path(td) / "corpus"
            pages_dir = corpus / "pages"
            pages_dir.mkdir(parents=True)
            page_specs = [
                ("book_a_p001", 800, 1200, "broken_small", 0.18, 0.28),
                ("book_a_p002", 800, 1200, "half_burst", 0.50, 0.42),
                ("book_b_p003", 900, 1200, "urchin_360", 0.52, 0.55),
                ("book_b_p004", 800, 1200, "dark_night", 0.80, 0.35),
                ("book_c_p005", 800, 1200, "shojo_thin_hair", 0.45, 0.62),
                ("book_c_p020", 800, 1200, None, None, None),
            ]
            pos_cases = []
            for idx, (stem, w, h, proto, nx, ny) in enumerate(page_specs, start=1):
                (pages_dir / f"{stem}.png").write_bytes(_make_synthetic_png_bytes(w, h, seed=idx))
                if proto is not None:
                    pos_cases.append({
                        "id": f"case_{proto}",
                        "page": stem,
                        "prototype": proto,
                        "nx": nx,
                        "ny": ny,
                    })
            manifest = {
                "positiveCases": pos_cases,
                "negativeCases": [
                    {"id": "blank_woods_4a", "page": "book_c_p020", "nx": 0.48, "ny": 0.64}
                ],
            }
            (corpus / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")

            cbz_path = Path(td) / "RealBubbleTest.cbz"
            packaged = load_corpus_and_plan_cbz(corpus, cbz_path)
            self.assertEqual(packaged["pageCount"], 6)
            self.assertTrue(cbz_path.is_file())
            self.assertIn("book_c_p020", packaged["pageMap"])

            # Verify explicit androidSelectedPages honors ordering and still retains blank page.
            manifest["androidSelectedPages"] = ["book_b_p004", "book_a_p001", "book_a_p002"]
            (corpus / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
            packaged_sel = load_corpus_and_plan_cbz(corpus, Path(td) / "Selected.cbz")
            self.assertEqual(packaged_sel["pageMap"]["book_b_p004"]["pageIndex"], 1)
            self.assertEqual(packaged_sel["pageMap"]["book_a_p001"]["pageIndex"], 2)
            self.assertIn("book_c_p020", packaged_sel["pageMap"])

            vp = (0, 60, 1080, 2340)
            pt = map_normalized_to_screen(0.5, 0.5, 800, 1200, vp)
            self.assertEqual((pt["x"], pt["y"]), (540, 1200))
            self.assertEqual(pt["zone"], "center")

            matrix = select_execution_matrix(packaged, vp)
            self.assertEqual(len(matrix["prototypeCases"]), 5)
            self.assertEqual(matrix["blankCase"]["id"], "blank_woods_4a")
            self.assertEqual(matrix["edgeCase"]["screen"]["zone"], "left_edge")
            self.assertEqual(matrix["centerCase"]["screen"]["zone"], "center")

    def test_resolve_git_short_commit_priority(self) -> None:
        prev_env = os.environ.get("MA_GIT_COMMIT_SHA")
        try:
            with tempfile.TemporaryDirectory(prefix="ma-nogit-android-") as td:
                nogit = Path(td)
                os.environ["MA_GIT_COMMIT_SHA"] = "env5678"
                self.assertEqual(resolve_git_short_commit(nogit, "cli1234"), "cli1234")
                self.assertEqual(resolve_git_short_commit(nogit, ""), "env5678")
                os.environ.pop("MA_GIT_COMMIT_SHA", None)
                self.assertEqual(resolve_git_short_commit(nogit, ""), "unknown")
        finally:
            if prev_env is None:
                os.environ.pop("MA_GIT_COMMIT_SHA", None)
            else:
                os.environ["MA_GIT_COMMIT_SHA"] = prev_env

    def test_cli_argument_validation_and_missing_corpus_behavior(self) -> None:
        # Smoke runner: missing required args -> exit 2, invalid flavor -> exit 2, missing APK -> exit 1
        self.assertEqual(smoke_runner.main([]), 2)
        self.assertEqual(
            smoke_runner.main(["--apk", "/nonexistent.apk", "--flavor", "bogus", "--out-dir", "/tmp/out"]),
            2,
        )
        self.assertEqual(
            smoke_runner.main(["--apk", "/nonexistent.apk", "--flavor", "eink", "--out-dir", "/tmp/out"]),
            1,
        )

        # Real-bubble runner: missing corpus skips cleanly (exit 0 + summary JSON), --require-corpus fails (exit 1)
        with tempfile.TemporaryDirectory(prefix="ma-rb-cli-test-") as td:
            root = Path(td)
            missing_corpus = root / "no-corpus"
            out_skip = root / "out-skip"
            rc_skip = real_bubble_runner.main([
                "--corpus-dir",
                str(missing_corpus),
                "--out-dir",
                str(out_skip),
                "--commit-sha",
                "deadbee",
            ])
            self.assertEqual(rc_skip, 0)
            summary = json.loads((out_skip / "android_real_bubble_summary.json").read_text(encoding="utf-8"))
            self.assertEqual(summary["status"], "skipped")
            self.assertEqual(summary["commit"], "deadbee")
            self.assertEqual(summary["reason"], "corpus_missing")

            out_req = root / "out-req"
            rc_req = real_bubble_runner.main([
                "--corpus-dir",
                str(missing_corpus),
                "--require-corpus",
                "--out-dir",
                str(out_req),
                "--commit-sha",
                "deadbee",
            ])
            self.assertEqual(rc_req, 1)
            fail_summary = json.loads((out_req / "android_real_bubble_summary.json").read_text(encoding="utf-8"))
            self.assertEqual(fail_summary["status"], "failed")


if __name__ == "__main__":
    unittest.main()
