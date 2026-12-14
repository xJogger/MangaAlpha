"""Exercise speech-bubble magnifier WASM/U-Net cutout, baked overrideSrc, and no-WASM-SIMD admission gate."""

import argparse
import os
from pathlib import Path
import runpy
import subprocess
import tempfile

from playwright.sync_api import sync_playwright


helpers = runpy.run_path(str(Path(__file__).with_name("progress.e2e.py")))
SUPPORTED_E2E_BROWSERS = helpers["SUPPORTED_E2E_BROWSERS"]
temporary_server = helpers["temporary_server"]
launch_e2e_browser = helpers["launch_e2e_browser"]
ReaderFixture = helpers["ReaderFixture"]
bubble_magnifier_interactions_and_modes = helpers["bubble_magnifier_interactions_and_modes"]
bubble_magnifier_baked_levels_invert_override_src = helpers["bubble_magnifier_baked_levels_invert_override_src"]
bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch = helpers["bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "server",
        type=Path,
        nargs="?",
        default=None,
        help="Go server binary embedding the freshly built reader (auto-built if omitted)",
    )
    parser.add_argument(
        "--browser",
        choices=SUPPORTED_E2E_BROWSERS,
        default=None,
        help="Browser engine to launch (overrides FK115_E2E_BROWSER)",
    )
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="reader-bubble-e2e-") as directory, sync_playwright() as playwright:
        root = Path(directory)
        if args.server is not None:
            server_bin = args.server.resolve()
        else:
            repo_root = Path(__file__).resolve().parents[2]
            server_bin = root / "mangaalpha"
            env = dict(os.environ, CGO_ENABLED="0")
            subprocess.run(
                ["go", "build", "-o", str(server_bin), "./cmd/server"],
                cwd=str(repo_root),
                env=env,
                check=True,
            )
        with temporary_server(server_bin, root) as origin:
            browser_name, browser = launch_e2e_browser(playwright, args.browser)
            context = browser.new_context(base_url=origin, viewport={"width": 1100, "height": 800})
            fixture = ReaderFixture(
                context, origin, root / "comic", root / "data" / "fake-komga-115.db",
                browser_name=browser_name,
            )
            fixture.settings({
                "webUI_readingMode": "0",
                "webUI_readingDirection": "0",
                "webUI_shouldUseAutoWebtoonMode": "false",
                "webUI_shouldShowPageNumber": "true",
            })
            bubble_magnifier_interactions_and_modes(fixture)
            bubble_magnifier_baked_levels_invert_override_src(fixture)
            bubble_magnifier_no_wasm_simd_hidden_and_zero_fetch(fixture)
            context.close()
            browser.close()


if __name__ == "__main__":
    main()
