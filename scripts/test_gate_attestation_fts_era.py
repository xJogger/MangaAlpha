"""Dedicated unit tests for local_real_upgrade_canary fts_era track convergence limits."""

from __future__ import annotations

from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
LIB_DIR = REPO_ROOT / "scripts" / "lib"
if str(LIB_DIR) not in sys.path:
    sys.path.insert(0, str(LIB_DIR))

import gate_attestation  # noqa: E402


def _base_canary_metrics(**overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "sandbox_passed": True,
        "live_25600_passed": True,
        "sandbox_health_ms": 240,
        "live_health_ms": 190,
        "sandbox_core_migration_ms": 4200,
        "sandbox_aux_core_migration_ms": 1800,
        "sandbox_upgrade_gate_ms": 4200,
        "sandbox_full_fts_ms": 111340,
        "sandbox_warm_restart_ms": 210,
        "error_count": 0,
        "sqlite_busy_count": 0,
        "conservation_audit_passed": True,
        "thumbnail_http_probes_passed": True,
        "thumbnail_http_probes_checked": 2,
    }
    m.update(overrides)
    return m


def _fts_era_canary_metrics(**overrides: object) -> dict[str, object]:
    m = _base_canary_metrics(
        live_25600_upgraded=True,
        sandbox_core_migration_ms=365000,
        sandbox_upgrade_gate_ms=365000,
        sandbox_full_fts_ms=365000,
        tracks_executed=["adjacent", "cross_era_v470", "fts_era_v452"],
        historical_backup_tracks_passed=True,
        tracks_detail={
            "adjacent": {
                "passed": True,
                "core_migration_ms": 120000,
                "upgrade_gate_ms": 120000,
                "full_fts_ms": 120000,
            },
            "cross_era_v470": {
                "passed": True,
                "core_migration_ms": 240000,
                "upgrade_gate_ms": 240000,
                "full_fts_ms": 240000,
            },
            "fts_era_v452": {
                "passed": True,
                "core_migration_ms": 365000,
                "upgrade_gate_ms": 365000,
                "full_fts_ms": 365000,
            },
        },
    )
    m.update(overrides)
    return m


def _init_temp_git_repo(root: Path) -> tuple[Path, str]:
    repo = root / "repo"
    repo.mkdir(parents=True, exist_ok=True)
    for cmd in (
        ["git", "init", "-q", "-b", "main"],
        ["git", "config", "user.name", "Test Bot"],
        ["git", "config", "user.email", "test@example.invalid"],
    ):
        subprocess.run(cmd, cwd=repo, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    (repo / "README.md").write_text("seed\n", encoding="utf-8")
    subprocess.run(["git", "add", "README.md"], cwd=repo, check=True)
    subprocess.run(["git", "commit", "-q", "-m", "chore: seed"], cwd=repo, check=True)
    sha = subprocess.run(
        ["git", "rev-parse", "HEAD"], cwd=repo, check=True, stdout=subprocess.PIPE, text=True
    ).stdout.strip()
    return repo, sha


class TestCanaryFtsEraConvergenceLimits(unittest.TestCase):
    def test_constants_match_contract(self) -> None:
        self.assertEqual(gate_attestation.CANARY_STANDARD_CONVERGENCE_LIMIT_MS, 300000)
        self.assertEqual(gate_attestation.CANARY_FTS_ERA_CONVERGENCE_LIMIT_MS, 420000)
        self.assertEqual(gate_attestation.CANARY_FTS_ERA_TRACK_PREFIX, "fts_era")

    def test_without_fts_era_track_enforces_300000_ceiling(self) -> None:
        # Legacy receipt without tracks_* fields still caps all three convergence metrics at 300000 ms
        self.assertEqual(
            gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _base_canary_metrics(
                    sandbox_core_migration_ms=300000,
                    sandbox_upgrade_gate_ms=300000,
                    sandbox_full_fts_ms=300000,
                ),
            ),
            [],
        )
        for field in (
            "sandbox_core_migration_ms",
            "sandbox_upgrade_gate_ms",
            "sandbox_full_fts_ms",
        ):
            errs = gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _base_canary_metrics(**{field: 300001}),
            )
            self.assertTrue(errs, f"expected >300000 rejection for {field} without fts_era track")
            self.assertTrue(
                any(field in e and "300000" in e for e in errs),
                f"expected error for {field} mentioning 300000 ceiling, got {errs!r}",
            )

        # Standard dual-track receipt without fts_era still rejects 300001 ms
        for field in (
            "sandbox_core_migration_ms",
            "sandbox_upgrade_gate_ms",
            "sandbox_full_fts_ms",
        ):
            errs = gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _base_canary_metrics(
                    live_25600_upgraded=True,
                    tracks_executed=["adjacent", "cross_era_v470"],
                    historical_backup_tracks_passed=True,
                    tracks_detail={
                        "adjacent": {"passed": True, "core_migration_ms": 100000},
                        "cross_era_v470": {"passed": True, "core_migration_ms": 200000},
                    },
                    **{field: 300001},
                ),
            )
            self.assertTrue(
                any(field in e and "300000" in e for e in errs),
                f"expected standard dual-track rejection <= 300000 for {field}, got {errs!r}",
            )

        # Non-prefix track name containing 'fts_era' must NOT unlock 420000 ms ceiling
        errs_non_prefix = gate_attestation.validate_gate_metrics(
            "local_real_upgrade_canary",
            _base_canary_metrics(
                live_25600_upgraded=True,
                sandbox_core_migration_ms=300001,
                tracks_executed=["adjacent", "cross_era_v470", "custom_fts_era_v452"],
                historical_backup_tracks_passed=True,
                tracks_detail={
                    "adjacent": {"passed": True, "core_migration_ms": 100000},
                    "cross_era_v470": {"passed": True, "core_migration_ms": 200000},
                    "custom_fts_era_v452": {"passed": True, "core_migration_ms": 300001},
                },
            ),
        )
        self.assertTrue(
            any("sandbox_core_migration_ms" in e and "300000" in e for e in errs_non_prefix),
            errs_non_prefix,
        )
        self.assertTrue(
            any("custom_fts_era_v452" in e and "300000" in e for e in errs_non_prefix),
            errs_non_prefix,
        )

    def test_fts_era_v452_within_420000_passes_when_standard_tracks_within_300000(self) -> None:
        # 365000 ms for fts_era_v452 + standard tracks <= 300000 ms -> PASS
        self.assertEqual(
            gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _fts_era_canary_metrics(),
            ),
            [],
        )

        # Exact upper boundaries: standard tracks == 300000 ms, fts_era_v452 & top-level == 420000 ms -> PASS
        boundary_metrics = _fts_era_canary_metrics(
            sandbox_core_migration_ms=420000,
            sandbox_upgrade_gate_ms=420000,
            sandbox_full_fts_ms=420000,
            tracks_detail={
                "adjacent": {
                    "passed": True,
                    "core_migration_ms": 300000,
                    "upgrade_gate_ms": 300000,
                    "full_fts_ms": 300000,
                },
                "cross_era_v470": {
                    "passed": True,
                    "core_migration_ms": 300000,
                    "upgrade_gate_ms": None,
                    "full_fts_ms": 300000,
                },
                "fts_era_v452": {
                    "passed": True,
                    "core_migration_ms": 420000,
                    "upgrade_gate_ms": 420000,
                    "full_fts_ms": 420000,
                },
            },
        )
        self.assertEqual(
            gate_attestation.validate_gate_metrics("local_real_upgrade_canary", boundary_metrics),
            [],
        )

        # fts_era_v452 declared via tracks_executed without tracks_detail -> PASS
        no_detail = _fts_era_canary_metrics()
        del no_detail["tracks_detail"]
        self.assertEqual(
            gate_attestation.validate_gate_metrics("local_real_upgrade_canary", no_detail),
            [],
        )

        # End-to-end signed receipt verification passes with fts_era_v452 at 365000 ms
        with tempfile.TemporaryDirectory(prefix="ma-canary-fts-era-pass-") as td:
            root = Path(td)
            repo, sha = _init_temp_git_repo(root)
            receipts = root / "receipts"
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                _fts_era_canary_metrics(),
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            vr = gate_attestation.verify_receipts(
                receipts,
                sha,
                ["local_real_upgrade_canary"],
                repo=repo,
            )
            self.assertTrue(vr.verified, vr.to_dict())
            self.assertEqual(vr.passed_gates, ["local_real_upgrade_canary"])
            self.assertEqual(vr.failed_gates, [])

    def test_fts_era_v452_rejects_above_420000_and_invalid_values(self) -> None:
        # Top-level metrics > 420000 ms -> REJECT with 420000 ceiling
        for field in (
            "sandbox_core_migration_ms",
            "sandbox_upgrade_gate_ms",
            "sandbox_full_fts_ms",
        ):
            errs = gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _fts_era_canary_metrics(**{field: 420001}),
            )
            self.assertTrue(
                any(field in e and "420000" in e for e in errs),
                f"expected >420000 rejection for {field}, got {errs!r}",
            )

        # Sub-track fts_era_v452 > 420000 ms (even when top-level <= 420000) -> REJECT
        for sub_field in ("core_migration_ms", "upgrade_gate_ms", "full_fts_ms"):
            m = _fts_era_canary_metrics()
            td = dict(m["tracks_detail"])  # type: ignore[arg-type]
            fts_info = dict(td["fts_era_v452"])
            fts_info[sub_field] = 420001
            td["fts_era_v452"] = fts_info
            m["tracks_detail"] = td
            errs = gate_attestation.validate_gate_metrics("local_real_upgrade_canary", m)
            self.assertTrue(
                any("fts_era_v452" in e and sub_field in e and "420000" in e for e in errs),
                f"expected fts_era_v452.{sub_field} > 420000 rejection, got {errs!r}",
            )

        # Non-positive / NaN / Inf / bool / string values in fts_era_v452 sub-track -> REJECT
        for bad_val in (0, -1, float("nan"), float("inf"), True, "365000"):
            m = _fts_era_canary_metrics()
            td = dict(m["tracks_detail"])  # type: ignore[arg-type]
            fts_info = dict(td["fts_era_v452"])
            fts_info["core_migration_ms"] = bad_val
            td["fts_era_v452"] = fts_info
            m["tracks_detail"] = td
            errs = gate_attestation.validate_gate_metrics("local_real_upgrade_canary", m)
            self.assertTrue(
                any("fts_era_v452" in e and "core_migration_ms" in e for e in errs),
                f"expected rejection for fts_era_v452.core_migration_ms={bad_val!r}, got {errs!r}",
            )

    def test_fts_era_does_not_relax_standard_subtrack_300000_ceiling(self) -> None:
        # Fail-Closed: adjacent and cross_era_v470 stay capped at 300000 ms even when fts_era_v452 ran
        for std_track in ("adjacent", "cross_era_v470"):
            for sub_field in ("core_migration_ms", "upgrade_gate_ms", "full_fts_ms"):
                m = _fts_era_canary_metrics()
                td = dict(m["tracks_detail"])  # type: ignore[arg-type]
                info = dict(td[std_track])
                info[sub_field] = 310000
                td[std_track] = info
                m["tracks_detail"] = td
                errs = gate_attestation.validate_gate_metrics("local_real_upgrade_canary", m)
                self.assertTrue(
                    any(std_track in e and sub_field in e and "300000" in e for e in errs),
                    f"expected {std_track}.{sub_field}=310000 rejection <= 300000, got {errs!r}",
                )

            # Invalid non-positive / non-finite values in standard sub-tracks also rejected
            for bad_val in (0, -10, float("nan"), float("inf"), False):
                m = _fts_era_canary_metrics()
                td = dict(m["tracks_detail"])  # type: ignore[arg-type]
                info = dict(td[std_track])
                info["full_fts_ms"] = bad_val
                td[std_track] = info
                m["tracks_detail"] = td
                errs = gate_attestation.validate_gate_metrics("local_real_upgrade_canary", m)
                self.assertTrue(
                    any(std_track in e and "full_fts_ms" in e for e in errs),
                    f"expected rejection for {std_track}.full_fts_ms={bad_val!r}, got {errs!r}",
                )

        # End-to-end signed receipt verification MUST reject adjacent=310000 even with valid fts_era_v452=365000
        with tempfile.TemporaryDirectory(prefix="ma-canary-fts-era-fail-") as td_dir:
            root = Path(td_dir)
            repo, sha = _init_temp_git_repo(root)
            receipts = root / "receipts"
            m = _fts_era_canary_metrics()
            td = dict(m["tracks_detail"])  # type: ignore[arg-type]
            adj = dict(td["adjacent"])
            adj["core_migration_ms"] = 310000
            td["adjacent"] = adj
            m["tracks_detail"] = td
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                m,
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            vr = gate_attestation.verify_receipts(
                receipts,
                sha,
                ["local_real_upgrade_canary"],
                repo=repo,
            )
            self.assertFalse(vr.verified)
            self.assertEqual(vr.failed_gates, ["local_real_upgrade_canary"])
            self.assertIn("adjacent", vr.invalid_reasons["local_real_upgrade_canary"])
            self.assertIn("300000", vr.invalid_reasons["local_real_upgrade_canary"])

    def test_fts_era_preserves_aux_health_and_warm_restart_limits(self) -> None:
        # Exact upper bounds of fixed limits still PASS alongside fts_era_v452
        self.assertEqual(
            gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _fts_era_canary_metrics(
                    sandbox_aux_core_migration_ms=20000,
                    sandbox_health_ms=3000,
                    live_health_ms=3000,
                    sandbox_warm_restart_ms=3000,
                ),
            ),
            [],
        )

        # Exceeding aux (20000) or health/warm_restart (3000) is STILL rejected even with fts_era_v452
        for field, bad_val, expected_cap in (
            ("sandbox_aux_core_migration_ms", 20001, "20000"),
            ("sandbox_health_ms", 3001, "3000"),
            ("live_health_ms", 3001, "3000"),
            ("sandbox_warm_restart_ms", 3001, "3000"),
        ):
            errs = gate_attestation.validate_gate_metrics(
                "local_real_upgrade_canary",
                _fts_era_canary_metrics(**{field: bad_val}),
            )
            self.assertTrue(
                any(field in e and expected_cap in e for e in errs),
                f"expected fixed-cap rejection for {field}={bad_val} (cap {expected_cap}), got {errs!r}",
            )

    def test_tracks_detail_fts_era_alone_cannot_bypass_multitrack_contract(self) -> None:
        # Supplying tracks_detail with fts_era_v452 without tracks_executed & historical_backup_tracks_passed fails
        errs = gate_attestation.validate_gate_metrics(
            "local_real_upgrade_canary",
            _base_canary_metrics(
                sandbox_core_migration_ms=365000,
                sandbox_upgrade_gate_ms=365000,
                sandbox_full_fts_ms=365000,
                tracks_detail={
                    "fts_era_v452": {"passed": True, "core_migration_ms": 365000},
                },
            ),
        )
        self.assertTrue(
            any("historical_backup_tracks_passed" in e for e in errs),
            errs,
        )
        self.assertTrue(
            any("tracks_executed" in e for e in errs),
            errs,
        )


if __name__ == "__main__":
    unittest.main()
