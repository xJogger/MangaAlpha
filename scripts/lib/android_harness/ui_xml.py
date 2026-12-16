"""UIAutomator XML parsing, node querying, dialog dismissal, and input interaction helpers."""

from __future__ import annotations

from pathlib import Path
import re
import time
from typing import Callable
import xml.etree.ElementTree as ET

from .adb import AdbClient

_SYSTEM_DIALOG_PACKAGES = (
    "android",
    "com.android.systemui",
    "com.google.android.permissioncontroller",
    "com.android.permissioncontroller",
)
_SYSTEM_DIALOG_BUTTONS = (
    "Wait",
    "等待",
    "OK",
    "确定",
    "Allow",
    "允许",
    "Got it",
    "知道了",
    "Close",
    "关闭",
)


def parse_bounds(bounds_str: str) -> tuple[int, int, int, int] | None:
    m = re.match(r"^\[(\d+),(\d+)\]\[(\d+),(\d+)\]$", bounds_str or "")
    if not m:
        return None
    x1, y1, x2, y2 = int(m.group(1)), int(m.group(2)), int(m.group(3)), int(m.group(4))
    if x2 <= x1 or y2 <= y1:
        return None
    return (x1, y1, x2, y2)


def parse_ui_nodes(xml_text: str) -> list[dict]:
    nodes: list[dict] = []
    try:
        root = ET.fromstring(xml_text)
    except ET.ParseError:
        return nodes
    for elem in root.iter("node"):
        bounds = parse_bounds(elem.attrib.get("bounds", ""))
        if not bounds:
            continue
        x1, y1, x2, y2 = bounds
        nodes.append({
            "text": elem.attrib.get("text", ""),
            "desc": elem.attrib.get("content-desc", ""),
            "cls": elem.attrib.get("class", ""),
            "res_id": elem.attrib.get("resource-id", ""),
            "pkg": elem.attrib.get("package", ""),
            "clickable": elem.attrib.get("clickable") == "true",
            "focusable": elem.attrib.get("focusable") == "true",
            "editable": elem.attrib.get("editable") == "true",
            "password": elem.attrib.get("password") == "true",
            "focused": elem.attrib.get("focused") == "true",
            "selected": elem.attrib.get("selected") == "true",
            "checked": elem.attrib.get("checked") == "true",
            "bounds": bounds,
            "cx": (x1 + x2) // 2,
            "cy": (y1 + y2) // 2,
            "w": x2 - x1,
            "h": y2 - y1,
        })
    return nodes


def node_label(node: dict) -> str:
    return f"{node['text']} {node['desc']}".strip()


def find_node_by_text(
    nodes: list[dict],
    targets,
    *,
    exact: bool = False,
    clickable_only: bool = False,
    prefer_bottom: bool = False,
) -> dict | None:
    if isinstance(targets, str):
        targets = [targets]
    matches = []
    for n in nodes:
        if clickable_only and not n["clickable"]:
            continue
        candidates = [n["text"].strip(), n["desc"].strip()]
        hit = False
        for t in targets:
            for c in candidates:
                if not c:
                    continue
                if exact and c == t:
                    hit = True
                elif not exact and t in c:
                    hit = True
                if hit:
                    break
            if hit:
                break
        if hit:
            matches.append(n)
    if not matches:
        return None
    if prefer_bottom:
        matches.sort(key=lambda item: (item["bounds"][1], item["bounds"][0]), reverse=True)
    else:
        # Prefer clickable nodes and smaller (more specific) bounds.
        matches.sort(key=lambda item: (0 if item["clickable"] else 1, item["w"] * item["h"]))
    return matches[0]


def find_editable_nodes(nodes: list[dict]) -> list[dict]:
    edits = [
        n
        for n in nodes
        if n["cls"] == "android.widget.EditText" or n["editable"] or n["password"]
    ]
    # Deduplicate overlapping boxes (e.g., EditText wrapper + inner node).
    edits.sort(key=lambda n: (n["bounds"][1], n["bounds"][0], n["w"] * n["h"]))
    deduped = []
    for n in edits:
        if deduped:
            prev = deduped[-1]
            if abs(prev["cy"] - n["cy"]) < 24 and abs(prev["cx"] - n["cx"]) < 40:
                continue
        deduped.append(n)
    return deduped


def find_field_below_label(nodes: list[dict], label_text: str, screen_w: int, screen_h: int) -> dict | None:
    label = find_node_by_text(nodes, label_text)
    if not label:
        return None
    lx1, ly1, lx2, ly2 = label["bounds"]
    candidates = []
    for n in nodes:
        x1, y1, x2, y2 = n["bounds"]
        if (
            y1 >= ly2 - 12
            and y1 <= ly2 + max(180, screen_h // 8)
            and n["h"] >= 28
            and n["h"] <= max(260, screen_h // 5)
        ):
            if n["cls"] == "android.widget.EditText" or n["editable"] or n["focusable"]:
                candidates.append(n)
    if candidates:
        candidates.sort(key=lambda n: (n["bounds"][1], -(n["w"])))
        return candidates[0]
    # Synthetic tap target directly underneath the label text.
    tap_y = min(screen_h - 40, ly2 + max(48, label["h"] * 2))
    tap_x = max(40, min(screen_w - 40, (lx1 + lx2) // 2))
    return {"cx": tap_x, "cy": tap_y, "bounds": (lx1, ly2, lx2, tap_y + 20), "text": "", "synthetic": True}


def detect_reader_viewport_bounds(nodes: list[dict], screen_w: int, screen_h: int) -> tuple[int, int, int, int]:
    """Locate the SubsamplingScaleImageView / pager viewport bounds in UIAutomator XML."""
    min_w = int(screen_w * 0.5)
    min_h = int(screen_h * 0.5)
    ssiv = []
    pagers = []
    for n in nodes:
        if n["w"] < min_w or n["h"] < min_h:
            continue
        cls_low = n["cls"].lower()
        if "subsamplingscaleimageview" in cls_low:
            ssiv.append(n)
        elif "viewpager" in cls_low or "recyclerview" in cls_low:
            pagers.append(n)
    for pool in (ssiv, pagers):
        if pool:
            pool.sort(key=lambda item: item["w"] * item["h"])
            return pool[0]["bounds"]
    return (0, 0, screen_w, screen_h)


def parse_reader_page_indicator(nodes: list[dict], expected_total: int | None = None) -> tuple[int, int] | None:
    """Parse ReaderPageIndicator text `{page} / {total}` (exact semantics from ReaderPageIndicator.kt)."""
    for n in nodes:
        txt = n["text"].strip()
        m = re.match(r"^(\d+)(?:①|②)?\s*/\s*(\d+)$", txt)
        if m:
            cur_p, tot_p = int(m.group(1)), int(m.group(2))
            if expected_total is None or tot_p == expected_total:
                return (cur_p, tot_p)
    return None


def dismiss_system_dialog_if_present(
    adb: AdbClient,
    nodes: list[dict],
    *,
    log_fn: Callable[[str], None] | None = None,
) -> bool:
    for btn_text in _SYSTEM_DIALOG_BUTTONS:
        btn_lower = btn_text.lower()
        for n in nodes:
            if n["pkg"] in _SYSTEM_DIALOG_PACKAGES:
                if n["text"].strip().lower() == btn_lower and n["clickable"]:
                    if log_fn is not None:
                        log_fn(f"Dismissing system dialog '{n['text'].strip()}' from {n['pkg']}")
                    adb.tap(n["cx"], n["cy"])
                    time.sleep(0.8)
                    return True
    return False


def wait_for_ui_condition(
    adb: AdbClient,
    xml_path: Path,
    predicate,
    timeout_sec: float,
    desc: str,
    *,
    poll_sec: float = 0.8,
    pre_check: Callable[[list[dict], str], None] | None = None,
    reraise_runtime_error: bool = False,
    log_fn: Callable[[str], None] | None = None,
):
    deadline = time.monotonic() + timeout_sec
    last_nodes: list[dict] = []
    while time.monotonic() < deadline:
        try:
            xml_text = adb.dump_ui_xml(xml_path)
            nodes = parse_ui_nodes(xml_text)
            last_nodes = nodes
            if dismiss_system_dialog_if_present(adb, nodes, log_fn=log_fn):
                continue
            if pre_check is not None:
                pre_check(nodes, desc)
            result = predicate(nodes)
            if result:
                return result, nodes
        except RuntimeError:
            if reraise_runtime_error:
                raise
            if log_fn is not None:
                log_fn(f"Transient UI poll error while waiting for {desc}")
        except Exception as err:
            if log_fn is not None:
                log_fn(f"Transient UI poll error while waiting for {desc}: {err}")
        time.sleep(poll_sec)
    sample_texts = [node_label(n) for n in last_nodes if node_label(n)][:25]
    raise RuntimeError(
        f"Timed out after {timeout_sec:.1f}s waiting for {desc}. "
        f"Visible UI labels: {sample_texts}"
    )


def enter_text_in_node(adb: AdbClient, node: dict, value: str) -> None:
    adb.tap(node["cx"], node["cy"])
    time.sleep(0.6)
    adb.input_text(value)
    time.sleep(0.4)
