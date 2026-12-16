"""Unit tests for pure-stdlib PNG decoding, contact sheets, UIAutomator XML, and viewport geometry."""

from __future__ import annotations

from pathlib import Path
import struct
import tempfile
import unittest
import zlib

from android_harness.png_io import (
    MAX_SHEET_HEIGHT,
    MAX_SHEET_WIDTH,
    build_contact_sheet,
    decode_png_struct,
    encode_png_rgb,
    make_comic_page_png,
    read_image_dimensions,
    unfilter_scanline,
    verify_png_screenshot,
)
from android_harness.real_bubble_runner import (
    find_any_bubble_overlay,
    find_page_actions_sheet,
    map_normalized_to_screen,
)
from android_harness.ui_xml import (
    detect_reader_viewport_bounds,
    find_editable_nodes,
    find_field_below_label,
    find_node_by_text,
    parse_reader_page_indicator,
    parse_ui_nodes,
)


def make_synthetic_png_bytes(width: int, height: int, seed: int = 1) -> bytes:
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


def make_synthetic_jpeg_header(width: int, height: int) -> bytes:
    sof_body = struct.pack(">BHHB", 8, height, width, 3) + b"\x01\x11\x00\x02\x11\x01\x03\x11\x01"
    return b"\xff\xd8\xff\xc0" + struct.pack(">H", len(sof_body) + 2) + sof_body + b"\xff\xd9" + (b"\x00" * 16)


def make_synthetic_webp_vp8x_header(width: int, height: int) -> bytes:
    payload = b"\x00\x00\x00\x00" + (width - 1).to_bytes(3, "little") + (height - 1).to_bytes(3, "little")
    return b"RIFF" + struct.pack("<I", 4 + 8 + len(payload)) + b"WEBP" + b"VP8X" + struct.pack("<I", len(payload)) + payload


class PngAndUiTests(unittest.TestCase):
    def test_png_verification_and_blank_rejection(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-emu-png-test-") as td:
            valid_png = Path(td) / "valid.png"
            valid_png.write_bytes(make_comic_page_png(1, width=320, height=480))
            stats = verify_png_screenshot(valid_png, "valid")
            self.assertEqual(stats["width"], 320)
            self.assertEqual(stats["height"], 480)
            self.assertGreaterEqual(stats["lumaSpan"], 32)

            w, h = 240, 320
            raw = b"".join(b"\x00" + (b"\xff\xff\xff" * w) for _ in range(h))

            def chunk(kind: bytes, payload: bytes) -> bytes:
                return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

            blank_bytes = (
                b"\x89PNG\r\n\x1a\n"
                + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
                + chunk(b"IDAT", zlib.compress(raw))
                + chunk(b"IEND", b"")
            )
            blank_png = Path(td) / "blank.png"
            blank_png.write_bytes(blank_bytes)
            with self.assertRaises(RuntimeError):
                verify_png_screenshot(blank_png, "blank")

    def test_png_unfilter_scanline_all_filter_types(self) -> None:
        bpp = 3
        stride = 6
        prev = bytearray([10, 20, 30, 40, 50, 60])
        raw = memoryview(bytes([5, 10, 15, 20, 25, 30]))

        self.assertEqual(list(unfilter_scanline(0, raw, prev, bpp, stride)), [5, 10, 15, 20, 25, 30])
        self.assertEqual(list(unfilter_scanline(1, raw, prev, bpp, stride)), [5, 10, 15, 25, 35, 45])
        self.assertEqual(list(unfilter_scanline(2, raw, prev, bpp, stride)), [15, 30, 45, 60, 75, 90])
        self.assertEqual(list(unfilter_scanline(3, raw, prev, bpp, stride)), [10, 20, 30, 45, 60, 75])
        self.assertEqual(list(unfilter_scanline(4, raw, prev, bpp, stride)), [15, 30, 45, 60, 75, 90])
        with self.assertRaises(RuntimeError):
            unfilter_scanline(9, raw, prev, bpp, stride)

    def test_image_dimension_parsers_png_jpeg_webp(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-rb-dims-") as td:
            root = Path(td)
            png_p = root / "a.png"
            png_p.write_bytes(make_synthetic_png_bytes(640, 960, seed=1))
            self.assertEqual(read_image_dimensions(png_p), (640, 960))

            jpg_p = root / "b.jpg"
            jpg_p.write_bytes(make_synthetic_jpeg_header(1200, 1750))
            self.assertEqual(read_image_dimensions(jpg_p), (1200, 1750))

            webp_p = root / "c.webp"
            webp_p.write_bytes(make_synthetic_webp_vp8x_header(1080, 1520))
            self.assertEqual(read_image_dimensions(webp_p), (1080, 1520))

    def test_contact_sheet_generation_bounds_and_headers(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-rb-sheet-test-") as td:
            root = Path(td)
            tiles = []
            for i in range(10):
                p = root / f"shot_{i:02d}.png"
                p.write_bytes(make_synthetic_png_bytes(360, 800, seed=i + 1))
                tiles.append({
                    "path": str(p),
                    "label": f"CASE {i + 1} P{i + 1}",
                    "status": "fail" if i == 9 else "pass",
                })
            sheet_path = root / "android_emu_sheet.png"
            meta = build_contact_sheet(tiles, sheet_path, force_pure_python=True, commit_sha="abc1234")
            self.assertLessEqual(meta["width"], MAX_SHEET_WIDTH)
            self.assertLessEqual(meta["height"], MAX_SHEET_HEIGHT)
            self.assertEqual(meta["tileCount"], 10)
            self.assertEqual(meta["commit"], "abc1234")
            self.assertEqual(meta["bannerHeight"], 40)
            stats = verify_png_screenshot(
                sheet_path,
                "android_emu_sheet",
                min_luma_span=24,
                min_non_dominant=0.003,
                min_content_non_dominant=0.002,
            )
            self.assertEqual(stats["width"], meta["width"])
            self.assertEqual(stats["height"], meta["height"])
            self.assertLessEqual(stats["width"], MAX_SHEET_WIDTH)
            self.assertLessEqual(stats["height"], MAX_SHEET_HEIGHT)

            sw, _sh, _ct, bpp, _pal, raw_px, _ = decode_png_struct(sheet_path, "sheet_color_check")
            stride = sw * bpp
            banner_h = meta["bannerHeight"]
            off_banner_bg = 4 * (1 + stride) + 1 + 4 * bpp
            self.assertEqual((raw_px[off_banner_bg], raw_px[off_banner_bg + 1], raw_px[off_banner_bg + 2]), (16, 22, 30))
            off_banner_div = (banner_h - 2) * (1 + stride) + 1 + 4 * bpp
            self.assertEqual((raw_px[off_banner_div], raw_px[off_banner_div + 1], raw_px[off_banner_div + 2]), (56, 68, 84))

            banner_white_px = 0
            for by in range(banner_h - 2):
                row_base = by * (1 + stride) + 1
                for bx in range(sw):
                    off = row_base + bx * bpp
                    if (raw_px[off], raw_px[off + 1], raw_px[off + 2]) == (245, 248, 252):
                        banner_white_px += 1
            self.assertGreater(banner_white_px, 200, "expected rendered commit banner text pixels")

            off0 = (banner_h + 16) * (1 + stride) + 1 + 16 * bpp
            self.assertEqual((raw_px[off0], raw_px[off0 + 1], raw_px[off0 + 2]), (30, 126, 62))
            tile_w = meta["tileImageWidth"] + 4
            tile_h = meta["tileImageHeight"] + 34 + 4
            tx9 = 16 + 1 * (tile_w + 12)
            ty9 = banner_h + 16 + 2 * (tile_h + 12)
            off9 = ty9 * (1 + stride) + 1 + tx9 * bpp
            self.assertEqual((raw_px[off9], raw_px[off9 + 1], raw_px[off9 + 2]), (188, 42, 42))

            tall_tiles = []
            for i in range(4):
                tp = root / f"tall_{i}.png"
                tp.write_bytes(make_synthetic_png_bytes(1080, 2400, seed=i + 20))
                tall_tiles.append({"path": str(tp), "label": f"TALL {i}", "status": "pass"})
            tall_meta = build_contact_sheet(tall_tiles, root / "tall_sheet.png", force_pure_python=True, commit_sha="abc1234")
            self.assertLessEqual(tall_meta["width"], MAX_SHEET_WIDTH)
            self.assertLessEqual(tall_meta["height"], MAX_SHEET_HEIGHT)

    def test_ui_node_parsing_and_reader_helpers(self) -> None:
        sample_xml = (
            '<hierarchy rotation="0">'
            '<node text="服务器地址" content-desc="" class="android.widget.TextView" package="pkg" '
            'clickable="false" focusable="false" bounds="[40,140][400,190]" />'
            '<node text="" content-desc="" class="android.widget.EditText" package="pkg" '
            'clickable="true" focusable="true" editable="true" bounds="[40,200][1000,320]" />'
            '<node text="连接检测" content-desc="" class="android.widget.Button" package="pkg" '
            'clickable="true" focusable="true" bounds="[40,360][1000,480]" />'
            "</hierarchy>"
        )
        nodes = parse_ui_nodes(sample_xml)
        self.assertEqual(len(find_editable_nodes(nodes)), 1)
        btn = find_node_by_text(nodes, "连接检测")
        self.assertIsNotNone(btn)
        self.assertEqual(btn["cx"], 520)
        field = find_field_below_label(nodes, "服务器地址", 1080, 1920)
        self.assertIsNotNone(field)
        self.assertEqual(field["bounds"], (40, 200, 1000, 320))

        reader_xml = (
            '<hierarchy rotation="0">'
            '<node text="" content-desc="" class="com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView" '
            'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[0,48][1080,2352]" />'
            '<node text="3 / 9" content-desc="" class="android.widget.TextView" '
            'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[480,2280][600,2330]" />'
            '<node text="" content-desc="原位放大的漫画气泡" class="android.view.View" '
            'package="io.github.xjogger.mangaalpha" clickable="true" bounds="[120,400][960,1100]" />'
            '<node text="第 3 页" content-desc="" class="android.widget.TextView" '
            'package="io.github.xjogger.mangaalpha" clickable="false" bounds="[40,1500][300,1560]" />'
            '<node text="保存到相册" content-desc="" class="android.widget.TextView" '
            'package="io.github.xjogger.mangaalpha" clickable="true" bounds="[40,1600][600,1680]" />'
            "</hierarchy>"
        )
        r_nodes = parse_ui_nodes(reader_xml)
        self.assertEqual(detect_reader_viewport_bounds(r_nodes, 1080, 2400), (0, 48, 1080, 2352))
        self.assertEqual(parse_reader_page_indicator(r_nodes, 9), (3, 9))
        self.assertIsNotNone(find_any_bubble_overlay(r_nodes))
        self.assertIsNotNone(find_page_actions_sheet(r_nodes, expected_page=3))
        self.assertIsNone(find_page_actions_sheet(r_nodes, expected_page=4))

    def test_fit_screen_coordinate_mapping_and_zones(self) -> None:
        vp = (0, 60, 1080, 2340)
        pt = map_normalized_to_screen(0.5, 0.5, 800, 1200, vp)
        self.assertEqual((pt["x"], pt["y"]), (540, 1200))
        self.assertEqual(pt["zone"], "center")

        pt_top = map_normalized_to_screen(0.1, 0.0, 800, 1200, vp)
        self.assertEqual(pt_top["x"], 108)
        self.assertEqual(pt_top["y"], 390)
        self.assertEqual(pt_top["zone"], "left_edge")

        pt_right = map_normalized_to_screen(0.85, 0.75, 800, 1200, vp)
        self.assertEqual(pt_right["zone"], "right_edge")


if __name__ == "__main__":
    unittest.main()
