"""Pure-stdlib PNG decoding/encoding, screenshot verification, image dimension parsing, and contact sheets."""

from __future__ import annotations

import math
from pathlib import Path
import re
import struct
import zlib

MAX_SHEET_WIDTH = 1800
MAX_SHEET_HEIGHT = 2400

# Compact 5x7 ASCII bitmap font (rows as 5-bit integers, MSB on left).
_FONT_5X7: dict[str, tuple[int, ...]] = {
    " ": (0, 0, 0, 0, 0, 0, 0),
    "!": (4, 4, 4, 4, 4, 0, 4),
    "%": (25, 25, 2, 4, 8, 19, 19),
    "(": (2, 4, 8, 8, 8, 4, 2),
    ")": (8, 4, 2, 2, 2, 4, 8),
    "+": (0, 4, 4, 31, 4, 4, 0),
    "-": (0, 0, 0, 31, 0, 0, 0),
    ".": (0, 0, 0, 0, 0, 12, 12),
    "/": (1, 1, 2, 4, 8, 16, 16),
    ":": (0, 12, 12, 0, 12, 12, 0),
    "=": (0, 0, 31, 0, 31, 0, 0),
    "[": (14, 8, 8, 8, 8, 8, 14),
    "]": (14, 2, 2, 2, 2, 2, 14),
    "_": (0, 0, 0, 0, 0, 0, 31),
    "|": (4, 4, 4, 4, 4, 4, 4),
    "0": (14, 17, 19, 21, 25, 17, 14),
    "1": (4, 12, 4, 4, 4, 4, 14),
    "2": (14, 17, 1, 2, 4, 8, 31),
    "3": (30, 1, 1, 14, 1, 1, 30),
    "4": (2, 6, 10, 18, 31, 2, 2),
    "5": (31, 16, 30, 1, 1, 17, 14),
    "6": (14, 16, 30, 17, 17, 17, 14),
    "7": (31, 1, 2, 4, 8, 8, 8),
    "8": (14, 17, 17, 14, 17, 17, 14),
    "9": (14, 17, 17, 15, 1, 1, 14),
    "A": (14, 17, 17, 31, 17, 17, 17),
    "B": (30, 17, 17, 30, 17, 17, 30),
    "C": (14, 17, 16, 16, 16, 17, 14),
    "D": (28, 18, 17, 17, 17, 18, 28),
    "E": (31, 16, 16, 30, 16, 16, 31),
    "F": (31, 16, 16, 30, 16, 16, 16),
    "G": (14, 17, 16, 23, 17, 17, 15),
    "H": (17, 17, 17, 31, 17, 17, 17),
    "I": (14, 4, 4, 4, 4, 4, 14),
    "J": (7, 2, 2, 2, 18, 18, 12),
    "K": (17, 18, 20, 24, 20, 18, 17),
    "L": (16, 16, 16, 16, 16, 16, 31),
    "M": (17, 27, 21, 21, 17, 17, 17),
    "N": (17, 25, 21, 19, 17, 17, 17),
    "O": (14, 17, 17, 17, 17, 17, 14),
    "P": (30, 17, 17, 30, 16, 16, 16),
    "Q": (14, 17, 17, 17, 21, 18, 13),
    "R": (30, 17, 17, 30, 20, 18, 17),
    "S": (15, 16, 16, 14, 1, 1, 30),
    "T": (31, 4, 4, 4, 4, 4, 4),
    "U": (17, 17, 17, 17, 17, 17, 14),
    "V": (17, 17, 17, 17, 17, 10, 4),
    "W": (17, 17, 17, 21, 21, 27, 17),
    "X": (17, 17, 10, 4, 10, 17, 17),
    "Y": (17, 17, 10, 4, 4, 4, 4),
    "Z": (31, 1, 2, 4, 8, 16, 31),
}


def unfilter_scanline(filter_type: int, raw: memoryview, prev: bytearray, bpp: int, stride: int) -> bytearray:
    if filter_type == 0:
        return bytearray(raw)
    cur = bytearray(stride)
    if filter_type == 1:  # Sub
        cur[:bpp] = raw[:bpp]
        for i in range(bpp, stride):
            cur[i] = (raw[i] + cur[i - bpp]) & 0xFF
    elif filter_type == 2:  # Up
        for i in range(stride):
            cur[i] = (raw[i] + prev[i]) & 0xFF
    elif filter_type == 3:  # Average
        for i in range(bpp):
            cur[i] = (raw[i] + (prev[i] >> 1)) & 0xFF
        for i in range(bpp, stride):
            cur[i] = (raw[i] + ((cur[i - bpp] + prev[i]) >> 1)) & 0xFF
    elif filter_type == 4:  # Paeth
        for i in range(bpp):
            cur[i] = (raw[i] + prev[i]) & 0xFF
        for i in range(bpp, stride):
            a = cur[i - bpp]
            b = prev[i]
            c = prev[i - bpp]
            p = a + b - c
            pa = p - a if p >= a else a - p
            pb = p - b if p >= b else b - p
            pc = p - c if p >= c else c - p
            if pa <= pb and pa <= pc:
                pr = a
            elif pb <= pc:
                pr = b
            else:
                pr = c
            cur[i] = (raw[i] + pr) & 0xFF
    else:
        raise RuntimeError(f"Unsupported PNG filter type: {filter_type}")
    return cur


_unfilter_scanline = unfilter_scanline


def decode_png_struct(path: Path, label: str):
    if not path.is_file():
        raise RuntimeError(f"[{label}] Screenshot file missing: {path}")
    data = path.read_bytes()
    if len(data) < 64:
        raise RuntimeError(f"[{label}] Screenshot too small ({len(data)} bytes): {path}")
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise RuntimeError(f"[{label}] Invalid PNG signature in {path}: {data[:8]!r}")

    pos = 8
    width = height = bit_depth = color_type = interlace = None
    palette = None
    idat_parts = []
    saw_iend = False

    while pos + 12 <= len(data):
        length = struct.unpack(">I", data[pos : pos + 4])[0]
        ctype = data[pos + 4 : pos + 8]
        chunk_start = pos + 8
        chunk_end = chunk_start + length
        if chunk_end + 4 > len(data):
            raise RuntimeError(f"[{label}] Truncated PNG chunk {ctype!r} in {path}")
        payload = data[chunk_start:chunk_end]
        expected_crc = struct.unpack(">I", data[chunk_end : chunk_end + 4])[0]
        actual_crc = zlib.crc32(ctype + payload) & 0xFFFFFFFF
        if actual_crc != expected_crc:
            raise RuntimeError(f"[{label}] PNG CRC mismatch in chunk {ctype!r} of {path}")
        pos = chunk_end + 4

        if ctype == b"IHDR":
            if length != 13:
                raise RuntimeError(f"[{label}] Invalid IHDR length {length}")
            width, height, bit_depth, color_type, compression, filter_method, interlace = struct.unpack(
                ">IIBBBBB", payload
            )
            if compression != 0 or filter_method != 0:
                raise RuntimeError(f"[{label}] Invalid PNG compression/filter header")
        elif ctype == b"PLTE":
            palette = payload
        elif ctype == b"IDAT":
            idat_parts.append(payload)
        elif ctype == b"IEND":
            saw_iend = True
            break

    if width is None or not idat_parts or not saw_iend:
        raise RuntimeError(f"[{label}] Incomplete PNG structure (IHDR/IDAT/IEND missing) in {path}")
    if bit_depth != 8 or interlace != 0:
        raise RuntimeError(f"[{label}] Unexpected PNG format: bit_depth={bit_depth}, interlace={interlace}")

    channels_by_type = {0: 1, 2: 3, 3: 1, 4: 2, 6: 4}
    if color_type not in channels_by_type:
        raise RuntimeError(f"[{label}] Unsupported PNG color_type={color_type}")
    bpp = channels_by_type[color_type]

    try:
        raw_pixels = zlib.decompress(b"".join(idat_parts))
    except zlib.error as err:
        raise RuntimeError(f"[{label}] Corrupted PNG IDAT zlib stream in {path}: {err}") from err

    stride = width * bpp
    expected_len = height * (1 + stride)
    if len(raw_pixels) != expected_len:
        raise RuntimeError(
            f"[{label}] Decompressed IDAT size mismatch: got {len(raw_pixels)}, expected {expected_len}"
        )
    return width, height, color_type, bpp, palette, raw_pixels, len(data)


_decode_png_struct = decode_png_struct


def verify_png_screenshot(
    path: Path,
    label: str,
    *,
    min_luma_span: int = 32,
    min_non_dominant: float = 0.005,
    min_content_non_dominant: float = 0.003,
) -> dict:
    width, height, color_type, bpp, palette, raw_pixels, file_bytes = decode_png_struct(path, label)
    if width <= 200 or height <= 200:
        raise RuntimeError(f"[{label}] Screenshot dimensions too small: {width}x{height} (expected > 200x200)")

    raw_mv = memoryview(raw_pixels)
    stride = width * bpp
    prev = bytearray(stride)
    step_x = max(1, width // 180)
    step_y = max(1, height // 320)
    y_content_lo = int(height * 0.12)
    y_content_hi = int(height * 0.90)

    luma_hist = [0] * 256
    rgb_buckets: dict[tuple[int, int, int], int] = {}
    content_luma_hist = [0] * 256
    content_rgb_buckets: dict[tuple[int, int, int], int] = {}
    total_samples = 0
    content_samples = 0

    for y in range(height):
        row_offset = y * (1 + stride)
        ftype = raw_pixels[row_offset]
        cur = unfilter_scanline(ftype, raw_mv[row_offset + 1 : row_offset + 1 + stride], prev, bpp, stride)
        prev = cur

        if y % step_y != 0:
            continue
        in_content = y_content_lo <= y < y_content_hi
        for x in range(0, width, step_x):
            off = x * bpp
            if color_type in (2, 6):
                r, g, b = cur[off], cur[off + 1], cur[off + 2]
            elif color_type in (0, 4):
                r = g = b = cur[off]
            else:  # indexed color_type == 3
                idx = cur[off] * 3
                if palette is not None and idx + 3 <= len(palette):
                    r, g, b = palette[idx], palette[idx + 1], palette[idx + 2]
                else:
                    r = g = b = cur[off]

            luma = (77 * r + 150 * g + 29 * b) >> 8
            bucket = (r >> 5, g >> 5, b >> 5)
            luma_hist[luma] += 1
            rgb_buckets[bucket] = rgb_buckets.get(bucket, 0) + 1
            total_samples += 1
            if in_content:
                content_luma_hist[luma] += 1
                content_rgb_buckets[bucket] = content_rgb_buckets.get(bucket, 0) + 1
                content_samples += 1

    def summarize(hist, buckets, count):
        if count <= 0:
            return {
                "lumaMin": 0,
                "lumaMax": 0,
                "lumaSpan": 0,
                "lumaMean": 0.0,
                "lumaStd": 0.0,
                "entropyBits": 0.0,
                "darkRatio": 0.0,
                "lightRatio": 0.0,
                "nonDominantRatio": 0.0,
                "distinctBuckets": 0,
            }
        l_min = next(i for i, c in enumerate(hist) if c > 0)
        l_max = next(i for i in range(255, -1, -1) if hist[i] > 0)
        mean = sum(i * c for i, c in enumerate(hist)) / count
        var = sum(((i - mean) ** 2) * c for i, c in enumerate(hist)) / count
        std = math.sqrt(var)
        entropy = 0.0
        for c in buckets.values():
            p = c / count
            entropy -= p * math.log2(p)
        dark = sum(hist[:80]) / count
        light = sum(hist[176:]) / count
        max_bucket = max(buckets.values())
        non_dom = 1.0 - (max_bucket / count)
        sig_threshold = max(2, int(count * 0.001))
        distinct_sig = sum(1 for c in buckets.values() if c >= sig_threshold)
        return {
            "lumaMin": l_min,
            "lumaMax": l_max,
            "lumaSpan": l_max - l_min,
            "lumaMean": round(mean, 2),
            "lumaStd": round(std, 2),
            "entropyBits": round(entropy, 3),
            "darkRatio": round(dark, 4),
            "lightRatio": round(light, 4),
            "nonDominantRatio": round(non_dom, 4),
            "distinctBuckets": distinct_sig,
        }

    full_stats = summarize(luma_hist, rgb_buckets, total_samples)
    content_stats = summarize(content_luma_hist, content_rgb_buckets, content_samples)

    if (
        full_stats["lumaSpan"] < min_luma_span
        or full_stats["distinctBuckets"] < 2
        or full_stats["nonDominantRatio"] < min_non_dominant
    ):
        raise RuntimeError(f"[{label}] Screenshot appears blank/solid color: {full_stats} (file={path})")
    if (
        content_stats["lumaSpan"] < min_luma_span
        or content_stats["distinctBuckets"] < 2
        or content_stats["nonDominantRatio"] < min_content_non_dominant
    ):
        raise RuntimeError(
            f"[{label}] Main content region (12%-90% Y) appears blank/solid dead screen: "
            f"{content_stats} (full={full_stats}, file={path})"
        )

    return {
        "file": path.name,
        "path": str(path),
        "fileBytes": file_bytes,
        "width": width,
        "height": height,
        "colorType": color_type,
        "bitDepth": 8,
        **full_stats,
        "contentLumaSpan": content_stats["lumaSpan"],
        "contentNonDominantRatio": content_stats["nonDominantRatio"],
        "contentDistinctBuckets": content_stats["distinctBuckets"],
        "contentLumaStd": content_stats["lumaStd"],
    }


def read_image_dimensions(path: Path) -> tuple[int, int]:
    """Read (width, height) from PNG, JPEG, or WebP files using pure stdlib."""
    data = path.read_bytes()
    if len(data) < 24:
        raise RuntimeError(f"Image file too small ({len(data)} bytes): {path}")

    # PNG
    if data[:8] == b"\x89PNG\r\n\x1a\n" and data[12:16] == b"IHDR":
        w, h = struct.unpack(">II", data[16:24])
        if w > 0 and h > 0:
            return int(w), int(h)

    # JPEG
    if data[:2] == b"\xff\xd8":
        pos = 2
        n = len(data)
        while pos + 4 <= n:
            if data[pos] != 0xFF:
                pos += 1
                continue
            while pos < n and data[pos] == 0xFF:
                pos += 1
            if pos >= n:
                break
            marker = data[pos]
            pos += 1
            if marker in (0xD8, 0xD9, 0x01) or (0xD0 <= marker <= 0xD7):
                continue
            if pos + 2 > n:
                break
            seg_len = struct.unpack(">H", data[pos : pos + 2])[0]
            if seg_len < 2 or pos + seg_len > n:
                break
            if marker in (0xC0, 0xC1, 0xC2, 0xC3, 0xC5, 0xC6, 0xC7, 0xC9, 0xCA, 0xCB, 0xCD, 0xCE, 0xCF):
                if pos + 7 <= n:
                    h, w = struct.unpack(">HH", data[pos + 3 : pos + 7])
                    if w > 0 and h > 0:
                        return int(w), int(h)
            pos += seg_len

    # WebP (RIFF....WEBP)
    if len(data) >= 30 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        chunk_id = data[12:16]
        if chunk_id == b"VP8 " and len(data) >= 30 and data[23:26] == b"\x9d\x01\x2a":
            w, h = struct.unpack("<HH", data[26:30])
            w &= 0x3FFF
            h &= 0x3FFF
            if w > 0 and h > 0:
                return int(w), int(h)
        elif chunk_id == b"VP8L" and len(data) >= 25 and data[20] == 0x2F:
            bits = struct.unpack("<I", data[21:25])[0]
            w = (bits & 0x3FFF) + 1
            h = ((bits >> 14) & 0x3FFF) + 1
            if w > 0 and h > 0:
                return int(w), int(h)
        elif chunk_id == b"VP8X" and len(data) >= 30:
            w = 1 + int.from_bytes(data[24:27], "little")
            h = 1 + int.from_bytes(data[27:30], "little")
            if w > 0 and h > 0:
                return int(w), int(h)

    raise RuntimeError(f"Unsupported or unreadable image dimensions for {path}")


def make_comic_page_png(page_num: int, width: int = 720, height: int = 1024) -> bytes:
    """Create a high-contrast black-and-white geometric manga fixture PNG using stdlib only."""
    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

    white = b"\xff\xff\xff"
    black = b"\x00\x00\x00"
    gray = b"\x40\x40\x40"

    rows = []
    border = 24
    frame = 40
    mid_y = height // 2
    bubble_cx = width // 2
    bubble_cy = height // 3
    bubble_rx = width // 4
    bubble_ry = height // 10

    for y in range(height):
        row = bytearray(1 + width * 3)
        row[0] = 0  # PNG filter type None
        if y < border or y >= height - border:
            row[1:] = white * width
        elif y < frame or y >= height - frame:
            row[1 : 1 + border * 3] = white * border
            row[1 + border * 3 : 1 + (width - border) * 3] = black * (width - 2 * border)
            row[1 + (width - border) * 3 :] = white * border
        else:
            for x in range(width):
                off = 1 + x * 3
                if x < border or x >= width - border:
                    px = white
                elif x < frame or x >= width - frame:
                    px = black
                elif abs(y - mid_y) < 10:
                    px = black
                else:
                    dx = (x - bubble_cx) / float(bubble_rx)
                    dy = (y - bubble_cy) / float(bubble_ry)
                    dist2 = dx * dx + dy * dy
                    if dist2 <= 1.0:
                        if dist2 >= 0.84:
                            px = black
                        elif abs(dx) < 0.65 and ((y - bubble_cy + 36) % 24) < 6 and abs(dy) < 0.55:
                            px = black
                        else:
                            px = white
                    elif y < mid_y:
                        tile = 32 + page_num * 8
                        px = black if (((x // tile) + (y // tile) + page_num) % 2 == 0) else white
                    else:
                        stripe = ((x + y * (1 if page_num % 2 == 1 else -1)) // 28 + page_num) % 3
                        px = black if stripe == 0 else (gray if stripe == 1 and page_num == 2 else white)
                row[off : off + 3] = px
        rows.append(bytes(row))

    raw = b"".join(rows)
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(raw, level=6))
        + chunk(b"IEND", b"")
    )


def encode_png_rgb(width: int, height: int, rgb: bytearray) -> bytes:
    def chunk(kind: bytes, payload: bytes) -> bytes:
        return struct.pack(">I", len(payload)) + kind + payload + struct.pack(">I", zlib.crc32(kind + payload) & 0xFFFFFFFF)

    stride = width * 3
    raw = bytearray(height * (1 + stride))
    mv_src = memoryview(rgb)
    for y in range(height):
        dst_off = y * (1 + stride)
        raw[dst_off] = 0
        raw[dst_off + 1 : dst_off + 1 + stride] = mv_src[y * stride : (y + 1) * stride]
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(bytes(raw), level=6))
        + chunk(b"IEND", b"")
    )


_encode_png_rgb = encode_png_rgb


def _load_and_scale_png_rgb_pure_python(path: Path, target_w: int, target_h: int) -> bytearray:
    width, height, color_type, bpp, palette, raw_pixels, _ = decode_png_struct(path, path.name)
    raw_mv = memoryview(raw_pixels)
    stride = width * bpp
    prev = bytearray(stride)

    y_map = [min(height - 1, (dy * height) // target_h) for dy in range(target_h)]
    x_map = [min(width - 1, (dx * width) // target_w) for dx in range(target_w)]
    needed_rows: dict[int, list[int]] = {}
    for dy, sy in enumerate(y_map):
        needed_rows.setdefault(sy, []).append(dy)
    max_needed_y = max(needed_rows.keys()) if needed_rows else -1

    out = bytearray(target_w * target_h * 3)
    for sy in range(max_needed_y + 1):
        row_off = sy * (1 + stride)
        cur = unfilter_scanline(raw_pixels[row_off], raw_mv[row_off + 1 : row_off + 1 + stride], prev, bpp, stride)
        prev = cur
        dst_rows = needed_rows.get(sy)
        if not dst_rows:
            continue
        row_rgb = bytearray(target_w * 3)
        if color_type in (2, 6):
            for dx, sx in enumerate(x_map):
                soff = sx * bpp
                doff = dx * 3
                row_rgb[doff] = cur[soff]
                row_rgb[doff + 1] = cur[soff + 1]
                row_rgb[doff + 2] = cur[soff + 2]
        elif color_type in (0, 4):
            for dx, sx in enumerate(x_map):
                v = cur[sx * bpp]
                doff = dx * 3
                row_rgb[doff] = v
                row_rgb[doff + 1] = v
                row_rgb[doff + 2] = v
        else:
            for dx, sx in enumerate(x_map):
                pidx = cur[sx] * 3
                doff = dx * 3
                if palette is not None and pidx + 3 <= len(palette):
                    row_rgb[doff] = palette[pidx]
                    row_rgb[doff + 1] = palette[pidx + 1]
                    row_rgb[doff + 2] = palette[pidx + 2]
                else:
                    v = cur[sx]
                    row_rgb[doff] = row_rgb[doff + 1] = row_rgb[doff + 2] = v
        row_bytes = bytes(row_rgb)
        for dy in dst_rows:
            off = dy * target_w * 3
            out[off : off + target_w * 3] = row_bytes
    return out


def _load_and_scale_png_rgb(path: Path, target_w: int, target_h: int, *, force_pure_python: bool = False) -> bytearray:
    if not force_pure_python:
        try:
            from PIL import Image  # type: ignore

            with Image.open(path) as im:
                rgb_im = im.convert("RGB").resize((target_w, target_h), Image.Resampling.LANCZOS)
                return bytearray(rgb_im.tobytes())
        except Exception:
            pass
    return _load_and_scale_png_rgb_pure_python(path, target_w, target_h)


def _fill_rect_rgb(
    canvas: bytearray, cw: int, ch: int, x: int, y: int, w: int, h: int, color: tuple[int, int, int]
) -> None:
    x0 = max(0, x)
    y0 = max(0, y)
    x1 = min(cw, x + w)
    y1 = min(ch, y + h)
    if x1 <= x0 or y1 <= y0:
        return
    row_patch = bytes(color) * (x1 - x0)
    for ry in range(y0, y1):
        off = (ry * cw + x0) * 3
        canvas[off : off + len(row_patch)] = row_patch


def _draw_text_5x7(
    canvas: bytearray,
    cw: int,
    ch: int,
    x: int,
    y: int,
    text: str,
    color: tuple[int, int, int],
    *,
    scale: int = 2,
    max_x: int | None = None,
) -> None:
    cursor_x = x
    limit_x = cw if max_x is None else min(cw, max_x)
    step_x = 6 * scale
    for ch_raw in text.upper():
        glyph = _FONT_5X7.get(ch_raw, _FONT_5X7["-"])
        if cursor_x + 5 * scale > limit_x:
            break
        for gy, row_bits in enumerate(glyph):
            for gx in range(5):
                if row_bits & (1 << (4 - gx)):
                    _fill_rect_rgb(
                        canvas,
                        cw,
                        ch,
                        cursor_x + gx * scale,
                        y + gy * scale,
                        scale,
                        scale,
                        color,
                    )
        cursor_x += step_x


def build_contact_sheet(
    tiles: list[dict],
    out_path: Path,
    *,
    max_width: int = MAX_SHEET_WIDTH,
    max_height: int = MAX_SHEET_HEIGHT,
    force_pure_python: bool = False,
    commit_sha: str = "unknown",
    banner_title: str = "ANDROID REAL-MANGA BUBBLE SHEET",
) -> dict:
    """Stitch screenshots into a labeled contact sheet strictly <= max_width x max_height."""
    valid_tiles = [t for t in tiles if t.get("path") and Path(t["path"]).is_file()]
    if not valid_tiles:
        raise RuntimeError("No valid screenshot tiles provided for contact sheet")

    n = len(valid_tiles)
    if n <= 1:
        cols = 1
    elif n <= 4:
        cols = 2
    elif n <= 9:
        cols = 3
    elif n <= 16:
        cols = 4
    else:
        cols = math.ceil(math.sqrt(n))
    rows = math.ceil(n / cols)

    banner_h = 40
    outer_pad = 16
    tile_gap = 12
    header_h = 34
    border_px = 2

    ref_w, ref_h = read_image_dimensions(Path(valid_tiles[0]["path"]))
    max_tile_w = (max_width - 2 * outer_pad - (cols - 1) * tile_gap) // cols
    max_tile_h = (max_height - banner_h - 2 * outer_pad - (rows - 1) * tile_gap) // rows
    max_img_w = max(48, max_tile_w - 2 * border_px)
    max_img_h = max(48, max_tile_h - header_h - 2 * border_px)

    scale = min(max_img_w / float(ref_w), max_img_h / float(ref_h), 1.0)
    tile_img_w = max(48, int(ref_w * scale))
    tile_img_h = max(48, int(ref_h * scale))
    tile_w = tile_img_w + 2 * border_px
    tile_h = tile_img_h + header_h + 2 * border_px

    sheet_w = 2 * outer_pad + cols * tile_w + (cols - 1) * tile_gap
    sheet_h = banner_h + 2 * outer_pad + rows * tile_h + (rows - 1) * tile_gap
    if sheet_w > max_width or sheet_h > max_height:
        raise RuntimeError(f"Computed contact sheet {sheet_w}x{sheet_h} exceeds {max_width}x{max_height}")

    bg_color = (24, 26, 30)
    canvas = bytearray(bytes(bg_color) * (sheet_w * sheet_h))

    # High-contrast top banner displaying commit SHA & pass summary.
    banner_bg = (16, 22, 30)
    banner_border = (56, 68, 84)
    _fill_rect_rgb(canvas, sheet_w, sheet_h, 0, 0, sheet_w, banner_h, banner_bg)
    _fill_rect_rgb(canvas, sheet_w, sheet_h, 0, banner_h - 2, sheet_w, 2, banner_border)
    pass_count = sum(1 for t in valid_tiles if str(t.get("status", "pass")).lower() == "pass")
    safe_sha = re.sub(r"[^A-Za-z0-9._+-]", "", (commit_sha or "").strip()) or "unknown"
    banner_text = f"{banner_title} | COMMIT={safe_sha} | {pass_count}/{n} PASS"
    banner_scale = 2 if (len(banner_text) * 12 + 2 * outer_pad <= sheet_w) else 1
    banner_text_y = max(2, (banner_h - 2 - 7 * banner_scale) // 2)
    _draw_text_5x7(
        canvas,
        sheet_w,
        sheet_h,
        outer_pad,
        banner_text_y,
        banner_text,
        (245, 248, 252),
        scale=banner_scale,
        max_x=sheet_w - outer_pad,
    )

    for idx, tile in enumerate(valid_tiles):
        r = idx // cols
        c = idx % cols
        tx = outer_pad + c * (tile_w + tile_gap)
        ty = banner_h + outer_pad + r * (tile_h + tile_gap)

        status = str(tile.get("status", "pass")).lower()
        if status == "pass":
            hdr_color = (30, 126, 62)
            tag = "PASS"
        elif status == "fail":
            hdr_color = (188, 42, 42)
            tag = "FAIL"
        else:
            hdr_color = (156, 106, 20)
            tag = "INFO"

        _fill_rect_rgb(canvas, sheet_w, sheet_h, tx, ty, tile_w, tile_h, hdr_color)
        _fill_rect_rgb(canvas, sheet_w, sheet_h, tx + border_px, ty + border_px, tile_img_w, header_h, hdr_color)
        label_ascii = re.sub(r"[^A-Za-z0-9 \[\]()_.:/+=-]", " ", str(tile.get("label", f"TILE-{idx + 1}")))
        title_str = f"[{tag}] {label_ascii}".strip()
        text_scale = 2 if tile_img_w >= 280 else 1
        text_y = ty + border_px + max(2, (header_h - 7 * text_scale) // 2)
        _draw_text_5x7(
            canvas,
            sheet_w,
            sheet_h,
            tx + border_px + 6,
            text_y,
            title_str,
            (255, 255, 255),
            scale=text_scale,
            max_x=tx + border_px + tile_img_w - 4,
        )

        img_rgb = _load_and_scale_png_rgb(
            Path(tile["path"]),
            tile_img_w,
            tile_img_h,
            force_pure_python=force_pure_python,
        )
        img_y0 = ty + border_px + header_h
        img_x0 = tx + border_px
        row_bytes = tile_img_w * 3
        mv_img = memoryview(img_rgb)
        for dy in range(tile_img_h):
            dst_off = ((img_y0 + dy) * sheet_w + img_x0) * 3
            canvas[dst_off : dst_off + row_bytes] = mv_img[dy * row_bytes : (dy + 1) * row_bytes]

    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_bytes(encode_png_rgb(sheet_w, sheet_h, canvas))
    return {
        "path": str(out_path),
        "file": out_path.name,
        "width": sheet_w,
        "height": sheet_h,
        "bannerHeight": banner_h,
        "commit": safe_sha,
        "cols": cols,
        "rows": rows,
        "tileCount": n,
        "tileImageWidth": tile_img_w,
        "tileImageHeight": tile_img_h,
    }
