#!/usr/bin/env python3
"""Unit tests for scripts/verify-complexity-ratchet.py (CH-01)."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "scripts" / "verify-complexity-ratchet.py"


def _load_module():
    spec = importlib.util.spec_from_file_location("verify_complexity_ratchet_mod", SCRIPT_PATH)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


MOD = _load_module()


def _run_cli(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT_PATH), *args],
        capture_output=True,
        text=True,
        check=False,
    )


def _assert_ch12_schema(tc: unittest.TestCase, payload: dict) -> None:
    tc.assertEqual(payload["schema_version"], 1)
    tc.assertEqual(payload["tool"], "verify-complexity-ratchet")
    tc.assertIn(payload["status"], {"passed", "partial", "failed"})
    tc.assertEqual(payload["ok"], payload["status"] != "failed")
    summary = payload["summary"]
    tc.assertEqual(summary["total_findings"], len(payload["findings"]))
    tc.assertEqual(summary["fixable"] + summary["non_fixable"], summary["total_findings"])
    tc.assertEqual(summary["notes"], len(payload["notes"]))
    tc.assertEqual(
        payload["stop_condition_met"],
        payload["status"] != "failed" and summary["fixable"] == 0,
    )
    tc.assertIsInstance(payload["metadata"], dict)


class GoComplexityTests(unittest.TestCase):
    def test_strings_and_comments_do_not_inflate_go_score(self) -> None:
        src = '''package sample

// if for switch select && || goto break label
/* if (a && b) { for { switch { } } } */
func CleanFunction(a int) string {
    s1 := "if a && b || c { for i := 0; i < 10; i++ {} }"
    s2 := `
        if x {
            for y {
                switch z {
                case 1:
                }
            }
        }
    `
    r := '{'
    _ = r
    return s1 + s2
}
'''
        fns = MOD.analyze_go_file("internal/sample/clean.go", src)
        self.assertEqual(len(fns), 1)
        self.assertEqual(fns[0].func_key, "CleanFunction")
        self.assertEqual(fns[0].metrics.score, 0)

    def test_go_nesting_else_if_logic_closures_and_recursion(self) -> None:
        src = """package sample

type Store struct{}

func (s *Store) ComplexMethod(a, b, c bool, n int) int {
    if a && b && c {            // +1 (if) +1 (&&)
        for i := 0; i < n; i++ { // +2 (for at nest 1)
            if i > 2 || i < 0 {  // +3 (if at nest 2) +1 (||)
                goto done        // +1 (goto)
            } else if i == 1 {   // +1 (else if)
                fn := func() {   // +0 (closure raises nest to 4 inside)
                    if a {       // +1 + 4 = +5
                        _ = s.ComplexMethod(false, false, false, 0) // +1 (direct recursion)
                    }
                }
                fn()
            } else {             // +1 (else)
                return 1
            }
        }
    }
done:
    return 0
}
"""
        fns = MOD.analyze_go_file("internal/sample/store.go", src)
        self.assertEqual(len(fns), 1)
        fn = fns[0]
        self.assertEqual(fn.func_key, "(*Store).ComplexMethod")
        # 1+1 + 2 + 3+1 + 1 + 1 + 5 + 1 + 1 = 17
        self.assertEqual(fn.metrics.score, 17)
        self.assertTrue(fn.metrics.recursion)
        self.assertGreaterEqual(fn.metrics.max_nesting, 4)

    def test_go_labeled_break_and_generic_signature_with_struct_return(self) -> None:
        src = """package sample

func Scan[T any](items []T) struct{ ok bool } {
outer:
    for range items {       // +1
        for range items {   // +2
            break outer     // +1
        }
    }
    return struct{ ok bool }{ok: true}
}
"""
        fns = MOD.analyze_go_file("internal/sample/gen.go", src)
        self.assertEqual(len(fns), 1)
        self.assertEqual(fns[0].func_key, "Scan")
        self.assertEqual(fns[0].metrics.score, 4)

    def test_go_control_header_composite_literals_preserve_nesting(self) -> None:
        src = """package sample

type myStruct struct{ X int }
type opts struct{ A int }

func BaselineSlice(a, b bool) {
    items := []string{"a", "b"}
    for _, s := range items {
        _ = s
        if a {
            if b {}
        }
    }
}

func InlineSlice(a, b bool) {
    for _, s := range []string{"a", "b"} {
        _ = s
        if a {
            if b {}
        }
    }
}

func InlineMap(a, b bool) {
    for k := range map[string]int{"a": 1} {
        _ = k
        if a {
            if b {}
        }
    }
}

func InlineAnonStructSlice(a, b bool) {
    for _, x := range []struct{ A int }{{A: 1}} {
        _ = x
        if a {
            if b {}
        }
    }
}

func InlineStructCmpBaseline(x myStruct, b bool) {
    want := myStruct{X: 1}
    if x == want {
        if b {}
    }
}

func InlineStructCmp(x myStruct, b bool) {
    if x == myStruct{X: 1} {
        if b {}
    }
}

func InlineInitCompositeAndCall(fn func(opts) error, m map[myStruct]bool, a, b bool) {
    if x := []int{1, 2}; len(x) > 0 {
        if a {}
    }
    if err := fn(opts{A: 1}); err != nil {
        if b {}
    }
    if m[myStruct{X: 1}] {
        if a {}
    }
}

func InlineFuncSliceRange(a, b bool) {
    for _, fn := range []func(){func() {}} {
        _ = fn
        if a {
            if b {}
        }
    }
}

func OneLinerIfSemicolon(a, b bool, f, g func()) {
    if a { f() }; if b { g() }
}
"""
        fns = MOD.analyze_go_file("internal/sample/headers.go", src)
        by_name = {f.func_key: f.metrics.score for f in fns}
        self.assertEqual(by_name["BaselineSlice"], 6)
        self.assertEqual(by_name["InlineSlice"], by_name["BaselineSlice"])
        self.assertEqual(by_name["InlineMap"], by_name["BaselineSlice"])
        self.assertEqual(by_name["InlineAnonStructSlice"], by_name["BaselineSlice"])
        self.assertEqual(by_name["InlineFuncSliceRange"], by_name["BaselineSlice"])
        self.assertEqual(by_name["InlineStructCmpBaseline"], 3)
        self.assertEqual(by_name["InlineStructCmp"], by_name["InlineStructCmpBaseline"])
        # Three independent `if { if {} }` blocks: 3 + 3 + 3 = 9
        self.assertEqual(by_name["InlineInitCompositeAndCall"], 9)
        # Two sibling one-liner ifs separated by `;`: 1 + 1 = 2
        self.assertEqual(by_name["OneLinerIfSemicolon"], 2)


class JsTsComplexityTests(unittest.TestCase):
    def test_js_strings_comments_regex_and_template_literals(self) -> None:
        src = r"""
// if (a && b) { while (c) { x ? y : z } }
/* for (;;) { switch (x) {} } */
export function sanitize(input?: string): string {
    const s = "if (a && b) { for (;;) {} }";
    const re = /if|for|&&|\|\||['"`]/g;
    const tpl = `if (x && y) { return ${input?.trim() ?? ''}; }`;
    return re.test(s) ? tpl : s;
}
"""
        fns = MOD.analyze_js_file("web/reader/host/sample.ts", src)
        self.assertEqual(len(fns), 1)
        self.assertEqual(fns[0].func_key, "sanitize")
        # Only the single real ternary `re.test(s) ? tpl : s` counts (+1); `?:`, `?.`, `??` do not.
        self.assertEqual(fns[0].metrics.score, 1)

    def test_js_iife_unwrapping_class_and_arrow_functions(self) -> None:
        src = """
(function (MA) {
  'use strict';

  function renderPanel(a, b, c) {
    if (a && b || c) {         // +1 (if) +1 (&&) +1 (||) = 3
      for (const x of [1]) {   // +2 (nest 1)
        try {
          do {                 // +3 (nest 2)
            if (x > 0) return x ? 1 : 2; // if (+4, nest 3) + ternary (+5, nest 4)
          } while (false);     // trailing do-while does NOT add +1
        } catch (e) {          // +3 (nest 2)
          console.error(e);
        }
      }
    }
  }

  const helperArrow = (v) => {
    return v > 0 ? v : 0; // +1
  };
})(window.__MA_INTERNAL__);
"""
        fns = MOD.analyze_js_file("internal/httpserver/static/ui/src/demo.js", src)
        by_name = {f.func_key: f for f in fns}
        self.assertIn("renderPanel", by_name)
        self.assertIn("helperArrow", by_name)
        self.assertEqual(by_name["helperArrow"].metrics.score, 1)
        # 3 + 2 + 3 + 4 + 5 + 3 = 20
        self.assertEqual(by_name["renderPanel"].metrics.score, 20)

    def test_ts_class_methods_and_object_methods(self) -> None:
        src = """
export class Engine {
  public async run(x: number): Promise<{ ok: boolean }> {
    if (x > 0) {      // +1
      return { ok: true };
    } else if (x < 0) { // +1
      return this.run(-x); // +1 recursion
    }
    return { ok: false };
  }
}

export const Handlers = {
  handle(flag?: boolean) {
    return flag ? 1 : 0; // +1
  },
};
"""
        fns = MOD.analyze_js_file("web/reader/host/engine.ts", src)
        by_name = {f.func_key: f.metrics.score for f in fns}
        self.assertEqual(by_name["Engine.run"], 3)
        self.assertEqual(by_name["Handlers.handle"], 1)

    def test_js_member_access_and_object_keys_do_not_inflate_score(self) -> None:
        src = """
export function promiseCatchHelper(x, p, obj) {
    const a = Promise.resolve(x).catch((e) => e);
    const hasCatch = typeof p.catch === 'function';
    const opt = obj?.if;
    const mapping = { if: 1, else: 2, for: 3, while: 4, do: 5, switch: 6, catch: 7 };
    return [a, hasCatch, opt, mapping];
}

export function guardedCatch(p) {
    if (p && typeof p.catch === 'function') p.catch(() => {});
}
"""
        fns = MOD.analyze_js_file("web/reader/host/promise.ts", src)
        by_name = {f.func_key: f.metrics.score for f in fns}
        self.assertEqual(by_name["promiseCatchHelper"], 0)
        # Only `if` (+1) and `&&` (+1) count; `p.catch` must not count as `catch` or break `&&`.
        self.assertEqual(by_name["guardedCatch"], 2)

    def test_js_regex_after_control_paren_and_block_brace_does_not_swallow_code(self) -> None:
        src = """
export function regexAfterControlAndBlock(cond, s, a, b, obj) {
    if (cond) /`/.test(s);
    {
        const n = obj.if(1) / 2;
        const m = obj?.if(2) / 2;
        void (n + m);
    }
    /`/.test(s);
    if (a && b) {
        return 1;
    }
    return 0;
}
"""
        fns = MOD.analyze_js_file("web/reader/host/regex_edge.ts", src)
        self.assertEqual(len(fns), 1)
        self.assertEqual(fns[0].func_key, "regexAfterControlAndBlock")
        # `if (cond)` (+1) + `if (a && b)` (+1 + 1 = +2) -> 3
        self.assertEqual(fns[0].metrics.score, 3)


def _make_complex_go_func(name: str, extra_branches: int) -> str:
    body_lines = [
        "    if a {",
        "        for i := 0; i < 3; i++ {",
        "            if b && c || d {",
    ]
    for k in range(extra_branches):
        body_lines.append(f"                if i == {k} {{ x += {k} }}")
    body_lines.extend(
        [
            "            }",
            "        }",
            "    }",
            "    return x",
        ]
    )
    return f"func {name}(a, b, c, d bool, x int) int {{\n" + "\n".join(body_lines) + "\n}\n"


class ComplexityRatchetCLITests(unittest.TestCase):
    def test_new_exceeded_regression_tighten_and_no_raise(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            go_dir = repo / "internal" / "demo"
            go_dir.mkdir(parents=True)
            js_dir = repo / "web" / "reader" / "host"
            js_dir.mkdir(parents=True)

            # Ignored files must not be scanned
            (go_dir / "ignored_test.go").write_text(
                "package demo\n" + _make_complex_go_func("HugeTest", 20),
                encoding="utf-8",
            )
            (go_dir / "foo_generated.go").write_text(
                "package demo\n" + _make_complex_go_func("HugeGen", 20),
                encoding="utf-8",
            )

            # One legacy function exceeding threshold=10, plus one legacy function that will be deleted
            demo_go = go_dir / "demo.go"
            demo_go.write_text(
                "package demo\n\n"
                + _make_complex_go_func("LegacyAlpha", 4)
                + "\n"
                + _make_complex_go_func("LegacyBeta", 3),
                encoding="utf-8",
            )

            ratchet = repo / "scripts" / "complexity_ratchet.json"

            # 1. Write baseline with threshold=10
            res_init = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--threshold", "10", "--write-baseline", "--json")
            self.assertEqual(res_init.returncode, 0, res_init.stderr)
            init_data = json.loads(res_init.stdout)
            _assert_ch12_schema(self, init_data)
            self.assertEqual(init_data["status"], "passed")

            ratchet_json = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertIn("internal/demo/demo.go::LegacyAlpha", ratchet_json["entries"])
            self.assertIn("internal/demo/demo.go::LegacyBeta", ratchet_json["entries"])
            self.assertEqual(len(ratchet_json["entries"]), 2)
            alpha_base = ratchet_json["entries"]["internal/demo/demo.go::LegacyAlpha"]

            # 2. Clean pass right after baseline
            res_ok = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_ok.returncode, 0)
            ok_data = json.loads(res_ok.stdout)
            _assert_ch12_schema(self, ok_data)
            self.assertEqual(ok_data["status"], "passed")
            self.assertTrue(ok_data["stop_condition_met"])

            # 3. Add a NEW over-threshold function -> FAIL with all 3 remediation prescriptions
            demo_go.write_text(
                demo_go.read_text(encoding="utf-8") + "\n" + _make_complex_go_func("BrandNewMonster", 5),
                encoding="utf-8",
            )
            res_new = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_new.returncode, 1)
            new_data = json.loads(res_new.stdout)
            _assert_ch12_schema(self, new_data)
            self.assertEqual(new_data["status"], "failed")
            self.assertFalse(new_data["stop_condition_met"])
            self.assertEqual(new_data["summary"]["fixable"], 1)
            finding = new_data["findings"][0]
            self.assertEqual(finding["code"], "COMPLEXITY_EXCEEDED")
            self.assertIn("early-return", finding["hint"])
            self.assertIn("table-driven", finding["hint"])
            self.assertIn("narrow enum", finding["hint"])
            self.assertIn("卫语句早退", finding["hint"])
            self.assertIn("表驱动分发", finding["hint"])
            self.assertIn("窄枚举", finding["hint"])

            # 4. Regress LegacyAlpha AND run --tighten -> must NOT raise LegacyAlpha or add BrandNewMonster!
            demo_go.write_text(
                "package demo\n\n"
                + _make_complex_go_func("LegacyAlpha", 7)
                + "\n"
                + _make_complex_go_func("LegacyBeta", 3),
                encoding="utf-8",
            )
            res_reg = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_reg.returncode, 1)
            reg_data = json.loads(res_reg.stdout)
            _assert_ch12_schema(self, reg_data)
            self.assertEqual(reg_data["findings"][0]["code"], "COMPLEXITY_REGRESSION")
            # Ratchet ceiling for LegacyAlpha must remain unchanged (never raised!)
            after_reg = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertEqual(after_reg["entries"]["internal/demo/demo.go::LegacyAlpha"], alpha_base)

            # 5. Improve LegacyAlpha (still > 10) and delete LegacyBeta -> PASS with notes, then --tighten shrinks
            demo_go.write_text(
                "package demo\n\n" + _make_complex_go_func("LegacyAlpha", 2),
                encoding="utf-8",
            )
            res_note = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_note.returncode, 0)
            note_data = json.loads(res_note.stdout)
            _assert_ch12_schema(self, note_data)
            self.assertEqual(note_data["summary"]["fixable"], 0)
            self.assertTrue(note_data["stop_condition_met"])
            self.assertEqual(len(note_data["notes"]), 2)
            self.assertTrue(all(n["code"] == "RATCHET_CAN_TIGHTEN" for n in note_data["notes"]))

            res_tighten = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_tighten.returncode, 0)
            tightened = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertNotIn("internal/demo/demo.go::LegacyBeta", tightened["entries"])
            self.assertLess(tightened["entries"]["internal/demo/demo.go::LegacyAlpha"], alpha_base)

            # 6. Drop LegacyAlpha <= threshold -> --tighten removes entry completely
            demo_go.write_text("package demo\n\nfunc LegacyAlpha() int { return 1 }\n", encoding="utf-8")
            res_zero = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_zero.returncode, 0)
            self.assertEqual(json.loads(ratchet.read_text(encoding="utf-8"))["entries"], {})

    def test_mobile_go_root_is_scanned(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            mobile_dir = repo / "mobile"
            mobile_dir.mkdir(parents=True)
            (mobile_dir / "bridge.go").write_text(
                "package mobile\n\n" + _make_complex_go_func("MobileBridgeHeavy", 5),
                encoding="utf-8",
            )
            ratchet = repo / "scripts" / "complexity_ratchet.json"
            ratchet.parent.mkdir(parents=True)
            ratchet.write_text('{"schema_version": 1, "threshold": 10, "entries": {}}\n', encoding="utf-8")

            res = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["findings"][0]["file"], "mobile/bridge.go")
            self.assertEqual(data["findings"][0]["code"], "COMPLEXITY_EXCEEDED")

    def test_real_repository_passes(self) -> None:
        res = _run_cli("--json")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        data = json.loads(res.stdout)
        _assert_ch12_schema(self, data)
        self.assertEqual(data["status"], "passed")
        self.assertTrue(data["ok"])
        self.assertTrue(data["stop_condition_met"])
        self.assertEqual(data["summary"]["fixable"], 0)
        self.assertGreater(data["metadata"]["scanned_files"], 100)
        self.assertGreater(data["metadata"]["scanned_functions"], 1000)
        # Ensure mobile/*.go is actively included in production scans
        files, _ = MOD.discover_source_files(REPO_ROOT)
        self.assertTrue(any(rel.startswith("mobile/") for rel, _, _ in files))


if __name__ == "__main__":
    unittest.main()
