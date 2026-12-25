"""Comprehensive unit tests for 5A Real-Manga Bubble Ratchet Baseline Engine (WP5)."""

from __future__ import annotations

import importlib.util
import io
import json
import math
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
LIB_DIR = REPO_ROOT / "scripts" / "lib"
if str(LIB_DIR) not in sys.path:
    sys.path.insert(0, str(LIB_DIR))

import real_bubble_ratchet as rbr  # noqa: E402


def _make_web_report(
    *,
    browser: str = "chromium",
    positive_results: list[dict] | None = None,
    conflicts_checks: dict | None = None,
    conflicts_skipped: bool = False,
    same_page_refetches: int = 0,
    wasm_fetches: int = 1,
    model_fetches: int = 1,
    page_errors: list[str] | None = None,
) -> dict:
    checks = conflicts_checks if conflicts_checks is not None else {
        "C1": {"passed": True, "details": []},
        "C2": {"passed": True, "details": []},
        "C3": {"passed": True, "details": []},
        "C4": {"passed": True, "details": [{"caseId": "neg_blank_1", "zone": "center", "popupOpened": False, "samePageRefetches": 0, "passed": True}]},
        "C5": {"passed": True, "details": []},
        "C6": {"passed": True, "details": [{"caseId": "neg_hair_1", "zone": "center", "longPress": {"fakePopupOpened": False, "samePageRefetches": 0, "passed": True}, "rightClick": {"fakePopupOpened": False, "samePageRefetches": 0, "passed": True}, "passed": True}]},
    }
    return {
        "schemaVersion": 1,
        "browser": browser,
        "commit": "abc1234",
        "samePageRefetches": same_page_refetches,
        "wasmFetches": wasm_fetches,
        "modelFetches": model_fetches,
        "pageErrors": list(page_errors or []),
        "positiveResults": list(positive_results or []),
        "conflicts": {
            "skipped": conflicts_skipped,
            "passed": all(bool(v.get("passed", True)) for v in checks.values()),
            "checks": checks,
        },
    }


def _make_pos_case(
    case_id: str,
    *,
    tap_opened: bool = True,
    lp_opened: bool = True,
    tap_core: float = 0.92,
    lp_core: float = 0.90,
    tap_area: float = 0.08,
    lp_area: float = 0.08,
    max_area: float = 0.28,
    consistency_fail: bool = False,
    area_dev: float = 0.05,
    aspect_dev: float = 0.04,
) -> dict:
    tap_failures = []
    if not tap_opened:
        tap_failures.append("sticker timeout")
    elif tap_core < 0.60:
        tap_failures.append(f"hollowCoreRatio {tap_core:.3f} < 0.60")
    if tap_opened and tap_area > max_area:
        tap_failures.append(f"pageAreaRatio {tap_area:.4f} > limit {max_area:.4f}")

    lp_failures = []
    if not lp_opened:
        lp_failures.append("sticker timeout")
    elif lp_core < 0.60:
        lp_failures.append(f"hollowCoreRatio {lp_core:.3f} < 0.60")
    if lp_opened and lp_area > max_area:
        lp_failures.append(f"pageAreaRatio {lp_area:.4f} > limit {max_area:.4f}")

    all_failures = [f"tap: {x}" for x in tap_failures] + [f"lp: {x}" for x in lp_failures]
    if consistency_fail:
        all_failures.append(f"tap vs lp split: dA={area_dev*100:.1f}%, dAR={aspect_dev*100:.1f}% > 30%")

    return {
        "id": case_id,
        "archetype": "broken_small",
        "zone": "center",
        "maxPageAreaRatio": max_area,
        "passed": len(all_failures) == 0,
        "consistencyWarn": False,
        "consistencyFail": consistency_fail,
        "tapVsLongPressAreaDev": area_dev if (tap_opened and lp_opened) else None,
        "tapVsLongPressAspectDev": aspect_dev if (tap_opened and lp_opened) else None,
        "tap": {
            "opened": tap_opened,
            "passed": len(tap_failures) == 0,
            "coreOpaqueRatio": tap_core if tap_opened else None,
            "pageAreaRatio": tap_area if tap_opened else None,
            "centerMaxAlpha": 255 if tap_opened else None,
            "corners": [0, 0, 0, 0] if tap_opened else None,
            "failures": tap_failures,
        },
        "longPress": {
            "opened": lp_opened,
            "passed": len(lp_failures) == 0,
            "coreOpaqueRatio": lp_core if lp_opened else None,
            "pageAreaRatio": lp_area if lp_opened else None,
            "centerMaxAlpha": 255 if lp_opened else None,
            "corners": [0, 0, 0, 0] if lp_opened else None,
            "failures": lp_failures,
        },
        "failures": all_failures,
    }


def _make_android_summary(
    *,
    status: str = "passed",
    proto_results: list[dict] | None = None,
    mode_a_cases: list[dict] | None = None,
    logcat: dict | None = None,
    error: str = "",
) -> dict:
    out: dict = {
        "status": status,
        "commit": "abc1234",
        "logcat": logcat or {"totalLines": 100},
        "modeA": {
            "cases": mode_a_cases if mode_a_cases is not None else [{"caseId": "case_edge_1", "passed": True}],
            "blankLongPress": {"caseId": "blank_woods_4a", "passed": True},
        },
        "modeB": {
            "gestureReturn": {"centerTapOpenedChrome": True},
            "prototypes": proto_results if proto_results is not None else [{"caseId": "proto_1", "passed": True}],
            "classicCardControlBar": {"caseId": "proto_1", "passed": True},
            "blankWoodsLongPress": {"caseId": "blank_woods_4a", "falseStickerCount": 0, "pageActionsMenuOpened": True, "passed": True},
            "failures": [p.get("error", "") for p in (proto_results or []) if not p.get("passed", True)],
        },
    }
    if error:
        out["error"] = error
    return out


class RealBubbleRatchetTests(unittest.TestCase):
    def test_zero_tolerance_categories_hard_rejected_in_known_limitations_config(self) -> None:
        forbidden_cases = [
            ("web", "chromium", "__global__", "runtime", "page_error"),
            ("web", "chromium", "case_1", "tap", "worker_crash"),
            ("android", "kvm", "__runtime__", "runtime", "android_crash"),
            ("android", "kvm", "__runtime__", "runtime", "android_fatal"),
            ("android", "kvm", "__runtime__", "runtime", "android_anr"),
            ("web", "chromium", "__global__", "network", "same_page_refetch"),
            ("web", "chromium", "__global__", "network", "static_asset_refetch"),
            ("web", "chromium", "C1", "C1", "conflict_c1"),
            ("web", "chromium", "C2", "C2", "conflict_c2"),
            ("web", "chromium", "C3", "C3", "conflict_c3"),
            ("web", "chromium", "C5", "C5", "conflict_c5"),
            ("web", "chromium", "neg_1", "C4", "menu_conflict"),
            ("android", "kvm", "case_1", "mode_a", "mode_a_menu"),
            ("android", "kvm", "proto_1", "mode_b", "mode_b_menu"),
            ("web", "chromium", "case_1", "tap", "roi_border_clip"),
        ]
        for platform, browser, case_id, mode, category in forbidden_cases:
            with self.subTest(category=category, mode=mode):
                raw = {
                    "schemaVersion": 1,
                    "limitations": [
                        {
                            "platform": platform,
                            "browser": browser,
                            "caseId": case_id,
                            "mode": mode,
                            "category": category,
                            "max_metric_ceiling": 1.0,
                        }
                    ],
                }
                with self.assertRaises(rbr.RatchetConfigError):
                    rbr.validate_and_parse_baseline(raw)

        # Missing max_metric_ceiling must also fail config validation
        with self.assertRaises(rbr.RatchetConfigError):
            rbr.validate_and_parse_baseline({
                "schemaVersion": 1,
                "limitations": [
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_x",
                        "mode": "tap",
                        "category": "hollow_core",
                    }
                ],
            })

    def test_unlisted_new_failure_and_ceiling_breach_block_while_within_ceiling_passes_ratcheted(self) -> None:
        baseline = rbr.validate_and_parse_baseline({
            "schemaVersion": 1,
            "limitations": [
                {
                    "platform": "web",
                    "browser": "chromium",
                    "caseId": "case_split",
                    "mode": "tap_vs_lp",
                    "category": "tap_vs_lp_split",
                    "max_metric_ceiling": {"area_dev": 0.42, "aspect_dev": 0.25},
                },
                {
                    "platform": "web",
                    "browser": "chromium",
                    "caseId": "case_hollow",
                    "mode": "tap",
                    "category": "hollow_core",
                    "max_metric_ceiling": 0.22,
                },
            ],
        })

        # 1. Both failures strictly within ceiling -> VERDICT: PASS (RATCHETED), exit 0
        rep_ok = _make_web_report(
            positive_results=[
                _make_pos_case("case_split", consistency_fail=True, area_dev=0.38, aspect_dev=0.18),
                _make_pos_case("case_hollow", tap_core=0.42),  # deficit = 0.60 - 0.42 = 0.18 <= 0.22
            ]
        )
        obs_ok, scopes_ok = rbr.extract_web_observations(rep_ok)
        ev_ok = rbr.evaluate_ratchet(obs_ok, scopes_ok, baseline)
        self.assertEqual(ev_ok.verdict, "VERDICT: PASS (RATCHETED)")
        self.assertTrue(ev_ok.passed)
        self.assertEqual(ev_ok.exit_code, 0)
        self.assertEqual(len(ev_ok.ratcheted_known), 2)

        # 2. Dict ceiling breach (area_dev 0.49 > 0.42) -> VERDICT: FAIL (REGRESSION), exit 1
        rep_breach = _make_web_report(
            positive_results=[
                _make_pos_case("case_split", consistency_fail=True, area_dev=0.49, aspect_dev=0.18),
                _make_pos_case("case_hollow", tap_core=0.42),
            ]
        )
        obs_b, scopes_b = rbr.extract_web_observations(rep_breach)
        ev_b = rbr.evaluate_ratchet(obs_b, scopes_b, baseline)
        self.assertEqual(ev_b.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertFalse(ev_b.passed)
        self.assertEqual(ev_b.exit_code, 1)
        self.assertEqual(len(ev_b.ceiling_breaches), 1)

        # 3. Scalar ceiling breach (hollow core drops to 0.30 -> deficit 0.30 > 0.22) -> FAIL (REGRESSION)
        rep_scalar_breach = _make_web_report(
            positive_results=[
                _make_pos_case("case_split", consistency_fail=True, area_dev=0.38, aspect_dev=0.18),
                _make_pos_case("case_hollow", tap_core=0.30),
            ]
        )
        obs_sb, scopes_sb = rbr.extract_web_observations(rep_scalar_breach)
        ev_sb = rbr.evaluate_ratchet(obs_sb, scopes_sb, baseline)
        self.assertEqual(ev_sb.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertEqual(ev_sb.exit_code, 1)

        # 4. Unlisted new failure -> VERDICT: FAIL (REGRESSION), exit 1
        rep_new = _make_web_report(
            positive_results=[
                _make_pos_case("case_split", consistency_fail=True, area_dev=0.38, aspect_dev=0.18),
                _make_pos_case("case_hollow", tap_core=0.42),
                _make_pos_case("case_brand_new_miss", tap_opened=False),
            ]
        )
        obs_n, scopes_n = rbr.extract_web_observations(rep_new)
        ev_n = rbr.evaluate_ratchet(obs_n, scopes_n, baseline)
        self.assertEqual(ev_n.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertEqual(ev_n.exit_code, 1)
        self.assertEqual(len(ev_n.unlisted_regressions), 1)
        self.assertEqual(ev_n.unlisted_regressions[0].category, "tap_sticker_timeout")

        # 5. Runtime zero-tolerance violation (e.g. wasmFetches=2 or samePageRefetches=1 or C1 fail) -> ALWAYS FAIL
        for kwargs, expected_cat in (
            ({"same_page_refetches": 1}, "same_page_refetch"),
            ({"wasm_fetches": 2}, "static_asset_refetch"),
            ({"model_fetches": 2}, "static_asset_refetch"),
            ({"page_errors": ["TypeError: boom"]}, "page_error"),
            (
                {
                    "conflicts_checks": {
                        "C1": {"passed": False, "details": []},
                        "C2": {"passed": True, "details": []},
                        "C3": {"passed": True, "details": []},
                        "C4": {"passed": True, "details": []},
                        "C5": {"passed": True, "details": []},
                        "C6": {"passed": True, "details": []},
                    }
                },
                "conflict_c1",
            ),
        ):
            with self.subTest(zt=expected_cat):
                rep_zt = _make_web_report(
                    positive_results=[_make_pos_case("case_split", consistency_fail=True, area_dev=0.38, aspect_dev=0.18)],
                    **kwargs,
                )
                obs_zt, scopes_zt = rbr.extract_web_observations(rep_zt)
                ev_zt = rbr.evaluate_ratchet(obs_zt, scopes_zt, baseline)
                self.assertEqual(ev_zt.verdict, "VERDICT: FAIL (REGRESSION)")
                self.assertEqual(ev_zt.exit_code, 1)
                self.assertIn(expected_cat, {v.category for v in ev_zt.zero_tolerance_violations})

    def test_one_way_tighten_ratchet_deletes_newly_passing_and_preserves_other_scopes(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-tighten-") as td:
            bpath = Path(td) / "known_limitations.json"
            initial_entries = rbr.validate_and_parse_baseline({
                "schemaVersion": 1,
                "limitations": [
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_now_fixed",
                        "mode": "tap",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.20},
                    },
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_still_split",
                        "mode": "tap_vs_lp",
                        "category": "tap_vs_lp_split",
                        "max_metric_ceiling": {"area_dev": 0.42, "aspect_dev": 0.20},
                    },
                    {
                        "platform": "web",
                        "browser": "webkit",
                        "caseId": "case_webkit_only",
                        "mode": "tap",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.25},
                    },
                    {
                        "platform": "android",
                        "browser": "kvm",
                        "caseId": "proto_night",
                        "mode": "mode_b",
                        "category": "android_proto_miss",
                        "max_metric_ceiling": {"missed": 1.0},
                    },
                ],
            })
            rbr.save_baseline_atomic(bpath, initial_entries, commit="base001")

            # Chromium-only run where case_now_fixed is now PASS, case_still_split stays within ceiling
            rep = _make_web_report(
                browser="chromium",
                positive_results=[
                    _make_pos_case("case_now_fixed", tap_core=0.92),
                    _make_pos_case("case_still_split", consistency_fail=True, area_dev=0.37, aspect_dev=0.14),
                ],
            )
            obs, scopes = rbr.extract_web_observations(rep)

            # Dry run (tighten=False) highlights [RATCHET TIGHTEN] without modifying file
            ev_dry = rbr.apply_ratchet_workflow(obs, scopes, bpath, tighten=False, commit="new0002")
            self.assertEqual(ev_dry.verdict, "VERDICT: PASS (RATCHETED)")
            self.assertEqual(ev_dry.exit_code, 0)
            self.assertEqual(len(ev_dry.tighten_notices), 1)
            self.assertIn(
                "[RATCHET TIGHTEN] web:chromium:case_now_fixed:tap:hollow_core is now PASS! Run with --tighten-ratchet to lock in the gain.",
                ev_dry.tighten_notices[0],
            )
            self.assertEqual(len(rbr.load_baseline(bpath)), 4)

            # Real tighten (tighten=True): deletes ONLY web:chromium:case_now_fixed:tap:hollow_core,
            # keeps web:chromium:case_still_split AND untouched webkit/android entries!
            ev_tight = rbr.apply_ratchet_workflow(obs, scopes, bpath, tighten=True, commit="new0002")
            self.assertEqual(ev_tight.tightened_count, 1)
            remaining_keys = [e.key_str for e in rbr.load_baseline(bpath)]
            self.assertEqual(
                remaining_keys,
                [
                    "android:kvm:proto_night:mode_b:android_proto_miss",
                    "web:chromium:case_still_split:tap_vs_lp:tap_vs_lp_split",
                    "web:webkit:case_webkit_only:tap:hollow_core",
                ],
            )

    def test_init_ratchet_baseline_refuses_zero_tolerance_and_generates_ceilings_on_clean_run(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-init-") as td:
            bpath = Path(td) / "known_limitations.json"

            # 1. Run with zero-tolerance violation (C5 fail) MUST refuse --init-ratchet-baseline!
            bad_rep = _make_web_report(
                positive_results=[_make_pos_case("case_split", consistency_fail=True, area_dev=0.35, aspect_dev=0.12)],
                conflicts_checks={
                    "C1": {"passed": True, "details": []},
                    "C2": {"passed": True, "details": []},
                    "C3": {"passed": True, "details": []},
                    "C4": {"passed": True, "details": []},
                    "C5": {"passed": False, "details": []},
                    "C6": {"passed": True, "details": []},
                },
            )
            obs_bad, scopes_bad = rbr.extract_web_observations(bad_rep)
            with self.assertRaises(rbr.RatchetConfigError):
                rbr.apply_ratchet_workflow(obs_bad, scopes_bad, bpath, init_baseline=True, commit="deadbee")
            self.assertFalse(bpath.exists(), "Baseline file MUST NOT be created when zero-tolerance violation exists!")

            # 2. Clean zero-tolerance run with known model precision issues generates baseline with +0.05 ceilings
            ok_rep = _make_web_report(
                positive_results=[
                    _make_pos_case("case_split", consistency_fail=True, area_dev=0.36, aspect_dev=0.12),
                    _make_pos_case("case_hollow", tap_core=0.45),  # deficit = 0.15 -> ceiling = 0.20
                ],
                conflicts_checks={
                    "C1": {"passed": True, "details": []},
                    "C2": {"passed": True, "details": []},
                    "C3": {"passed": True, "details": []},
                    "C4": {"passed": True, "details": []},
                    "C5": {"passed": True, "details": []},
                    "C6": {
                        "passed": False,
                        "details": [
                            {
                                "caseId": "neg_foliage",
                                "zone": "center",
                                "longPress": {"fakePopupOpened": True, "samePageRefetches": 0, "passed": False},
                                "rightClick": {"fakePopupOpened": False, "samePageRefetches": 0, "passed": True},
                                "passed": False,
                            }
                        ],
                    },
                },
            )
            obs_ok, scopes_ok = rbr.extract_web_observations(ok_rep)
            ev_init = rbr.apply_ratchet_workflow(obs_ok, scopes_ok, bpath, init_baseline=True, commit="deadbee")
            self.assertEqual(ev_init.verdict, "VERDICT: PASS (RATCHETED)")
            self.assertEqual(ev_init.exit_code, 0)
            self.assertTrue(bpath.is_file())

            loaded = {e.key_str: e for e in rbr.load_baseline(bpath)}
            self.assertIn("web:chromium:case_split:tap_vs_lp:tap_vs_lp_split", loaded)
            self.assertAlmostEqual(
                loaded["web:chromium:case_split:tap_vs_lp:tap_vs_lp_split"].max_metric_ceiling["area_dev"],
                0.41,
                places=4,
            )
            self.assertIn("web:chromium:case_hollow:tap:hollow_core", loaded)
            self.assertAlmostEqual(
                loaded["web:chromium:case_hollow:tap:hollow_core"].max_metric_ceiling["core_opaque_deficit"],
                0.20,
                places=4,
            )
            self.assertIn("web:chromium:neg_foliage:C6:negative_false_positive", loaded)

    def test_android_extraction_distinguishes_model_miss_vs_menu_conflict_and_cli_aggregation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-cli-") as td:
            root = Path(td)
            web_json = root / "web_results.json"
            android_json = root / "android_summary.json"
            baseline_json = root / "known_limitations.json"
            out_json = root / "ratchet_summary.json"

            web_json.write_text(
                json.dumps(
                    _make_web_report(
                        browser="chromium",
                        positive_results=[_make_pos_case("case_a", tap_core=0.95)],
                    )
                ),
                encoding="utf-8",
            )
            # Android has 1 model miss (allowlistable) and 0 menu conflicts
            android_json.write_text(
                json.dumps(
                    _make_android_summary(
                        status="failed",
                        proto_results=[
                            {"caseId": "proto_ok", "passed": True},
                            {"caseId": "proto_miss", "passed": False, "error": "Timed out waiting for natural bubble sticker"},
                        ],
                    )
                ),
                encoding="utf-8",
            )
            env = dict(os.environ, PYTHONPATH=str(LIB_DIR), PYTHONDONTWRITEBYTECODE="1")

            # Init baseline via CLI -> exit 0
            init_proc = subprocess.run(
                [
                    sys.executable, "-m", "real_bubble_ratchet",
                    "--web-report", str(web_json),
                    "--android-report", str(android_json),
                    "--baseline", str(baseline_json),
                    "--init-ratchet-baseline",
                    "--commit", "cafe123",
                    "--out-json", str(out_json),
                ],
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(init_proc.returncode, 0, init_proc.stderr)
            self.assertIn("VERDICT: PASS (RATCHETED)", init_proc.stdout)

            # Now mutate Android proto error into a Mode B 1A dismiss / menu-leak conflict -> ZERO-TOLERANCE -> exit 1!
            android_json.write_text(
                json.dumps(
                    _make_android_summary(
                        status="failed",
                        proto_results=[
                            {"caseId": "proto_ok", "passed": True},
                            {
                                "caseId": "proto_miss",
                                "passed": False,
                                "error": "[Mode B/proto 2 'proto_miss'] Menu leaked while sticker remained open (1A dismiss failed)",
                            },
                        ],
                    )
                ),
                encoding="utf-8",
            )
            menu_proc = subprocess.run(
                [
                    sys.executable, "-m", "real_bubble_ratchet",
                    "--web-report", str(web_json),
                    "--android-report", str(android_json),
                    "--baseline", str(baseline_json),
                    "--out-json", str(out_json),
                ],
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(menu_proc.returncode, 1)
            self.assertIn("VERDICT: FAIL (REGRESSION)", menu_proc.stderr)
            verdict_doc = json.loads(out_json.read_text(encoding="utf-8"))
            self.assertEqual(verdict_doc["zeroToleranceViolations"][0]["category"], "mode_b_menu")

            # Missing stage report -> ZERO-TOLERANCE -> exit 1!
            miss_proc = subprocess.run(
                [
                    sys.executable, "-m", "real_bubble_ratchet",
                    "--web-report", str(web_json),
                    "--missing-stage", "web:webkit",
                    "--baseline", str(baseline_json),
                    "--out-json", str(out_json),
                ],
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(miss_proc.returncode, 1)
            self.assertIn("stage_missing_report", miss_proc.stderr)

    def test_runner_cli_flags_and_web_markdown_ratchet_rendering(self) -> None:
        import importlib.util
        from android_harness import real_bubble_runner

        a_args = real_bubble_runner.build_arg_parser().parse_args([
            "--ratchet-baseline",
            "--tighten-ratchet",
        ])
        self.assertEqual(a_args.ratchet_baseline, "__AUTO__")
        self.assertTrue(a_args.tighten_ratchet)
        self.assertFalse(a_args.no_ratchet)

        spec = importlib.util.spec_from_file_location(
            "real_bubble_visual_e2e",
            REPO_ROOT / "web" / "reader" / "real_bubble_visual.e2e.py",
        )
        assert spec is not None and spec.loader is not None
        web_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(web_mod)

        w_args = web_mod.parse_args(["--ratchet-baseline", "/tmp/k.json", "--init-ratchet-baseline"])
        self.assertEqual(w_args.ratchet_baseline, "/tmp/k.json")
        self.assertTrue(w_args.init_ratchet_baseline)

        with tempfile.TemporaryDirectory(prefix="ma-rb-md-ratchet-") as td:
            out_dir = Path(td)
            report = _make_web_report(positive_results=[_make_pos_case("case_ok")])
            report.update({
                "timestamp": "2026-12-16T00:00:00Z",
                "viewport": {"width": 412, "height": 915, "deviceScaleFactor": 2},
                "extraPageFetches": 0,
                "neighborPrefetchFetches": 0,
                "nonNeighborPageFetches": 0,
                "prefetchWarning": False,
                "passed": True,
                "verdict": "VERDICT: PASS (RATCHETED)",
                "summary": {
                    "positivePass": 1,
                    "positiveFail": 0,
                    "consistencyFailCount": 0,
                    "consistencyWarnCount": 0,
                    "conflictsPass": 6,
                    "conflictsFail": 0,
                    "conflictsSkipped": False,
                },
                "contactSheets": [],
                "ratchet": {
                    "baselinePath": "/tmp/known_limitations.json",
                    "zeroToleranceViolations": [],
                    "unlistedRegressions": [],
                    "ceilingBreaches": [],
                    "ratchetedKnown": [{"key": "web:chromium:x:tap:hollow_core"}],
                    "tightenNotices": [
                        "[RATCHET TIGHTEN] web:chromium:old_case:tap:hollow_core is now PASS! Run with --tighten-ratchet to lock in the gain."
                    ],
                },
            })
            md_path = web_mod.write_markdown_summary(out_dir, report)
            md_text = md_path.read_text(encoding="utf-8")
            self.assertIn("VERDICT: PASS (RATCHETED)", md_text)
            self.assertIn("[RATCHET TIGHTEN] web:chromium:old_case:tap:hollow_core is now PASS!", md_text)

    def test_worker_crash_circuit_breaker_skipped_or_missing_conflicts_and_mode_b_dismiss(self) -> None:
        # 1. Cooperative workerSpawnCount > 1 with empty workerErrors is normal page-turn
        #    cancellation (NOT a crash); real pageCrashes / workerErrors / circuitBreakerTripped -> zero-tolerance!
        rep_coop = _make_web_report(positive_results=[_make_pos_case("case_ok")])
        rep_coop.update({
            "workerSpawnCount": 13,
            "workerErrors": [],
            "documentLoads": 3,
            "wasmFetches": 3,
            "modelFetches": 3,
            "maxWasmFetchesPerDoc": 1,
            "maxModelFetchesPerDoc": 1,
        })
        obs_coop, scopes_coop = rbr.extract_web_observations(rep_coop)
        ev_coop = rbr.evaluate_ratchet(obs_coop, scopes_coop, [])
        self.assertTrue(ev_coop.passed, f"Cooperative worker respawn + 1 fetch/doc must pass, got {ev_coop.to_dict()}")

        for extra_fields, expected_cat in (
            ({"pageCrashes": 1}, "page_crash"),
            ({"workerErrors": ["console.error: bubble worker crashed"]}, "worker_crash"),
            ({"circuitBreakerTripped": True}, "circuit_breaker"),
            ({"documentLoads": 2, "wasmFetches": 3, "maxWasmFetchesPerDoc": 2}, "static_asset_refetch"),
        ):
            with self.subTest(runtime_fault=expected_cat):
                rep = _make_web_report(positive_results=[_make_pos_case("case_ok")])
                rep.update(extra_fields)
                obs, scopes = rbr.extract_web_observations(rep)
                ev = rbr.evaluate_ratchet(obs, scopes, [])
                self.assertFalse(ev.passed)
                self.assertIn(expected_cat, {v.category for v in ev.zero_tolerance_violations})

        # 2. conflicts.skipped == True -> zero-tolerance conflicts_skipped (also blocks --init-ratchet-baseline)
        rep_skip = _make_web_report(positive_results=[_make_pos_case("case_ok")], conflicts_skipped=True)
        obs_skip, scopes_skip = rbr.extract_web_observations(rep_skip)
        ev_skip = rbr.evaluate_ratchet(obs_skip, scopes_skip, [])
        self.assertFalse(ev_skip.passed)
        self.assertIn("conflicts_skipped", {v.category for v in ev_skip.zero_tolerance_violations})
        with self.assertRaises(rbr.RatchetConfigError):
            rbr.init_baseline_from_observations(obs_skip, scopes_skip)

        # 3. Missing C1 (or empty dict C2) -> zero-tolerance conflict_c1 / conflict_c2
        rep_miss_c1 = _make_web_report(
            positive_results=[_make_pos_case("case_ok")],
            conflicts_checks={
                "C2": {},
                "C3": {"passed": True, "details": []},
                "C4": {"passed": True, "details": []},
                "C5": {"passed": True, "details": []},
                "C6": {"passed": True, "details": []},
            },
        )
        obs_c1, scopes_c1 = rbr.extract_web_observations(rep_miss_c1)
        ev_c1 = rbr.evaluate_ratchet(obs_c1, scopes_c1, [])
        zt_cats = {v.category for v in ev_c1.zero_tolerance_violations}
        self.assertIn("conflict_c1", zt_cats)
        self.assertIn("conflict_c2", zt_cats)

        # 4. Android Mode B 1A dismiss / collapsed keywords -> zero-tolerance mode_b_menu
        for err_msg in (
            "[Mode B/proto 1] 1A tap outside failed to dismiss sticker",
            "[Mode B/proto 2] sticker collapsed into classic overlay",
        ):
            with self.subTest(android_err=err_msg):
                summary = _make_android_summary(
                    status="failed",
                    proto_results=[{"caseId": "proto_1a", "passed": False, "error": err_msg}],
                )
                obs_a, scopes_a = rbr.extract_android_observations(summary)
                ev_a = rbr.evaluate_ratchet(obs_a, scopes_a, [])
                self.assertFalse(ev_a.passed)
                self.assertEqual([v.category for v in ev_a.zero_tolerance_violations], ["mode_b_menu"])

        # 5. Same sticker mixing baselined hollow_core + second unclassified failure -> MUST NOT mask second failure!
        baseline = rbr.validate_and_parse_baseline({
            "schemaVersion": 1,
            "limitations": [
                {
                    "platform": "web",
                    "browser": "chromium",
                    "caseId": "case_mixed",
                    "mode": "tap",
                    "category": "hollow_core",
                    "max_metric_ceiling": {"core_opaque_deficit": 0.25},
                }
            ],
        })
        mixed_case = _make_pos_case("case_mixed", tap_core=0.45)
        mixed_case["tap"]["failures"].append("unexpected popup style 'classic_card'")
        mixed_case["failures"].append("tap: unexpected popup style 'classic_card'")
        rep_mixed = _make_web_report(positive_results=[mixed_case])
        obs_m, scopes_m = rbr.extract_web_observations(rep_mixed)
        ev_m = rbr.evaluate_ratchet(obs_m, scopes_m, baseline)
        self.assertFalse(ev_m.passed, "unclassified failure on same sticker must NOT be masked by baselined hollow_core")
        self.assertEqual(len(ev_m.ratcheted_known), 1)
        self.assertEqual([u.category for u in ev_m.unlisted_regressions], ["sticker_metric_failure"])
        self.assertIn("unexpected popup style", ev_m.unlisted_regressions[0].detail)

    def test_tighten_ratchet_never_deletes_entries_on_early_timeout_or_failed_run(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-guard-") as td:
            bpath = Path(td) / "known_limitations.json"
            initial = rbr.validate_and_parse_baseline({
                "schemaVersion": 1,
                "limitations": [
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_timeout",
                        "mode": "tap",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.20},
                    },
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_timeout",
                        "mode": "tap_vs_lp",
                        "category": "tap_vs_lp_split",
                        "max_metric_ceiling": {"area_dev": 0.42, "aspect_dev": 0.20},
                    },
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_fixed",
                        "mode": "tap",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.20},
                    },
                ],
            })
            rbr.save_baseline_atomic(bpath, initial, commit="base001")

            # Scenario A: case_timeout regresses into tap timeout (opened=False), while case_fixed turns PASS.
            # Neither case_timeout:tap:hollow_core nor case_timeout:tap_vs_lp:tap_vs_lp_split may be tightenable!
            # And because the overall run FAILED (ev.passed is False), --tighten-ratchet MUST NOT touch disk!
            rep_fail = _make_web_report(
                positive_results=[
                    _make_pos_case("case_timeout", tap_opened=False, lp_opened=True),
                    _make_pos_case("case_fixed", tap_core=0.95),
                ]
            )
            obs_f, scopes_f = rbr.extract_web_observations(rep_fail)
            ev_f = rbr.apply_ratchet_workflow(obs_f, scopes_f, bpath, tighten=True, commit="fail002")
            self.assertFalse(ev_f.passed)
            tight_keys = {e.key_str for e in ev_f.tightenable_entries}
            self.assertNotIn("web:chromium:case_timeout:tap:hollow_core", tight_keys)
            self.assertNotIn("web:chromium:case_timeout:tap_vs_lp:tap_vs_lp_split", tight_keys)
            self.assertIn("web:chromium:case_fixed:tap:hollow_core", tight_keys)
            self.assertEqual(ev_f.tightened_count, 0, "failed run MUST NOT write back tightened baseline")
            self.assertEqual(len(rbr.load_baseline(bpath)), 3, "baseline on disk must stay completely unmodified")

            # Scenario B: even if tap_sticker_timeout WERE baselined (so run passes ratcheted),
            # case_timeout's hollow_core and tap_vs_lp_split MUST STILL NOT be marked tightenable!
            with_timeout_baselined = list(initial) + [
                rbr.LimitationEntry(
                    platform="web",
                    browser="chromium",
                    case_id="case_timeout",
                    mode="tap",
                    category="tap_sticker_timeout",
                    max_metric_ceiling={"not_opened": 1.0},
                )
            ]
            rbr.save_baseline_atomic(bpath, with_timeout_baselined, commit="base002")
            ev_pass = rbr.apply_ratchet_workflow(obs_f, scopes_f, bpath, tighten=True, commit="pass003")
            self.assertTrue(ev_pass.passed)
            tight_keys_pass = {e.key_str for e in ev_pass.tightenable_entries}
            self.assertEqual(tight_keys_pass, {"web:chromium:case_fixed:tap:hollow_core"})
            self.assertEqual(ev_pass.tightened_count, 1)
            remaining = {e.key_str for e in rbr.load_baseline(bpath)}
            self.assertIn("web:chromium:case_timeout:tap:hollow_core", remaining)
            self.assertIn("web:chromium:case_timeout:tap_vs_lp:tap_vs_lp_split", remaining)
            self.assertNotIn("web:chromium:case_fixed:tap:hollow_core", remaining)

    def test_c6_strict_monotonic_subsumption_and_fail_closed_reversals(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-c6-sub-") as td:
            bpath = Path(td) / "known_limitations.json"
            initial = rbr.validate_and_parse_baseline({
                "schemaVersion": 1,
                "limitations": [
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "neg_sample_05",
                        "mode": "C6",
                        "category": "negative_false_positive",
                        "max_metric_ceiling": {"false_positive": 1.0},
                    },
                    {
                        "platform": "web",
                        "browser": "webkit",
                        "caseId": "neg_sample_13",
                        "mode": "C6",
                        "category": "negative_false_positive",
                        "max_metric_ceiling": {"false_positive": 1.0},
                    },
                ],
            })
            rbr.save_baseline_atomic(bpath, initial, commit="base100")

            def _c6_report(*, browser: str, case_id: str, fake_popup: bool = False, ctx_prevented: bool = False,
                           page_unchanged: bool = True, overlay_closed: bool = True,
                           same_page_refetches: int = 0) -> dict:
                return _make_web_report(
                    browser=browser,
                    positive_results=[_make_pos_case("case_ok")],
                    conflicts_checks={
                        "C1": {"passed": True, "details": []},
                        "C2": {"passed": True, "details": []},
                        "C3": {"passed": True, "details": []},
                        "C4": {"passed": True, "details": []},
                        "C5": {"passed": True, "details": []},
                        "C6": {
                            "passed": False,
                            "details": [
                                {
                                    "caseId": case_id,
                                    "zone": "center",
                                    "longPress": {
                                        "fakePopupOpened": fake_popup,
                                        "contextMenuDefaultPrevented": ctx_prevented,
                                        "pageUnchanged": page_unchanged,
                                        "overlayClosed": overlay_closed,
                                        "samePageRefetches": same_page_refetches,
                                        "passed": False,
                                    },
                                    "rightClick": {
                                        "fakePopupOpened": False,
                                        "contextMenuDefaultPrevented": False,
                                        "pageUnchanged": True,
                                        "overlayClosed": True,
                                        "samePageRefetches": 0,
                                        "passed": True,
                                    },
                                    "passed": False,
                                }
                            ],
                        },
                    },
                )

            # 1. C6 negative_false_positive -> stage1_negative_contextmenu_intercept passes as ratcheted improvement
            rep_improved = _c6_report(browser="chromium", case_id="neg_sample_05", ctx_prevented=True)
            obs_imp, scopes_imp = rbr.extract_web_observations(rep_improved)
            ev_dry = rbr.apply_ratchet_workflow(obs_imp, scopes_imp, bpath, tighten=False, commit="imp101")
            self.assertEqual(ev_dry.verdict, "VERDICT: PASS (RATCHETED)")
            self.assertTrue(ev_dry.passed)
            self.assertEqual(ev_dry.exit_code, 0)
            self.assertEqual(ev_dry.unlisted_regressions, [])
            self.assertEqual(ev_dry.tightenable_entries, [])
            self.assertEqual(len(ev_dry.ratcheted_known), 1)
            self.assertEqual(
                ev_dry.ratcheted_known[0]["subsumed_from"],
                "web:chromium:neg_sample_05:C6:negative_false_positive",
            )
            self.assertEqual(len(ev_dry.narrowed_transitions), 1)
            self.assertTrue(
                any(
                    "[RATCHET NARROW] web:chromium:neg_sample_05:C6:negative_false_positive -> "
                    "web:chromium:neg_sample_05:C6:stage1_negative_contextmenu_intercept" in n
                    for n in ev_dry.tighten_notices
                ),
                ev_dry.tighten_notices,
            )
            as_json = ev_dry.to_dict()
            self.assertIn("narrowed_transitions", as_json)
            self.assertEqual(len(as_json["narrowed_transitions"]), 1)
            self.assertEqual(
                as_json["narrowed_transitions"][0]["newKey"],
                "web:chromium:neg_sample_05:C6:stage1_negative_contextmenu_intercept",
            )
            # Dry run must not mutate disk
            self.assertEqual(
                {e.key_str for e in rbr.load_baseline(bpath)},
                {
                    "web:chromium:neg_sample_05:C6:negative_false_positive",
                    "web:webkit:neg_sample_13:C6:negative_false_positive",
                },
            )

            # 1b. --tighten-ratchet narrows the entry one-way while keeping unevaluated webkit entry intact
            ev_tight = rbr.apply_ratchet_workflow(obs_imp, scopes_imp, bpath, tighten=True, commit="imp101")
            self.assertTrue(ev_tight.passed)
            self.assertEqual(ev_tight.narrowed_count, 1)
            narrowed_disk = {e.key_str for e in rbr.load_baseline(bpath)}
            self.assertEqual(
                narrowed_disk,
                {
                    "web:chromium:neg_sample_05:C6:stage1_negative_contextmenu_intercept",
                    "web:webkit:neg_sample_13:C6:negative_false_positive",
                },
            )

            # 2. Reverse direction (stage1_negative_contextmenu_intercept in baseline -> negative_false_positive) MUST FAIL!
            rep_revert = _c6_report(browser="chromium", case_id="neg_sample_05", fake_popup=True)
            obs_rev, scopes_rev = rbr.extract_web_observations(rep_revert)
            ev_rev = rbr.apply_ratchet_workflow(obs_rev, scopes_rev, bpath, tighten=False, commit="rev102")
            self.assertEqual(ev_rev.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertFalse(ev_rev.passed)
            self.assertEqual(ev_rev.exit_code, 1)
            self.assertEqual([u.category for u in ev_rev.unlisted_regressions], ["negative_false_positive"])

            # 3. No prior negative_false_positive in baseline -> stage1_negative_contextmenu_intercept MUST FAIL!
            rep_unlisted = _c6_report(browser="chromium", case_id="neg_brand_new", ctx_prevented=True)
            obs_un, scopes_un = rbr.extract_web_observations(rep_unlisted)
            ev_un = rbr.apply_ratchet_workflow(obs_un, scopes_un, bpath, tighten=False, commit="un103")
            self.assertEqual(ev_un.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertFalse(ev_un.passed)
            self.assertEqual([u.category for u in ev_un.unlisted_regressions], ["stage1_negative_contextmenu_intercept"])

            # 6. Zero-tolerance observation on C6 (menu_conflict or same_page_refetch) with negative_false_positive in baseline MUST FAIL!
            for label, rep_zt, expected_cat in (
                (
                    "menu_conflict",
                    _c6_report(browser="webkit", case_id="neg_sample_13", ctx_prevented=True, page_unchanged=False),
                    "menu_conflict",
                ),
                (
                    "same_page_refetch",
                    _c6_report(browser="webkit", case_id="neg_sample_13", same_page_refetches=1),
                    "same_page_refetch",
                ),
            ):
                with self.subTest(zt=label):
                    obs_zt, scopes_zt = rbr.extract_web_observations(rep_zt)
                    ev_zt = rbr.apply_ratchet_workflow(obs_zt, scopes_zt, bpath, tighten=True, commit="zt104")
                    self.assertEqual(ev_zt.verdict, "VERDICT: FAIL (REGRESSION)")
                    self.assertFalse(ev_zt.passed)
                    self.assertEqual(ev_zt.exit_code, 1)
                    self.assertIn(expected_cat, {v.category for v in ev_zt.zero_tolerance_violations})

    def test_timeout_fixed_unmasked_tap_vs_lp_split_subsumption_and_fail_closed_guards(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-split-sub-") as td:
            bpath = Path(td) / "known_limitations.json"
            initial = rbr.validate_and_parse_baseline({
                "schemaVersion": 1,
                "limitations": [
                    # Case 1: standalone tap_sticker_timeout -> fixed, exposes tap_vs_lp_split
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_c05",
                        "mode": "tap",
                        "category": "tap_sticker_timeout",
                        "max_metric_ceiling": {"not_opened": 1.0},
                    },
                    # Case 2: tap_sticker_timeout + pre-existing longPress:hollow_core -> tap fixed, exposes tap_vs_lp_split
                    {
                        "platform": "web",
                        "browser": "webkit",
                        "caseId": "case_c02",
                        "mode": "tap",
                        "category": "tap_sticker_timeout",
                        "max_metric_ceiling": {"not_opened": 1.0},
                    },
                    {
                        "platform": "web",
                        "browser": "webkit",
                        "caseId": "case_c02",
                        "mode": "longPress",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.25},
                    },
                    # Case 3: BOTH tap & lp timeouts fixed -> replaced by ONE tap_vs_lp_split (strict shrink 2 -> 1)
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_both_to",
                        "mode": "tap",
                        "category": "tap_sticker_timeout",
                        "max_metric_ceiling": {"not_opened": 1.0},
                    },
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_both_to",
                        "mode": "longPress",
                        "category": "lp_sticker_timeout",
                        "max_metric_ceiling": {"not_opened": 1.0},
                    },
                    # Case 4: unrelated newly-PASS entry (pure delete-only alongside narrowed entries)
                    {
                        "platform": "web",
                        "browser": "chromium",
                        "caseId": "case_pure_fix",
                        "mode": "tap",
                        "category": "hollow_core",
                        "max_metric_ceiling": {"core_opaque_deficit": 0.20},
                    },
                ],
            })
            rbr.save_baseline_atomic(bpath, initial, commit="base200")

            # 4a. Combined chromium + webkit run: all strict improvements pass ratcheted & tighten atomically
            rep_chr = _make_web_report(
                browser="chromium",
                positive_results=[
                    _make_pos_case("case_c05", consistency_fail=True, area_dev=0.3041, aspect_dev=0.1071),
                    _make_pos_case("case_both_to", consistency_fail=True, area_dev=0.35, aspect_dev=0.12),
                    _make_pos_case("case_pure_fix", tap_core=0.95),
                ],
            )
            rep_wk = _make_web_report(
                browser="webkit",
                positive_results=[
                    _make_pos_case(
                        "case_c02",
                        tap_core=0.95,
                        lp_core=0.42,  # deficit 0.18 <= 0.25 ceiling
                        consistency_fail=True,
                        area_dev=0.4821,
                        aspect_dev=0.0412,
                    ),
                ],
            )
            obs_c, scopes_c = rbr.extract_web_observations(rep_chr)
            obs_w, scopes_w = rbr.extract_web_observations(rep_wk)
            all_obs = rbr._dedupe_observations(obs_c + obs_w)
            all_scopes = scopes_c | scopes_w

            ev_dry = rbr.apply_ratchet_workflow(all_obs, all_scopes, bpath, tighten=False, commit="imp201")
            self.assertEqual(ev_dry.verdict, "VERDICT: PASS (RATCHETED)")
            self.assertTrue(ev_dry.passed)
            self.assertEqual(ev_dry.unlisted_regressions, [])
            # Subsumed timeout entries must NOT appear in pure delete-only tightenable_entries!
            self.assertEqual(
                {e.key_str for e in ev_dry.tightenable_entries},
                {"web:chromium:case_pure_fix:tap:hollow_core"},
            )
            self.assertEqual(len(ev_dry.narrowed_transitions), 3)
            ratcheted_by_key = {r["key"]: r for r in ev_dry.ratcheted_known}
            self.assertEqual(
                ratcheted_by_key["web:chromium:case_c05:tap_vs_lp:tap_vs_lp_split"]["subsumed_from"],
                ["web:chromium:case_c05:tap:tap_sticker_timeout"],
            )
            self.assertEqual(
                ratcheted_by_key["web:webkit:case_c02:tap_vs_lp:tap_vs_lp_split"]["subsumed_from"],
                ["web:webkit:case_c02:tap:tap_sticker_timeout"],
            )
            self.assertEqual(
                ratcheted_by_key["web:chromium:case_both_to:tap_vs_lp:tap_vs_lp_split"]["subsumed_from"],
                [
                    "web:chromium:case_both_to:tap:tap_sticker_timeout",
                    "web:chromium:case_both_to:longPress:lp_sticker_timeout",
                ],
            )
            self.assertTrue(any("[RATCHET NARROW]" in n for n in ev_dry.tighten_notices))

            # Tighten atomically: 6 entries -> 4 entries (1 pure delete + 1 double-timeout shrink + 2 1-to-1 narrows)
            ev_tight = rbr.apply_ratchet_workflow(all_obs, all_scopes, bpath, tighten=True, commit="imp201")
            self.assertTrue(ev_tight.passed)
            self.assertEqual(ev_tight.tightened_count, 1)
            self.assertEqual(ev_tight.narrowed_count, 3)
            after_map = {e.key_str: e for e in rbr.load_baseline(bpath)}
            self.assertEqual(
                set(after_map.keys()),
                {
                    "web:chromium:case_c05:tap_vs_lp:tap_vs_lp_split",
                    "web:chromium:case_both_to:tap_vs_lp:tap_vs_lp_split",
                    "web:webkit:case_c02:longPress:hollow_core",
                    "web:webkit:case_c02:tap_vs_lp:tap_vs_lp_split",
                },
            )
            self.assertAlmostEqual(
                after_map["web:chromium:case_c05:tap_vs_lp:tap_vs_lp_split"].max_metric_ceiling["area_dev"],
                0.3541,
                places=4,
            )
            self.assertAlmostEqual(
                after_map["web:webkit:case_c02:tap_vs_lp:tap_vs_lp_split"].max_metric_ceiling["area_dev"],
                0.5321,
                places=4,
            )

            # 4b. Subsequent run reverting to tap_sticker_timeout MUST FAIL!
            rep_revert_to = _make_web_report(
                browser="chromium",
                positive_results=[_make_pos_case("case_c05", tap_opened=False, lp_opened=True)],
            )
            obs_rt, scopes_rt = rbr.extract_web_observations(rep_revert_to)
            ev_rt = rbr.apply_ratchet_workflow(obs_rt, scopes_rt, bpath, tighten=False, commit="rev202")
            self.assertEqual(ev_rt.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual([u.category for u in ev_rt.unlisted_regressions], ["tap_sticker_timeout"])

            # 4c. Subsequent run breaching newly locked area_dev ceiling (0.40 > 0.3541) MUST FAIL!
            rep_breach_new = _make_web_report(
                browser="chromium",
                positive_results=[_make_pos_case("case_c05", consistency_fail=True, area_dev=0.40, aspect_dev=0.10)],
            )
            obs_bn, scopes_bn = rbr.extract_web_observations(rep_breach_new)
            ev_bn = rbr.apply_ratchet_workflow(obs_bn, scopes_bn, bpath, tighten=False, commit="br203")
            self.assertEqual(ev_bn.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(len(ev_bn.ceiling_breaches), 1)
            self.assertEqual(ev_bn.ceiling_breaches[0]["key"], "web:chromium:case_c05:tap_vs_lp:tap_vs_lp_split")

            # 5a. Unlisted tap_vs_lp_split with NO prior timeout in baseline MUST FAIL!
            rep_unlisted_split = _make_web_report(
                browser="chromium",
                positive_results=[_make_pos_case("case_brand_new", consistency_fail=True, area_dev=0.35, aspect_dev=0.10)],
            )
            obs_us, scopes_us = rbr.extract_web_observations(rep_unlisted_split)
            ev_us = rbr.apply_ratchet_workflow(obs_us, scopes_us, bpath, tighten=False, commit="us204")
            self.assertEqual(ev_us.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual([u.category for u in ev_us.unlisted_regressions], ["tap_vs_lp_split"])

            # 5b. Single-path new unlisted failure OR ceiling breach alongside tap_vs_lp_split MUST FAIL!
            rbr.save_baseline_atomic(bpath, initial, commit="base200-reset")
            rep_new_single_fail = _make_web_report(
                browser="chromium",
                positive_results=[
                    _make_pos_case("case_c05", tap_core=0.40, consistency_fail=True, area_dev=0.32, aspect_dev=0.10)
                ],
            )
            obs_sf, scopes_sf = rbr.extract_web_observations(rep_new_single_fail)
            ev_sf = rbr.apply_ratchet_workflow(obs_sf, scopes_sf, bpath, tighten=True, commit="sf205")
            self.assertEqual(ev_sf.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(
                {u.category for u in ev_sf.unlisted_regressions},
                {"hollow_core", "tap_vs_lp_split"},
            )
            self.assertEqual(ev_sf.narrowed_transitions, [])
            self.assertEqual(len(rbr.load_baseline(bpath)), len(initial), "failed run must never mutate baseline")

            # Ceiling breach on longPress:hollow_core (lp_core=0.20 -> deficit=0.40 > 0.25) alongside tap_vs_lp_split MUST FAIL!
            rep_lp_breach = _make_web_report(
                browser="webkit",
                positive_results=[
                    _make_pos_case("case_c02", tap_core=0.95, lp_core=0.20, consistency_fail=True, area_dev=0.45, aspect_dev=0.05)
                ],
            )
            obs_lb, scopes_lb = rbr.extract_web_observations(rep_lp_breach)
            ev_lb = rbr.apply_ratchet_workflow(obs_lb, scopes_lb, bpath, tighten=True, commit="lb206")
            self.assertEqual(ev_lb.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(len(ev_lb.ceiling_breaches), 1)
            self.assertEqual([u.category for u in ev_lb.unlisted_regressions], ["tap_vs_lp_split"])
            self.assertEqual(ev_lb.narrowed_transitions, [])

            # Backwards-compatible 2-arg call to tighten_baseline_entries still works unchanged
            kept_only = rbr.tighten_baseline_entries(initial, [initial[-1]])
            self.assertEqual(len(kept_only), len(initial) - 1)

    def test_3d_edge_metrics_roi_border_clip_zero_tolerance_and_rim_bleed_jaggedness_ratchet(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-ratchet-3d-") as td:
            bpath = Path(td) / "known_limitations.json"

            # 1. roiBorderClipPixels > 0 is HARD zero-tolerance: fails evaluation AND blocks --init-ratchet-baseline.
            clipped_case = _make_pos_case("case_clip")
            clipped_case["tap"]["roiBorderClipPixels"] = 14
            clipped_case["tap"]["failures"] = ["roiBorderClipPixels 14 > 0"]
            clipped_case["tap"]["passed"] = False
            rep_clip = _make_web_report(positive_results=[clipped_case])
            obs_clip, scopes_clip = rbr.extract_web_observations(rep_clip)
            ev_clip = rbr.evaluate_ratchet(obs_clip, scopes_clip, [])
            self.assertEqual(ev_clip.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(ev_clip.exit_code, 1)
            self.assertIn("roi_border_clip", {v.category for v in ev_clip.zero_tolerance_violations})
            with self.assertRaises(rbr.RatchetConfigError):
                rbr.apply_ratchet_workflow(obs_clip, scopes_clip, bpath, init_baseline=True, commit="clip01")
            self.assertFalse(bpath.exists())

            # 1b. Text-only roi_border_clip failure message without numeric field still triggers zero-tolerance.
            clipped_msg_case = _make_pos_case("case_clip_msg")
            clipped_msg_case["tap"]["failures"] = ["ROI border clip detected on right edge"]
            clipped_msg_case["tap"]["passed"] = False
            obs_cm, scopes_cm = rbr.extract_web_observations(_make_web_report(positive_results=[clipped_msg_case]))
            ev_cm = rbr.evaluate_ratchet(obs_cm, scopes_cm, [])
            self.assertEqual(ev_cm.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertIn("roi_border_clip", {v.category for v in ev_cm.zero_tolerance_violations})

            # 2. rimDarkBleedRatio > 0.025 and contourJaggednessTv > 3.5 are ratchetable with strict ceilings.
            bleed_case = _make_pos_case("case_bleed")
            bleed_case["tap"]["rimDarkBleedRatio"] = 0.062
            bleed_case["tap"]["contourJaggednessTv"] = 4.25
            bleed_case["tap"]["failures"] = [
                "rimDarkBleedRatio 0.062 > 0.025",
                "contourJaggednessTv 4.25 > 3.5",
            ]
            bleed_case["tap"]["passed"] = False
            rep_bleed = _make_web_report(positive_results=[bleed_case])
            obs_b, scopes_b = rbr.extract_web_observations(rep_bleed)

            # Unlisted -> FAIL (REGRESSION)
            ev_unlisted = rbr.evaluate_ratchet(obs_b, scopes_b, [])
            self.assertEqual(ev_unlisted.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(
                {u.category for u in ev_unlisted.unlisted_regressions},
                {"rim_dark_bleed", "contour_jaggedness"},
            )

            # Init baseline succeeds (no zero-tolerance violations) and records finite ceilings.
            ev_init = rbr.apply_ratchet_workflow(obs_b, scopes_b, bpath, init_baseline=True, commit="edge01")
            self.assertEqual(ev_init.verdict, "VERDICT: PASS (RATCHETED)")
            loaded = {e.key_str: e for e in rbr.load_baseline(bpath)}
            self.assertIn("web:chromium:case_bleed:tap:rim_dark_bleed", loaded)
            self.assertIn("web:chromium:case_bleed:tap:contour_jaggedness", loaded)

            # Exceeding ceiling (rimDarkBleedRatio=0.18 > ~0.112) -> FAIL (REGRESSION)
            worse_case = _make_pos_case("case_bleed")
            worse_case["tap"]["rimDarkBleedRatio"] = 0.18
            worse_case["tap"]["contourJaggednessTv"] = 4.25
            worse_case["tap"]["passed"] = False
            obs_w, scopes_w = rbr.extract_web_observations(_make_web_report(positive_results=[worse_case]))
            ev_worse = rbr.evaluate_ratchet(obs_w, scopes_w, rbr.load_baseline(bpath))
            self.assertEqual(ev_worse.verdict, "VERDICT: FAIL (REGRESSION)")
            self.assertEqual(len(ev_worse.ceiling_breaches), 1)

            # Once fixed (rimDarkBleedRatio=0.01, contourJaggednessTv=1.4), --tighten-ratchet deletes both entries!
            clean_case = _make_pos_case("case_bleed")
            clean_case["tap"]["rimDarkBleedRatio"] = 0.01
            clean_case["tap"]["contourJaggednessTv"] = 1.4
            obs_clean, scopes_clean = rbr.extract_web_observations(_make_web_report(positive_results=[clean_case]))
            ev_tight = rbr.apply_ratchet_workflow(obs_clean, scopes_clean, bpath, tighten=True, commit="edge02")
            self.assertEqual(ev_tight.verdict, "VERDICT: PASS")
            self.assertEqual(ev_tight.tightened_count, 2)
            self.assertEqual(len(rbr.load_baseline(bpath)), 0)

    def test_compute_sticker_3d_edge_metrics_and_web_e2e_ratchet_loop(self) -> None:
        w = h = 160

        def _make_blank() -> bytearray:
            return bytearray(w * h * 4)

        def _set_px(buf: bytearray, x: int, y: int, r: int, g: int, b: int, a: int) -> None:
            if 0 <= x < w and 0 <= y < h:
                off = (y * w + x) * 4
                buf[off] = r
                buf[off + 1] = g
                buf[off + 2] = b
                buf[off + 3] = a

        # (a) Clean framed round bubble with 3px black outline + interior text strokes (including one grazing rim).
        framed = _make_blank()
        for y in range(h):
            for x in range(w):
                d = math.hypot(x - 80, y - 80)
                if d <= 52.0:
                    if d >= 49.0:
                        _set_px(framed, x, y, 16, 16, 16, 255)
                    else:
                        _set_px(framed, x, y, 252, 252, 252, 255)
        # Interior text glyphs + vertical text bar grazing the bottom outline.
        for y in range(62, 98):
            for x in range(74, 86):
                if (x + y) % 3 != 0:
                    _set_px(framed, x, y, 18, 18, 18, 255)
        for y in range(100, 130):
            for x in range(77, 83):
                if math.hypot(x - 80, y - 80) <= 50.0:
                    _set_px(framed, x, y, 16, 16, 16, 255)

        m_framed = rbr.compute_sticker_3d_edge_metrics(bytes(framed), w, h)
        self.assertEqual(m_framed["roiBorderClipPixels"], 0)
        self.assertLessEqual(m_framed["rimDarkBleedRatio"], rbr.RIM_DARK_BLEED_MAX_RATIO)
        self.assertGreater(m_framed["contourJaggednessTv"], 0.5)
        self.assertLessEqual(m_framed["contourJaggednessTv"], 2.0)

        # (a2) Dark/inverted thought bubble must never false-trigger rimDarkBleedRatio.
        dark_bubble = _make_blank()
        for y in range(h):
            for x in range(w):
                if math.hypot(x - 80, y - 80) <= 50.0:
                    _set_px(dark_bubble, x, y, 22, 22, 22, 255)
        m_dark = rbr.compute_sticker_3d_edge_metrics(bytes(dark_bubble), w, h)
        self.assertEqual(m_dark["roiBorderClipPixels"], 0)
        self.assertEqual(m_dark["rimDarkBleedRatio"], 0.0)
        self.assertLessEqual(m_dark["contourJaggednessTv"], 2.0)

        # (b) Border-clipped rectangular sticker (touches x=0 while NOT physical page edge).
        clipped = _make_blank()
        for y in range(40, 120):
            for x in range(0, 72):
                _set_px(clipped, x, y, 252, 252, 252, 255)
        m_clip = rbr.compute_sticker_3d_edge_metrics(bytes(clipped), w, h)
        self.assertGreaterEqual(m_clip["roiBorderClipPixels"], 75)
        # Physical left page edge exemption clears roiBorderClipPixels on left edge.
        m_clip_phys = rbr.compute_sticker_3d_edge_metrics(bytes(clipped), w, h, touch_left=True)
        self.assertEqual(m_clip_phys["roiBorderClipPixels"], 0)

        # (c) External dark bleed patch + halftone dots attached to rim of clean white bubble.
        bleed = _make_blank()
        for y in range(h):
            for x in range(w):
                d = math.hypot(x - 80, y - 80)
                if d <= 50.0:
                    if d >= 47.0 and x > 80:
                        _set_px(bleed, x, y, 18, 18, 18, 255)
                    else:
                        _set_px(bleed, x, y, 252, 252, 252, 255)
        m_bleed = rbr.compute_sticker_3d_edge_metrics(bytes(bleed), w, h)
        self.assertEqual(m_bleed["roiBorderClipPixels"], 0)
        self.assertGreater(m_bleed["rimDarkBleedRatio"], 0.25)

        # (c2) Framed bubble with thick (>= 10px) external dark overhang attached outside outline.
        framed_overhang = bytearray(framed)
        for y in range(60, 100):
            for x in range(126, 146):
                _set_px(framed_overhang, x, y, 16, 16, 16, 255)
        m_overhang = rbr.compute_sticker_3d_edge_metrics(bytes(framed_overhang), w, h)
        self.assertEqual(m_overhang["roiBorderClipPixels"], 0)
        self.assertGreater(m_overhang["rimDarkBleedRatio"], rbr.RIM_DARK_BLEED_MAX_RATIO)

        # (d) Sawtooth staircase jagged contour.
        jagged = _make_blank()
        for y in range(h):
            for x in range(w):
                dx = float(x - 80)
                dy = float(y - 80)
                d = math.hypot(dx, dy)
                ang = math.atan2(dy, dx)
                saw_r = 50.0 + (8.0 if (int(math.floor((ang + 4.0) * 16.0)) & 1) else -8.0)
                if d <= saw_r:
                    _set_px(jagged, x, y, 252, 252, 252, 255)
        m_jagged = rbr.compute_sticker_3d_edge_metrics(bytes(jagged), w, h)
        self.assertEqual(m_jagged["roiBorderClipPixels"], 0)
        self.assertGreater(m_jagged["contourJaggednessTv"], rbr.CONTOUR_JAGGEDNESS_TV_MAX)

        # (e) End-to-end pipeline: web/reader/real_bubble_visual.e2e.py analyze_sticker_png
        #     -> real_bubble_ratchet.extract_web_observations -> evaluate_ratchet.
        #     Works both with Pillow installed and on stdlib-only CI runners.
        try:
            from PIL import Image as pil_image_mod

            def _encode_rgba_png(buf: bytearray) -> bytes:
                img = pil_image_mod.frombytes("RGBA", (w, h), bytes(buf))
                bio = io.BytesIO()
                img.save(bio, format="PNG")
                return bio.getvalue()

        except ImportError:
            import struct
            import zlib

            def _png_chunk(tag: bytes, data: bytes) -> bytes:
                crc = zlib.crc32(tag + data) & 0xFFFFFFFF
                return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", crc)

            def _encode_rgba_png(buf: bytearray) -> bytes:
                raw_rows = bytearray()
                stride = w * 4
                for yy in range(h):
                    raw_rows.append(0)  # PNG filter type 0 (None)
                    raw_rows.extend(buf[yy * stride : (yy + 1) * stride])
                ihdr = struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0)
                return (
                    b"\x89PNG\r\n\x1a\n"
                    + _png_chunk(b"IHDR", ihdr)
                    + _png_chunk(b"IDAT", zlib.compress(bytes(raw_rows)))
                    + _png_chunk(b"IEND", b"")
                )

            class _StdlibBand:
                def __init__(self, bw: int, bh: int, data: bytes) -> None:
                    self.size = (bw, bh)
                    self._data = data

                def tobytes(self) -> bytes:
                    return self._data

                def point(self, lut: list[int]) -> "_StdlibBand":
                    return _StdlibBand(self.size[0], self.size[1], bytes(lut[b] for b in self._data))

                def getbbox(self) -> tuple[int, int, int, int] | None:
                    bw, bh = self.size
                    x0, y0, x1, y1 = bw, bh, -1, -1
                    for yy in range(bh):
                        off = yy * bw
                        for xx in range(bw):
                            if self._data[off + xx]:
                                if xx < x0:
                                    x0 = xx
                                if xx > x1:
                                    x1 = xx
                                if yy < y0:
                                    y0 = yy
                                if yy > y1:
                                    y1 = yy
                    return None if x1 < x0 else (x0, y0, x1 + 1, y1 + 1)

                def histogram(self) -> list[int]:
                    hist = [0] * 256
                    for b in self._data:
                        hist[b] += 1
                    return hist

                def crop(self, box: tuple[int, int, int, int]) -> "_StdlibBand":
                    bw, _ = self.size
                    x0, y0, x1, y1 = box
                    out = bytearray()
                    for yy in range(y0, y1):
                        off = yy * bw
                        out.extend(self._data[off + x0 : off + x1])
                    return _StdlibBand(x1 - x0, y1 - y0, bytes(out))

            class _StdlibRgbaImage:
                def __init__(self, iw: int, ih: int, rgba: bytes) -> None:
                    self.size = (iw, ih)
                    self._rgba = rgba

                def convert(self, mode: str) -> "_StdlibRgbaImage":
                    assert mode == "RGBA"
                    return self

                def tobytes(self) -> bytes:
                    return self._rgba

                def getchannel(self, ch: str) -> _StdlibBand:
                    idx = {"R": 0, "G": 1, "B": 2, "A": 3}[ch]
                    return _StdlibBand(self.size[0], self.size[1], self._rgba[idx::4])

            class _StdlibPilImageMod:
                @staticmethod
                def open(fp: io.BytesIO) -> _StdlibRgbaImage:
                    raw = fp.read()
                    assert raw[:8] == b"\x89PNG\r\n\x1a\n"
                    pos = 8
                    iw = ih = 0
                    idat = bytearray()
                    while pos < len(raw):
                        length = struct.unpack(">I", raw[pos : pos + 4])[0]
                        tag = raw[pos + 4 : pos + 8]
                        payload = raw[pos + 8 : pos + 8 + length]
                        pos += 12 + length
                        if tag == b"IHDR":
                            iw, ih = struct.unpack(">II", payload[:8])
                        elif tag == b"IDAT":
                            idat.extend(payload)
                    decomp = zlib.decompress(bytes(idat))
                    stride = iw * 4
                    rgba = bytearray(iw * ih * 4)
                    for yy in range(ih):
                        src_off = yy * (stride + 1)
                        assert decomp[src_off] == 0
                        rgba[yy * stride : (yy + 1) * stride] = decomp[src_off + 1 : src_off + 1 + stride]
                    return _StdlibRgbaImage(iw, ih, bytes(rgba))

            pil_image_mod = _StdlibPilImageMod

        e2e_path = REPO_ROOT / "web" / "reader" / "real_bubble_visual.e2e.py"
        spec = importlib.util.spec_from_file_location("real_bubble_visual_e2e_under_test", e2e_path)
        assert spec is not None and spec.loader is not None
        web_mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(web_mod)

        def _capture_from_rgba(
            buf: bytearray,
            *,
            tight_natural_rect: dict[str, float] | None = None,
        ) -> dict:
            return {
                "opened": True,
                "pngBytes": _encode_rgba_png(buf),
                "style": "natural_sticker",
                "neural": "1",
                "cssFilter": "none",
                "canvasWidth": w,
                "canvasHeight": h,
                "dpr": 2.0,
                "popupRect": {"x": 20.0, "y": 20.0, "w": 160.0, "h": 160.0},
                "canvasRect": {"x": 20.0, "y": 20.0, "w": 160.0, "h": 160.0},
                "sourceRect": {"x": 80.0, "y": 80.0, "w": 80.0, "h": 80.0},
                "tightNaturalRect": tight_natural_rect or {"x": 200.0, "y": 240.0, "w": 160.0, "h": 160.0},
                "pads": {"left": 18.0, "top": 18.0, "right": 18.0, "bottom": 22.0},
                "imgContentX": 10.0,
                "imgContentY": 20.0,
                "imgContentW": 400.0,
                "imgContentH": 600.0,
                "naturalWidth": 800,
                "naturalHeight": 1200,
            }

        def _wrap_pos(case_id: str, tap_m: dict, lp_m: dict) -> dict:
            all_f = [f"tap: {f}" for f in tap_m["failures"]] + [f"lp: {f}" for f in lp_m["failures"]]
            return {
                "id": case_id,
                "archetype": "round",
                "zone": "center",
                "maxPageAreaRatio": 0.28,
                "passed": len(all_f) == 0,
                "consistencyWarn": False,
                "consistencyFail": False,
                "tapVsLongPressAreaDev": 0.0,
                "tapVsLongPressAspectDev": 0.0,
                "tap": tap_m,
                "longPress": lp_m,
                "failures": all_f,
            }

        # Clean framed bubble passes end-to-end with populated 3D edge metrics and VERDICT: PASS.
        tap_clean, _ = web_mod.analyze_sticker_png(_capture_from_rgba(framed), 0.28, pil_image_mod)
        lp_clean, _ = web_mod.analyze_sticker_png(_capture_from_rgba(framed), 0.28, pil_image_mod)
        self.assertTrue(tap_clean["passed"], f"clean framed sticker failed: {tap_clean['failures']}")
        self.assertEqual(tap_clean["roiBorderClipPixels"], 0)
        self.assertLessEqual(tap_clean["rimDarkBleedRatio"], rbr.RIM_DARK_BLEED_MAX_RATIO)
        self.assertLessEqual(tap_clean["contourJaggednessTv"], rbr.CONTOUR_JAGGEDNESS_TV_MAX)
        obs_ok, scopes_ok = rbr.extract_web_observations(_make_web_report(positive_results=[_wrap_pos("e2e_clean", tap_clean, lp_clean)]))
        ev_ok = rbr.evaluate_ratchet(obs_ok, scopes_ok, [])
        self.assertEqual(ev_ok.verdict, "VERDICT: PASS")

        # Border-clipped sticker fails analyze_sticker_png and is intercepted as zero-tolerance roi_border_clip.
        tap_clip, _ = web_mod.analyze_sticker_png(_capture_from_rgba(clipped), 0.28, pil_image_mod)
        self.assertFalse(tap_clip["passed"])
        self.assertGreater(tap_clip["roiBorderClipPixels"], 0)
        obs_clip, scopes_clip = rbr.extract_web_observations(_make_web_report(positive_results=[_wrap_pos("e2e_clip", tap_clip, lp_clean)]))
        ev_clip = rbr.evaluate_ratchet(obs_clip, scopes_clip, [])
        self.assertEqual(ev_clip.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertIn("roi_border_clip", {v.category for v in ev_clip.zero_tolerance_violations})

        # External dark bleed patch fails analyze_sticker_png and is caught as rim_dark_bleed.
        tap_bleed, _ = web_mod.analyze_sticker_png(_capture_from_rgba(bleed), 0.28, pil_image_mod)
        self.assertFalse(tap_bleed["passed"])
        self.assertGreater(tap_bleed["rimDarkBleedRatio"], rbr.RIM_DARK_BLEED_MAX_RATIO)
        obs_bleed, scopes_bleed = rbr.extract_web_observations(_make_web_report(positive_results=[_wrap_pos("e2e_bleed", tap_bleed, lp_clean)]))
        ev_bleed = rbr.evaluate_ratchet(obs_bleed, scopes_bleed, [])
        self.assertEqual(ev_bleed.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertEqual([u.category for u in ev_bleed.unlisted_regressions], ["rim_dark_bleed"])

        # Jagged contour fails analyze_sticker_png and is caught as contour_jaggedness.
        tap_jag, _ = web_mod.analyze_sticker_png(_capture_from_rgba(jagged), 0.28, pil_image_mod)
        self.assertFalse(tap_jag["passed"])
        self.assertGreater(tap_jag["contourJaggednessTv"], rbr.CONTOUR_JAGGEDNESS_TV_MAX)
        obs_jag, scopes_jag = rbr.extract_web_observations(_make_web_report(positive_results=[_wrap_pos("e2e_jag", tap_jag, lp_clean)]))
        ev_jag = rbr.evaluate_ratchet(obs_jag, scopes_jag, [])
        self.assertEqual(ev_jag.verdict, "VERDICT: FAIL (REGRESSION)")
        self.assertEqual([u.category for u in ev_jag.unlisted_regressions], ["contour_jaggedness"])


if __name__ == "__main__":
    unittest.main()
