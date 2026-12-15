#!/usr/bin/env python3
"""Zero-dependency HTML5 Canvas annotator for real-manga bubble evaluation corpora.

Uses only the Python standard library. Serves a local-only (127.0.0.1) web UI for
annotating positive speech-bubble points (left-click, red crosshair) and negative /
gesture-conflict points (right-click, blue X) directly into ``manifest.json``, plus
an optional one-shot ``--import-archive`` helper and ``--self-test`` smoke suite.
"""

from __future__ import annotations

import argparse
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import mimetypes
import os
from pathlib import Path
import posixpath
import re
import sys
import tempfile
import threading
from typing import Any
from urllib.error import HTTPError
from urllib.parse import unquote, urlsplit
from urllib.request import Request, urlopen
import zipfile

DEFAULT_CORPUS_DIR = os.path.expanduser("~/.local/share/fake-komga-115/real-bubble-corpus")
DEFAULT_PORT = 8765
MAX_MANIFEST_BODY_BYTES = 16 * 1024 * 1024
IMAGE_EXTENSIONS = frozenset({".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif", ".avif", ".jfif"})
SAFE_BOOK_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")

BUBBLE_ARCHETYPES: tuple[tuple[str, str], ...] = (
    ("oval_standard", "1. 标准椭圆白泡 (oval_standard)"),
    ("thin_frame", "2. 1px 细框/少女漫泡 (thin_frame)"),
    ("spiky_shout", "3. 锯齿/爆炸呐喊泡 (spiky_shout)"),
    ("bristle_dark", "4. 黑底毛刺/黑腔反白泡 (bristle_dark)"),
    ("frameless_text", "5. 无框/悬浮台词泡 (frameless_text)"),
    ("elongated_strip", "6. 瘦长条/跨格长泡 (elongated_strip)"),
    ("merged_twin", "7. 紧贴粘连双泡/多腔泡 (merged_twin)"),
    ("tiny_bubble", "8. 极小泡/边角气泡 (tiny_bubble)"),
    ("open_gap_bleed", "9. 破口/触边出血泡 (open_gap_bleed)"),
)

NEGATIVE_KINDS: tuple[tuple[str, str], ...] = (
    ("blank_background", "纯空白/纸面留白 (blank_background)"),
    ("dark_hair_clothes", "黑发/黑衣大块涂黑 (dark_hair_clothes)"),
    ("night_sky_foliage", "夜空/树林/密网点背景 (night_sky_foliage)"),
    ("panel_gutter", "分镜黑框/格间缝隙 (panel_gutter)"),
    ("sfx_onomatopoeia", "纯拟声词/特效字 (sfx_onomatopoeia)"),
    ("character_face", "人物五官/主体插画 (character_face)"),
)

TAP_ZONES: tuple[tuple[str, str], ...] = (
    ("auto", "自动按 nx 归区 (<0.33 左 / 中 / >0.67 右)"),
    ("left_turn", "左翻页热区 (left_turn)"),
    ("center", "中央菜单热区 (center)"),
    ("right_turn", "右翻页热区 (right_turn)"),
)

VALID_ZONES = frozenset({"left_turn", "center", "right_turn"})


def resolve_default_corpus_dir() -> Path:
    env_dir = (os.environ.get("REAL_BUBBLE_CORPUS_DIR") or "").strip()
    if env_dir:
        return Path(os.path.expanduser(env_dir))
    return Path(DEFAULT_CORPUS_DIR)


def is_archive_image_entry(name: str) -> bool:
    if not name or name.endswith("/"):
        return False
    norm = posixpath.normpath(name.replace("\\", "/"))
    parts = [part for part in norm.split("/") if part]
    if not parts:
        return False
    if any(part == "__MACOSX" or part.startswith(".") for part in parts):
        return False
    ext = Path(parts[-1]).suffix.lower()
    return ext in IMAGE_EXTENSIONS


def import_archive_page(
    archive_path: Path,
    page_1based: int,
    book_id: str,
    corpus_dir: Path,
) -> Path:
    """Extract a single 1-based page (lexicographical image order) into ``pages/<book_id>_p<page:03d>.jpg``."""
    if not isinstance(page_1based, int) or page_1based < 1:
        raise ValueError(f"--page must be an integer >= 1, got {page_1based!r}")
    if not SAFE_BOOK_ID_RE.fullmatch(book_id):
        raise ValueError(
            f"--book-id must match {SAFE_BOOK_ID_RE.pattern!r} (no path separators), got {book_id!r}"
        )
    if not archive_path.is_file():
        raise FileNotFoundError(f"archive not found: {archive_path}")

    with zipfile.ZipFile(archive_path, "r") as zf:
        image_entries = sorted(
            info.filename for info in zf.infolist() if not info.is_dir() and is_archive_image_entry(info.filename)
        )
        if not image_entries:
            raise ValueError(f"archive contains no supported image entries: {archive_path}")
        if page_1based > len(image_entries):
            raise ValueError(
                f"--page {page_1based} out of range for {archive_path.name} (found {len(image_entries)} images)"
            )
        selected_entry = image_entries[page_1based - 1]
        payload = zf.read(selected_entry)

    pages_dir = corpus_dir / "pages"
    pages_dir.mkdir(parents=True, exist_ok=True)
    out_path = pages_dir / f"{book_id}_p{page_1based:03d}.jpg"
    tmp_path = pages_dir / f".{out_path.name}.{os.getpid()}.tmp"
    try:
        tmp_path.write_bytes(payload)
        os.replace(tmp_path, out_path)
    finally:
        if tmp_path.exists():
            try:
                tmp_path.unlink()
            except OSError:
                pass
    return out_path


def list_corpus_pages(corpus_dir: Path) -> list[str]:
    pages_dir = corpus_dir / "pages"
    if not pages_dir.is_dir():
        return []
    result = []
    for entry in sorted(pages_dir.iterdir(), key=lambda p: p.name):
        if entry.is_file() and not entry.name.startswith(".") and entry.suffix.lower() in IMAGE_EXTENSIONS:
            result.append(entry.name)
    return result


def default_manifest() -> dict[str, Any]:
    return {
        "version": 1,
        "positiveCases": [],
        "negativeCases": [],
    }


def validate_manifest_payload(data: Any) -> dict[str, Any]:
    if not isinstance(data, dict):
        raise ValueError("manifest payload must be a JSON object")
    pos = data.get("positiveCases")
    neg = data.get("negativeCases")
    if not isinstance(pos, list) or not isinstance(neg, list):
        raise ValueError("manifest must contain list fields 'positiveCases' and 'negativeCases'")

    cleaned_pos: list[dict[str, Any]] = []
    for idx, item in enumerate(pos):
        if not isinstance(item, dict):
            raise ValueError(f"positiveCases[{idx}] must be an object")
        cid = str(item.get("id") or "").strip()
        page = str(item.get("page") or "").strip()
        if not cid or not page:
            raise ValueError(f"positiveCases[{idx}] requires non-empty 'id' and 'page'")
        nx = float(item["nx"])
        ny = float(item["ny"])
        if not (0.0 <= nx <= 1.0 and 0.0 <= ny <= 1.0):
            raise ValueError(f"positiveCases[{idx}] coordinates must be in [0, 1]")
        max_ratio = float(item.get("maxPageAreaRatio", 0.28))
        if not (0.0 < max_ratio <= 1.0):
            raise ValueError(f"positiveCases[{idx}] maxPageAreaRatio must be in (0, 1]")
        zone = str(item.get("zone") or "").strip()
        if zone not in VALID_ZONES:
            zone = "left_turn" if nx < 1.0 / 3.0 else ("right_turn" if nx > 2.0 / 3.0 else "center")
        cleaned = dict(item)
        cleaned.update(
            {
                "id": cid,
                "page": page,
                "nx": round(nx, 5),
                "ny": round(ny, 5),
                "archetype": str(item.get("archetype") or "oval_standard").strip() or "oval_standard",
                "zone": zone,
                "maxPageAreaRatio": round(max_ratio, 4),
                "note": str(item.get("note") or ""),
            }
        )
        cleaned_pos.append(cleaned)

    cleaned_neg: list[dict[str, Any]] = []
    for idx, item in enumerate(neg):
        if not isinstance(item, dict):
            raise ValueError(f"negativeCases[{idx}] must be an object")
        cid = str(item.get("id") or "").strip()
        page = str(item.get("page") or "").strip()
        if not cid or not page:
            raise ValueError(f"negativeCases[{idx}] requires non-empty 'id' and 'page'")
        nx = float(item["nx"])
        ny = float(item["ny"])
        if not (0.0 <= nx <= 1.0 and 0.0 <= ny <= 1.0):
            raise ValueError(f"negativeCases[{idx}] coordinates must be in [0, 1]")
        zone = str(item.get("zone") or "").strip()
        if zone not in VALID_ZONES:
            zone = "left_turn" if nx < 1.0 / 3.0 else ("right_turn" if nx > 2.0 / 3.0 else "center")
        cleaned = dict(item)
        cleaned.update(
            {
                "id": cid,
                "page": page,
                "nx": round(nx, 5),
                "ny": round(ny, 5),
                "zone": zone,
                "kind": str(item.get("kind") or "blank_background").strip() or "blank_background",
                "note": str(item.get("note") or ""),
            }
        )
        cleaned_neg.append(cleaned)

    merged = dict(data)
    merged.setdefault("version", 1)
    merged["positiveCases"] = cleaned_pos
    merged["negativeCases"] = cleaned_neg
    return merged


def load_manifest(corpus_dir: Path) -> dict[str, Any]:
    manifest_path = corpus_dir / "manifest.json"
    if not manifest_path.is_file():
        return default_manifest()
    raw = json.loads(manifest_path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        return default_manifest()
    raw.setdefault("version", 1)
    raw.setdefault("positiveCases", [])
    raw.setdefault("negativeCases", [])
    return raw


def save_manifest_atomic(corpus_dir: Path, payload: dict[str, Any]) -> dict[str, Any]:
    validated = validate_manifest_payload(payload)
    corpus_dir.mkdir(parents=True, exist_ok=True)
    manifest_path = corpus_dir / "manifest.json"
    tmp_path = corpus_dir / f".manifest.{os.getpid()}.{threading.get_ident()}.tmp"
    encoded = json.dumps(validated, ensure_ascii=False, indent=2) + "\n"
    try:
        tmp_path.write_text(encoded, encoding="utf-8")
        os.replace(tmp_path, manifest_path)
    finally:
        if tmp_path.exists():
            try:
                tmp_path.unlink()
            except OSError:
                pass
    return validated


def build_index_html() -> str:
    archetypes_json = json.dumps(BUBBLE_ARCHETYPES, ensure_ascii=False)
    neg_kinds_json = json.dumps(NEGATIVE_KINDS, ensure_ascii=False)
    zones_json = json.dumps(TAP_ZONES, ensure_ascii=False)
    return f"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Bubble Corpus Annotator</title>
<style>
:root {{
  --bg: #0f1419;
  --panel: #161b22;
  --panel-alt: #1f2630;
  --border: #30363d;
  --text: #e6edf3;
  --muted: #8b949e;
  --accent: #58a6ff;
  --pos: #ff3b30;
  --neg: #2f81f7;
  --ok: #3fb950;
  --warn: #d29922;
}}
* {{ box-sizing: border-box; }}
html, body {{
  margin: 0;
  padding: 0;
  height: 100%;
  background: var(--bg);
  color: var(--text);
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Noto Sans SC", sans-serif;
  font-size: 13px;
  overflow: hidden;
}}
.app {{
  display: grid;
  grid-template-columns: 260px 1fr 340px;
  grid-template-rows: 46px 1fr 28px;
  height: 100vh;
  width: 100vw;
}}
.topbar {{
  grid-column: 1 / 4;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 0 14px;
  background: var(--panel);
  border-bottom: 1px solid var(--border);
}}
.topbar-title {{
  font-weight: 700;
  font-size: 14px;
  letter-spacing: 0.2px;
}}
.topbar-actions {{
  display: flex;
  align-items: center;
  gap: 8px;
}}
.pill {{
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 9px;
  border-radius: 999px;
  background: var(--panel-alt);
  border: 1px solid var(--border);
  font-size: 12px;
  color: var(--muted);
}}
.pill strong {{ color: var(--text); }}
.btn {{
  appearance: none;
  border: 1px solid var(--border);
  background: var(--panel-alt);
  color: var(--text);
  padding: 5px 10px;
  border-radius: 6px;
  cursor: pointer;
  font-size: 12px;
}}
.btn:hover {{ border-color: var(--accent); }}
.btn.primary {{ background: #1f6feb; border-color: #388bfd; color: #fff; }}
.btn.danger {{ background: #6e1c24; border-color: #f85149; color: #fff; }}
.sidebar {{
  display: flex;
  flex-direction: column;
  background: var(--panel);
  border-right: 1px solid var(--border);
  min-height: 0;
}}
.panel-head {{
  padding: 8px 10px;
  border-bottom: 1px solid var(--border);
  font-weight: 600;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}}
.search-input {{
  width: 100%;
  padding: 6px 8px;
  border-radius: 6px;
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  font-size: 12px;
}}
.page-list {{
  flex: 1;
  overflow-y: auto;
  padding: 6px;
}}
.page-item {{
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 6px 8px;
  border-radius: 6px;
  cursor: pointer;
  border: 1px solid transparent;
  margin-bottom: 3px;
}}
.page-item:hover {{ background: var(--panel-alt); }}
.page-item.active {{
  background: rgba(88, 166, 255, 0.14);
  border-color: var(--accent);
}}
.page-name {{
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px;
}}
.badges {{ display: inline-flex; gap: 4px; flex-shrink: 0; }}
.badge-pos, .badge-neg {{
  padding: 1px 5px;
  border-radius: 4px;
  font-size: 11px;
  font-weight: 600;
}}
.badge-pos {{ background: rgba(255, 59, 48, 0.2); color: #ff8e88; }}
.badge-neg {{ background: rgba(47, 129, 247, 0.2); color: #8ec0ff; }}
.stage {{
  position: relative;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #090c10;
  overflow: hidden;
  min-width: 0;
  min-height: 0;
  padding: 12px;
}}
#annotator-canvas {{
  display: block;
  max-width: 100%;
  max-height: 100%;
  cursor: crosshair;
  box-shadow: 0 0 0 1px var(--border);
  background: #11161d;
}}
.empty-hint {{
  position: absolute;
  color: var(--muted);
  text-align: center;
  max-width: 420px;
  line-height: 1.6;
  pointer-events: none;
}}
.inspector {{
  display: flex;
  flex-direction: column;
  background: var(--panel);
  border-left: 1px solid var(--border);
  min-height: 0;
}}
.section {{
  padding: 10px;
  border-bottom: 1px solid var(--border);
}}
.section-title {{
  font-weight: 600;
  margin-bottom: 8px;
  display: flex;
  align-items: center;
  justify-content: space-between;
}}
.dot {{
  display: inline-block;
  width: 9px;
  height: 9px;
  border-radius: 50%;
  margin-right: 6px;
}}
.dot.pos {{ background: var(--pos); }}
.dot.neg {{ background: var(--neg); }}
.field {{
  display: flex;
  flex-direction: column;
  gap: 3px;
  margin-bottom: 7px;
}}
.field label {{ color: var(--muted); font-size: 11px; }}
.field select, .field input {{
  width: 100%;
  padding: 5px 7px;
  border-radius: 5px;
  border: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  font-size: 12px;
}}
.row-2 {{ display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }}
.points-list {{
  flex: 1;
  overflow-y: auto;
  padding: 8px;
}}
.pt-card {{
  border: 1px solid var(--border);
  background: var(--panel-alt);
  border-radius: 6px;
  padding: 7px 8px;
  margin-bottom: 6px;
  cursor: pointer;
}}
.pt-card.selected {{ border-color: var(--accent); background: rgba(88, 166, 255, 0.12); }}
.pt-head {{
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  margin-bottom: 4px;
}}
.pt-id {{
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-weight: 700;
  font-size: 12px;
}}
.pt-meta {{
  color: var(--muted);
  font-size: 11px;
  line-height: 1.45;
  word-break: break-all;
}}
.statusbar {{
  grid-column: 1 / 4;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 12px;
  background: var(--panel);
  border-top: 1px solid var(--border);
  color: var(--muted);
  font-size: 12px;
}}
.status-ok {{ color: var(--ok); }}
.status-err {{ color: #f85149; }}
</style>
</head>
<body>
<div class="app">
  <header class="topbar">
    <div style="display:flex;align-items:center;gap:10px;">
      <span class="topbar-title">Bubble Corpus Annotator</span>
      <span class="pill">左键 <strong style="color:var(--pos)">+正样本</strong> · 右键 <strong style="color:var(--neg)">-负样本</strong></span>
      <span class="pill" id="totals-pill">正 0 / 负 0</span>
    </div>
    <div class="topbar-actions">
      <label class="pill" style="cursor:pointer;">
        <input type="checkbox" id="toggle-zones" checked> 热区辅助线
      </label>
      <button class="btn" id="btn-prev" title="上一页 ([)">上一页</button>
      <button class="btn" id="btn-next" title="下一页 (])">下一页</button>
      <button class="btn" id="btn-undo" title="撤销最近标点 (Ctrl+Z)">撤销最近</button>
      <button class="btn" id="btn-export">导出 JSON</button>
      <button class="btn primary" id="btn-save">保存到 manifest.json</button>
    </div>
  </header>

  <aside class="sidebar">
    <div class="panel-head">
      <span>pages/ 图片列表</span>
      <span id="pages-count" style="color:var(--muted);font-weight:400;">0</span>
    </div>
    <div style="padding:6px;border-bottom:1px solid var(--border);">
      <input class="search-input" id="page-filter" placeholder="筛选文件名..." autocomplete="off">
    </div>
    <div class="page-list" id="page-list"></div>
  </aside>

  <main class="stage" id="stage">
    <canvas id="annotator-canvas" width="600" height="800"></canvas>
    <div class="empty-hint" id="empty-hint">
      当前 <code>pages/</code> 目录为空。<br>
      可使用 <code>--import-archive &lt;cbz&gt; --page &lt;n&gt; --book-id &lt;id&gt;</code> 抽取单页，或直接将图片放入 <code>pages/</code> 后刷新。
    </div>
  </main>

  <aside class="inspector">
    <div class="section">
      <div class="section-title"><span><span class="dot pos"></span>左键正样本参数</span></div>
      <div class="field">
        <label for="pos-archetype">9 大气泡原型 (archetype)</label>
        <select id="pos-archetype"></select>
      </div>
      <div class="row-2">
        <div class="field">
          <label for="pos-zone">热区 (zone)</label>
          <select id="pos-zone"></select>
        </div>
        <div class="field">
          <label for="pos-ratio">maxPageAreaRatio</label>
          <input id="pos-ratio" type="number" step="0.01" min="0.01" max="1.0" value="0.28">
        </div>
      </div>
      <div class="field" style="margin-bottom:0;">
        <label for="pos-note">备注 (note，可选)</label>
        <input id="pos-note" type="text" placeholder="如：细框/贴边/极小泡">
      </div>
    </div>

    <div class="section">
      <div class="section-title"><span><span class="dot neg"></span>右键负样本 / 冲突点参数</span></div>
      <div class="row-2">
        <div class="field">
          <label for="neg-kind">负样本类型 (kind)</label>
          <select id="neg-kind"></select>
        </div>
        <div class="field">
          <label for="neg-zone">热区 (zone)</label>
          <select id="neg-zone"></select>
        </div>
      </div>
      <div class="field" style="margin-bottom:0;">
        <label for="neg-note">备注 (note，可选)</label>
        <input id="neg-note" type="text" placeholder="如：黑发/夜空/纯留白">
      </div>
    </div>

    <div class="panel-head">
      <span id="points-head">当前页标点 (0)</span>
      <button class="btn danger" id="btn-delete-selected" disabled>删除选中</button>
    </div>
    <div class="points-list" id="points-list"></div>
  </aside>

  <footer class="statusbar">
    <span id="cursor-info">悬停画布查看归一化坐标 (nx, ny)</span>
    <span id="save-status">就绪</span>
  </footer>
</div>

<script>
(() => {{
  const ARCHETYPES = {archetypes_json};
  const NEG_KINDS = {neg_kinds_json};
  const ZONES = {zones_json};

  const state = {{
    pages: [],
    currentPage: null,
    manifest: {{ version: 1, positiveCases: [], negativeCases: [] }},
    selected: null,
    history: [],
    img: null,
    drawRect: {{ x: 0, y: 0, w: 0, h: 0 }},
  }};

  const el = {{
    pageList: document.getElementById('page-list'),
    pageFilter: document.getElementById('page-filter'),
    pagesCount: document.getElementById('pages-count'),
    totalsPill: document.getElementById('totals-pill'),
    stage: document.getElementById('stage'),
    canvas: document.getElementById('annotator-canvas'),
    emptyHint: document.getElementById('empty-hint'),
    toggleZones: document.getElementById('toggle-zones'),
    posArchetype: document.getElementById('pos-archetype'),
    posZone: document.getElementById('pos-zone'),
    posRatio: document.getElementById('pos-ratio'),
    posNote: document.getElementById('pos-note'),
    negKind: document.getElementById('neg-kind'),
    negZone: document.getElementById('neg-zone'),
    negNote: document.getElementById('neg-note'),
    pointsHead: document.getElementById('points-head'),
    pointsList: document.getElementById('points-list'),
    btnDeleteSelected: document.getElementById('btn-delete-selected'),
    btnPrev: document.getElementById('btn-prev'),
    btnNext: document.getElementById('btn-next'),
    btnUndo: document.getElementById('btn-undo'),
    btnExport: document.getElementById('btn-export'),
    btnSave: document.getElementById('btn-save'),
    cursorInfo: document.getElementById('cursor-info'),
    saveStatus: document.getElementById('save-status'),
  }};

  const ctx = el.canvas.getContext('2d');

  function populateSelect(select, pairs) {{
    select.innerHTML = '';
    for (const [val, label] of pairs) {{
      const opt = document.createElement('option');
      opt.value = val;
      opt.textContent = label;
      select.appendChild(opt);
    }}
  }}

  populateSelect(el.posArchetype, ARCHETYPES);
  populateSelect(el.posZone, ZONES);
  populateSelect(el.negKind, NEG_KINDS);
  populateSelect(el.negZone, ZONES);

  function inferZone(nx) {{
    if (nx < 1 / 3) return 'left_turn';
    if (nx > 2 / 3) return 'right_turn';
    return 'center';
  }}

  function setStatus(text, cls) {{
    el.saveStatus.textContent = text;
    el.saveStatus.className = cls || '';
  }}

  function nextCaseId(pageName, isPositive) {{
    const stem = pageName.replace(/\\.[^.]+$/, '');
    const prefix = isPositive ? `${{stem}}_c` : `${{stem}}_n`;
    const list = isPositive ? state.manifest.positiveCases : state.manifest.negativeCases;
    const used = new Set(list.map((c) => c.id));
    let n = 1;
    while (true) {{
      const candidate = `${{prefix}}${{String(n).padStart(2, '0')}}`;
      if (!used.has(candidate)) return candidate;
      n += 1;
    }}
  }}

  async function saveManifest() {{
    setStatus('正在保存...', '');
    try {{
      const resp = await fetch('/api/manifest', {{
        method: 'POST',
        headers: {{ 'Content-Type': 'application/json' }},
        body: JSON.stringify(state.manifest),
      }});
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error || `HTTP ${{resp.status}}`);
      state.manifest = data;
      setStatus(`已保存 (${{new Date().toLocaleTimeString()}})`, 'status-ok');
      renderSidebar();
      renderPointsList();
      drawCanvas();
    }} catch (err) {{
      setStatus(`保存失败: ${{err.message}}`, 'status-err');
    }}
  }}

  function countForPage(pageName) {{
    let p = 0;
    let n = 0;
    for (const item of state.manifest.positiveCases) if (item.page === pageName) p += 1;
    for (const item of state.manifest.negativeCases) if (item.page === pageName) n += 1;
    return {{ p, n }};
  }}

  function renderSidebar() {{
    const filter = (el.pageFilter.value || '').trim().toLowerCase();
    const filtered = state.pages.filter((name) => !filter || name.toLowerCase().includes(filter));
    el.pagesCount.textContent = `${{filtered.length}} / ${{state.pages.length}}`;
    el.totalsPill.textContent = `正 ${{state.manifest.positiveCases.length}} / 负 ${{state.manifest.negativeCases.length}}`;
    el.pageList.innerHTML = '';
    for (const name of filtered) {{
      const {{ p, n }} = countForPage(name);
      const row = document.createElement('div');
      row.className = 'page-item' + (name === state.currentPage ? ' active' : '');
      row.onclick = () => selectPage(name);

      const label = document.createElement('span');
      label.className = 'page-name';
      label.textContent = name;
      label.title = name;

      const badges = document.createElement('span');
      badges.className = 'badges';
      if (p > 0) {{
        const bp = document.createElement('span');
        bp.className = 'badge-pos';
        bp.textContent = `+${{p}}`;
        badges.appendChild(bp);
      }}
      if (n > 0) {{
        const bn = document.createElement('span');
        bn.className = 'badge-neg';
        bn.textContent = `-${{n}}`;
        badges.appendChild(bn);
      }}

      row.appendChild(label);
      row.appendChild(badges);
      el.pageList.appendChild(row);
    }}
  }}

  function renderPointsList() {{
    const page = state.currentPage;
    const pos = state.manifest.positiveCases.filter((c) => c.page === page);
    const neg = state.manifest.negativeCases.filter((c) => c.page === page);
    el.pointsHead.textContent = `当前页标点 (+${{pos.length}} / -${{neg.length}})`;
    el.pointsList.innerHTML = '';
    const hasSelected = Boolean(state.selected);
    el.btnDeleteSelected.disabled = !hasSelected;

    const addCard = (item, type) => {{
      const card = document.createElement('div');
      const isSel = state.selected && state.selected.type === type && state.selected.id === item.id;
      card.className = 'pt-card' + (isSel ? ' selected' : '');
      card.onclick = () => {{
        state.selected = {{ type, id: item.id }};
        renderPointsList();
        drawCanvas();
      }};

      const head = document.createElement('div');
      head.className = 'pt-head';
      const title = document.createElement('span');
      title.className = 'pt-id';
      title.innerHTML = `<span class="dot ${{type === 'pos' ? 'pos' : 'neg'}}"></span>${{item.id}}`;

      const delBtn = document.createElement('button');
      delBtn.className = 'btn danger';
      delBtn.style.padding = '2px 6px';
      delBtn.textContent = '删';
      delBtn.onclick = (ev) => {{
        ev.stopPropagation();
        deletePoint(type, item.id);
      }};
      head.appendChild(title);
      head.appendChild(delBtn);

      const meta = document.createElement('div');
      meta.className = 'pt-meta';
      if (type === 'pos') {{
        meta.textContent = `(${{item.nx.toFixed(4)}}, ${{item.ny.toFixed(4)}}) · ${{item.archetype}} · ${{item.zone}} · max=${{item.maxPageAreaRatio}}` + (item.note ? ` · ${{item.note}}` : '');
      }} else {{
        meta.textContent = `(${{item.nx.toFixed(4)}}, ${{item.ny.toFixed(4)}}) · ${{item.kind}} · ${{item.zone}}` + (item.note ? ` · ${{item.note}}` : '');
      }}

      card.appendChild(head);
      card.appendChild(meta);
      el.pointsList.appendChild(card);
    }};

    for (const item of pos) addCard(item, 'pos');
    for (const item of neg) addCard(item, 'neg');
  }}

  function deletePoint(type, id) {{
    if (type === 'pos') {{
      state.manifest.positiveCases = state.manifest.positiveCases.filter((c) => c.id !== id);
    }} else {{
      state.manifest.negativeCases = state.manifest.negativeCases.filter((c) => c.id !== id);
    }}
    state.history = state.history.filter((h) => !(h.type === type && h.id === id));
    if (state.selected && state.selected.type === type && state.selected.id === id) {{
      state.selected = null;
    }}
    void saveManifest();
  }}

  function undoLast() {{
    if (state.history.length > 0) {{
      const last = state.history.pop();
      deletePoint(last.type, last.id);
      return;
    }}
    const page = state.currentPage;
    if (!page) return;
    for (let i = state.manifest.positiveCases.length - 1; i >= 0; i -= 1) {{
      if (state.manifest.positiveCases[i].page === page) {{
        deletePoint('pos', state.manifest.positiveCases[i].id);
        return;
      }}
    }}
    for (let i = state.manifest.negativeCases.length - 1; i >= 0; i -= 1) {{
      if (state.manifest.negativeCases[i].page === page) {{
        deletePoint('neg', state.manifest.negativeCases[i].id);
        return;
      }}
    }}
  }}

  function resizeAndDraw() {{
    const rect = el.stage.getBoundingClientRect();
    const availW = Math.max(200, Math.floor(rect.width - 24));
    const availH = Math.max(200, Math.floor(rect.height - 24));
    if (!state.img || !state.img.naturalWidth) {{
      el.canvas.width = Math.min(availW, 640);
      el.canvas.height = Math.min(availH, 860);
      state.drawRect = {{ x: 0, y: 0, w: 0, h: 0 }};
      drawCanvas();
      return;
    }}
    const scale = Math.min(availW / state.img.naturalWidth, availH / state.img.naturalHeight);
    const drawW = Math.max(1, Math.round(state.img.naturalWidth * scale));
    const drawH = Math.max(1, Math.round(state.img.naturalHeight * scale));
    el.canvas.width = drawW;
    el.canvas.height = drawH;
    state.drawRect = {{ x: 0, y: 0, w: drawW, h: drawH }};
    drawCanvas();
  }}

  function drawCanvas() {{
    const w = el.canvas.width;
    const h = el.canvas.height;
    ctx.clearRect(0, 0, w, h);
    if (!state.img || !state.drawRect.w) return;
    ctx.drawImage(state.img, 0, 0, w, h);

    if (el.toggleZones.checked) {{
      ctx.save();
      ctx.strokeStyle = 'rgba(255, 255, 0, 0.45)';
      ctx.lineWidth = 1;
      ctx.setLineDash([6, 4]);
      for (const frac of [1 / 3, 2 / 3]) {{
        const x = Math.round(w * frac) + 0.5;
        ctx.beginPath();
        ctx.moveTo(x, 0);
        ctx.lineTo(x, h);
        ctx.stroke();
      }}
      ctx.restore();
    }}

    const page = state.currentPage;
    for (const item of state.manifest.positiveCases) {{
      if (item.page !== page) continue;
      const x = item.nx * w;
      const y = item.ny * h;
      const selected = state.selected && state.selected.type === 'pos' && state.selected.id === item.id;
      ctx.save();
      ctx.strokeStyle = selected ? '#ffe600' : '#ff2d20';
      ctx.lineWidth = selected ? 3 : 2;
      ctx.beginPath();
      ctx.moveTo(x - 11, y);
      ctx.lineTo(x + 11, y);
      ctx.moveTo(x, y - 11);
      ctx.lineTo(x, y + 11);
      ctx.stroke();
      ctx.beginPath();
      ctx.arc(x, y, 6, 0, Math.PI * 2);
      ctx.stroke();
      drawLabel(item.id, x + 9, y - 9, selected ? '#ffe600' : '#ff2d20', '#000');
      ctx.restore();
    }}

    for (const item of state.manifest.negativeCases) {{
      if (item.page !== page) continue;
      const x = item.nx * w;
      const y = item.ny * h;
      const selected = state.selected && state.selected.type === 'neg' && state.selected.id === item.id;
      ctx.save();
      ctx.strokeStyle = selected ? '#00e5ff' : '#2f81f7';
      ctx.lineWidth = selected ? 3 : 2;
      ctx.beginPath();
      ctx.moveTo(x - 8, y - 8);
      ctx.lineTo(x + 8, y + 8);
      ctx.moveTo(x + 8, y - 8);
      ctx.lineTo(x - 8, y + 8);
      ctx.stroke();
      ctx.beginPath();
      ctx.arc(x, y, 7, 0, Math.PI * 2);
      ctx.stroke();
      drawLabel(item.id, x + 9, y + 12, selected ? '#00e5ff' : '#2f81f7', '#fff');
      ctx.restore();
    }}
  }}

  function drawLabel(text, x, y, bg, fg) {{
    ctx.font = 'bold 11px ui-monospace, SFMono-Regular, Menlo, monospace';
    const padX = 4;
    const tw = ctx.measureText(text).width + padX * 2;
    const th = 15;
    const lx = Math.max(2, Math.min(el.canvas.width - tw - 2, x));
    const ly = Math.max(th + 2, Math.min(el.canvas.height - 2, y));
    ctx.fillStyle = bg;
    ctx.fillRect(lx, ly - th, tw, th);
    ctx.fillStyle = fg;
    ctx.fillText(text, lx + padX, ly - 3);
  }}

  function eventToNormalized(ev) {{
    const rect = el.canvas.getBoundingClientRect();
    if (!(rect.width > 0) || !(rect.height > 0)) return null;
    const nx = Math.max(0, Math.min(1, (ev.clientX - rect.left) / rect.width));
    const ny = Math.max(0, Math.min(1, (ev.clientY - rect.top) / rect.height));
    return {{ nx: Number(nx.toFixed(5)), ny: Number(ny.toFixed(5)) }};
  }}

  function selectPage(name) {{
    state.currentPage = name;
    state.selected = null;
    el.emptyHint.style.display = name ? 'none' : 'block';
    renderSidebar();
    renderPointsList();
    if (!name) {{
      state.img = null;
      resizeAndDraw();
      return;
    }}
    const img = new Image();
    img.onload = () => {{
      if (state.currentPage !== name) return;
      state.img = img;
      resizeAndDraw();
    }};
    img.src = `/pages/${{encodeURIComponent(name)}}`;
  }}

  function stepPage(delta) {{
    if (!state.pages.length) return;
    const idx = state.pages.indexOf(state.currentPage);
    const nextIdx = (idx < 0 ? 0 : idx + delta + state.pages.length) % state.pages.length;
    selectPage(state.pages[nextIdx]);
  }}

  el.canvas.addEventListener('mousemove', (ev) => {{
    const pt = eventToNormalized(ev);
    if (!pt || !state.currentPage) return;
    el.cursorInfo.textContent = `${{state.currentPage}} · nx=${{pt.nx.toFixed(4)}}, ny=${{pt.ny.toFixed(4)}} · 自动热区=${{inferZone(pt.nx)}}`;
  }});

  el.canvas.addEventListener('click', (ev) => {{
    if (ev.button !== 0 || !state.currentPage || !state.img) return;
    const pt = eventToNormalized(ev);
    if (!pt) return;
    const ratioRaw = Number.parseFloat(el.posRatio.value);
    const maxPageAreaRatio = Number.isFinite(ratioRaw) && ratioRaw > 0 && ratioRaw <= 1 ? Number(ratioRaw.toFixed(4)) : 0.28;
    const zone = el.posZone.value === 'auto' ? inferZone(pt.nx) : el.posZone.value;
    const item = {{
      id: nextCaseId(state.currentPage, true),
      page: state.currentPage,
      nx: pt.nx,
      ny: pt.ny,
      archetype: el.posArchetype.value || 'oval_standard',
      zone,
      maxPageAreaRatio,
      note: (el.posNote.value || '').trim(),
    }};
    state.manifest.positiveCases.push(item);
    state.history.push({{ type: 'pos', id: item.id }});
    state.selected = {{ type: 'pos', id: item.id }};
    void saveManifest();
  }});

  el.canvas.addEventListener('contextmenu', (ev) => {{
    ev.preventDefault();
    if (!state.currentPage || !state.img) return;
    const pt = eventToNormalized(ev);
    if (!pt) return;
    const zone = el.negZone.value === 'auto' ? inferZone(pt.nx) : el.negZone.value;
    const item = {{
      id: nextCaseId(state.currentPage, false),
      page: state.currentPage,
      nx: pt.nx,
      ny: pt.ny,
      zone,
      kind: el.negKind.value || 'blank_background',
      note: (el.negNote.value || '').trim(),
    }};
    state.manifest.negativeCases.push(item);
    state.history.push({{ type: 'neg', id: item.id }});
    state.selected = {{ type: 'neg', id: item.id }};
    void saveManifest();
  }});

  el.toggleZones.addEventListener('change', drawCanvas);
  el.pageFilter.addEventListener('input', renderSidebar);
  el.btnPrev.addEventListener('click', () => stepPage(-1));
  el.btnNext.addEventListener('click', () => stepPage(1));
  el.btnUndo.addEventListener('click', undoLast);
  el.btnSave.addEventListener('click', () => void saveManifest());
  el.btnDeleteSelected.addEventListener('click', () => {{
    if (state.selected) deletePoint(state.selected.type, state.selected.id);
  }});
  el.btnExport.addEventListener('click', () => {{
    const blob = new Blob([JSON.stringify(state.manifest, null, 2) + '\\n'], {{ type: 'application/json' }});
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = 'manifest.json';
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }});

  window.addEventListener('resize', resizeAndDraw);
  window.addEventListener('keydown', (ev) => {{
    const tag = (ev.target && ev.target.tagName || '').toLowerCase();
    if (tag === 'input' || tag === 'select' || tag === 'textarea') return;
    if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'z') {{
      ev.preventDefault();
      undoLast();
    }} else if (ev.key === '[') {{
      stepPage(-1);
    }} else if (ev.key === ']') {{
      stepPage(1);
    }} else if ((ev.key === 'Delete' || ev.key === 'Backspace') && state.selected) {{
      ev.preventDefault();
      deletePoint(state.selected.type, state.selected.id);
    }}
  }});

  async function init() {{
    const [pagesResp, manifestResp] = await Promise.all([
      fetch('/api/pages'),
      fetch('/api/manifest'),
    ]);
    const pagesData = await pagesResp.json();
    const manifestData = await manifestResp.json();
    state.pages = Array.isArray(pagesData.pages) ? pagesData.pages : [];
    state.manifest = manifestData && typeof manifestData === 'object'
      ? manifestData
      : {{ version: 1, positiveCases: [], negativeCases: [] }};
    if (!Array.isArray(state.manifest.positiveCases)) state.manifest.positiveCases = [];
    if (!Array.isArray(state.manifest.negativeCases)) state.manifest.negativeCases = [];
    renderSidebar();
    if (state.pages.length > 0) {{
      selectPage(state.pages[0]);
    }} else {{
      el.emptyHint.style.display = 'block';
    }}
  }}

  void init();
}})();
</script>
</body>
</html>
"""


def make_handler(corpus_dir: Path, lock: threading.Lock) -> type[BaseHTTPRequestHandler]:
    html_bytes = build_index_html().encode("utf-8")
    pages_root = (corpus_dir / "pages").resolve()

    class AnnotatorHandler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args: Any) -> None:
            if not getattr(self.server, "quiet", False):
                super().log_message(fmt, *args)

        def _send_bytes(self, status: int, content_type: str, body: bytes) -> None:
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def _send_json(self, status: int, obj: Any) -> None:
            body = json.dumps(obj, ensure_ascii=False).encode("utf-8")
            self._send_bytes(status, "application/json; charset=utf-8", body)

        def do_GET(self) -> None:
            parsed = urlsplit(self.path)
            path = parsed.path

            if path in ("/", "/index.html"):
                self._send_bytes(HTTPStatus.OK, "text/html; charset=utf-8", html_bytes)
                return

            if path == "/api/pages":
                with lock:
                    pages = list_corpus_pages(corpus_dir)
                self._send_json(HTTPStatus.OK, {"pages": pages})
                return

            if path == "/api/manifest":
                with lock:
                    manifest = load_manifest(corpus_dir)
                self._send_json(HTTPStatus.OK, manifest)
                return

            if path.startswith("/pages/"):
                raw_name = unquote(path[len("/pages/"):])
                if not raw_name or "/" in raw_name or "\\" in raw_name or raw_name in (".", "..") or ".." in raw_name:
                    self._send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid page filename"})
                    return
                candidate = (pages_root / raw_name).resolve()
                try:
                    candidate.relative_to(pages_root)
                except ValueError:
                    self._send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid page path"})
                    return
                if not candidate.is_file() or candidate.suffix.lower() not in IMAGE_EXTENSIONS:
                    self._send_json(HTTPStatus.NOT_FOUND, {"error": "page not found"})
                    return
                ctype, _ = mimetypes.guess_type(candidate.name)
                self._send_bytes(HTTPStatus.OK, ctype or "application/octet-stream", candidate.read_bytes())
                return

            self._send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

        def do_POST(self) -> None:
            parsed = urlsplit(self.path)
            if parsed.path != "/api/manifest":
                self._send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
                return
            try:
                length = int(self.headers.get("Content-Length") or "0")
            except ValueError:
                self._send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid Content-Length"})
                return
            if length <= 0 or length > MAX_MANIFEST_BODY_BYTES:
                self._send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid request body size"})
                return
            raw_body = self.rfile.read(length)
            try:
                decoded = json.loads(raw_body.decode("utf-8"))
                with lock:
                    saved = save_manifest_atomic(corpus_dir, decoded)
            except (UnicodeDecodeError, json.JSONDecodeError, ValueError, KeyError, TypeError) as exc:
                self._send_json(HTTPStatus.BAD_REQUEST, {"error": str(exc)})
                return
            self._send_json(HTTPStatus.OK, saved)

    return AnnotatorHandler


def run_self_test() -> int:
    """Offline stdlib self-test: verifies archive import, HTTP UI, pages, and manifest API."""
    with tempfile.TemporaryDirectory(prefix="bubble-annotator-selftest-") as tmp:
        root = Path(tmp)
        corpus_dir = root / "corpus"
        archive_path = root / "synthetic_book.cbz"

        # Minimal distinct payloads with JPEG SOI/EOI markers (out-of-order inside ZIP).
        jpg_payloads = {
            "003.jpg": b"\xff\xd8\xff\xe0\x00\x10JFIF\x00PAGE3\xff\xd9",
            "001.jpg": b"\xff\xd8\xff\xe0\x00\x10JFIF\x00PAGE1\xff\xd9",
            "002.jpg": b"\xff\xd8\xff\xe0\x00\x10JFIF\x00PAGE2\xff\xd9",
        }
        with zipfile.ZipFile(archive_path, "w", compression=zipfile.ZIP_STORED) as zf:
            zf.writestr("__MACOSX/._001.jpg", b"junk")
            zf.writestr("readme.txt", b"ignored text file")
            for name, data in jpg_payloads.items():
                zf.writestr(name, data)

        # 1. Verify --import-archive lexicographical extraction (page 2 -> 002.jpg).
        extracted = import_archive_page(archive_path, 2, "book_a", corpus_dir)
        assert extracted == corpus_dir / "pages" / "book_a_p002.jpg", extracted
        assert extracted.read_bytes() == jpg_payloads["002.jpg"], "extracted page bytes mismatch"

        # Verify validation errors on invalid inputs.
        for bad_page, bad_id in ((0, "book_a"), (4, "book_a"), (1, "../escape")):
            try:
                import_archive_page(archive_path, bad_page, bad_id, corpus_dir)
                raise AssertionError(f"expected ValueError for page={bad_page}, id={bad_id}")
            except ValueError:
                pass

        # 2. Spin up local HTTP server on ephemeral 127.0.0.1 port and test API round-trip.
        lock = threading.Lock()
        server = ThreadingHTTPServer(("127.0.0.1", 0), make_handler(corpus_dir, lock))
        server.quiet = True  # type: ignore[attr-defined]
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        base_url = f"http://127.0.0.1:{port}"
        try:
            with urlopen(f"{base_url}/", timeout=5) as resp:
                html = resp.read().decode("utf-8")
                assert resp.status == 200 and "<canvas" in html and "/api/manifest" in html

            with urlopen(f"{base_url}/api/pages", timeout=5) as resp:
                pages_json = json.loads(resp.read().decode("utf-8"))
                assert pages_json == {"pages": ["book_a_p002.jpg"]}, pages_json

            with urlopen(f"{base_url}/pages/book_a_p002.jpg", timeout=5) as resp:
                assert resp.status == 200
                assert resp.read() == jpg_payloads["002.jpg"]

            # Path traversal must be rejected.
            try:
                urlopen(f"{base_url}/pages/..%2Fmanifest.json", timeout=5)
                raise AssertionError("expected HTTP error for traversal path")
            except HTTPError as err:
                assert err.code in (400, 404), err.code

            # Initial manifest returns empty lists.
            with urlopen(f"{base_url}/api/manifest", timeout=5) as resp:
                initial = json.loads(resp.read().decode("utf-8"))
                assert initial["positiveCases"] == [] and initial["negativeCases"] == [], initial

            # POST manifest round-trip and disk persistence.
            sample_manifest = {
                "version": 1,
                "positiveCases": [
                    {
                        "id": "book_a_p002_c01",
                        "page": "book_a_p002.jpg",
                        "nx": 0.25,
                        "ny": 0.42,
                        "archetype": "oval_standard",
                        "zone": "left_turn",
                        "maxPageAreaRatio": 0.28,
                        "note": "synthetic test bubble",
                    }
                ],
                "negativeCases": [
                    {
                        "id": "book_a_p002_n01",
                        "page": "book_a_p002.jpg",
                        "nx": 0.81,
                        "ny": 0.65,
                        "zone": "right_turn",
                        "kind": "blank_background",
                        "note": "synthetic blank margin",
                    }
                ],
            }
            req = Request(
                f"{base_url}/api/manifest",
                data=json.dumps(sample_manifest).encode("utf-8"),
                headers={"Content-Type": "application/json"},
                method="POST",
            )
            with urlopen(req, timeout=5) as resp:
                saved = json.loads(resp.read().decode("utf-8"))
                assert resp.status == 200
                assert len(saved["positiveCases"]) == 1
                assert len(saved["negativeCases"]) == 1

            with urlopen(f"{base_url}/api/manifest", timeout=5) as resp:
                reloaded = json.loads(resp.read().decode("utf-8"))
                assert reloaded == saved, (reloaded, saved)
            disk_manifest = json.loads((corpus_dir / "manifest.json").read_text(encoding="utf-8"))
            assert disk_manifest == saved, (disk_manifest, saved)

            # Invalid manifest payload must return 400.
            bad_req = Request(
                f"{base_url}/api/manifest",
                data=b'{"positiveCases": "not-a-list"}',
                headers={"Content-Type": "application/json"},
                method="POST",
            )
            try:
                urlopen(bad_req, timeout=5)
                raise AssertionError("expected 400 on malformed manifest")
            except HTTPError as err:
                assert err.code == 400, err.code
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=5)

    print("[PASS] bubble-corpus-annotator self-test passed")
    return 0


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--corpus-dir",
        type=Path,
        default=resolve_default_corpus_dir(),
        help="Corpus directory containing pages/ and manifest.json "
        "(default: $REAL_BUBBLE_CORPUS_DIR or ~/.local/share/fake-komga-115/real-bubble-corpus)",
    )
    parser.add_argument(
        "--port",
        type=int,
        default=DEFAULT_PORT,
        help=f"Local TCP port on 127.0.0.1 (default: {DEFAULT_PORT})",
    )
    parser.add_argument(
        "--import-archive",
        type=Path,
        default=None,
        help="Optional CBZ/ZIP archive to extract a single page into pages/<book-id>_p<page:03d>.jpg",
    )
    parser.add_argument(
        "--page",
        type=int,
        default=None,
        help="1-based page number (lexicographical image order) used with --import-archive",
    )
    parser.add_argument(
        "--book-id",
        type=str,
        default=None,
        help="Short identifier (e.g. book_a) used with --import-archive",
    )
    parser.add_argument(
        "--serve",
        action="store_true",
        help="Start the web annotator server even after running --import-archive",
    )
    parser.add_argument(
        "--self-test",
        action="store_true",
        help="Run offline stdlib self-test (archive import + HTTP manifest API) and exit",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if args.self_test:
        return run_self_test()

    corpus_dir = args.corpus_dir.expanduser().resolve()

    if args.import_archive is not None:
        if args.page is None or not args.book_id:
            print("ERROR: --import-archive requires both --page <1based> and --book-id <id>", file=sys.stderr)
            return 2
        try:
            out_path = import_archive_page(args.import_archive.expanduser(), args.page, args.book_id, corpus_dir)
        except Exception as exc:
            print(f"ERROR: failed to import archive page: {exc}", file=sys.stderr)
            return 1
        print(f"[IMPORTED] {out_path}")
        if not args.serve:
            return 0
    elif args.page is not None or args.book_id is not None:
        print("ERROR: --page and --book-id can only be used together with --import-archive", file=sys.stderr)
        return 2

    (corpus_dir / "pages").mkdir(parents=True, exist_ok=True)
    lock = threading.Lock()
    server = ThreadingHTTPServer(("127.0.0.1", args.port), make_handler(corpus_dir, lock))
    actual_port = server.server_address[1]
    print(f"Bubble Corpus Annotator listening on http://127.0.0.1:{actual_port}/")
    print(f"Corpus directory: {corpus_dir}")
    print("Press Ctrl+C to stop.")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        print("\nShutting down annotator...")
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
