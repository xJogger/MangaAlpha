#!/usr/bin/env python3
"""
Reproducible 3-hop deterministic builder for MangaAlpha's embedded authoritative
cross-lingual & multi-publisher dictionary (internal/bangumi/assets/bgm_crosslingual_v2.bin.gz).

Zero LLM generation, 100% grounded in public authoritative snapshots:
  Hop 1: Latest Bangumi official Archive (github.com/bangumi/Archive):
         - Full multi-publishers (出版社 + 其他出版社) and multi-CN names for all Type-1 books
         - Safe Type-2 Anime -> Type-1 Book HK/TW/CN alias backflow via subject-relations.jsonlines
           (strict normalized JP stem check + non-spinoff/non-anime-suffix filter)
  Hop 2: Authoritative Wikidata + jawiki <-> zhwiki entity bridge:
         - Wikidata P5732 (Bangumi subject ID) + P6298 (Bangumi person ID) + labels/aliases
         - zhwiki page.sql.gz + langlinks.sql.gz + redirect.sql.gz (jawiki <-> zhwiki)
         - Targeted zhwiki multistream XML scan for aligned manga pages (Infobox animanga + NoteTA + ISBN)
  Hop 3: zhwiki HK/TW/CN regional conversion extraction:
         - Redirect titles -> target aligned manga page
         - {{Infobox animanga}} zh-cn / zh-tw / zh-hk / zh-sg titles
         - {{NoteTA}} and Module:CGroup/{Anime,ACG,Comics} regional conversion rules

Four-stage anti-pollution filter:
  1) Drop fragments colliding with subject's own authors/publishers
  2) Drop <2-char generic words, pure years/volumes/edition labels, >48-char sentences
  3) Drop anime/derivative/wiki-list suffixes (外传/剧场版/OVA/第N季/角色列表/...)
  4) Strip Wikipedia disambiguation parens "(漫画)" and drop redirects colliding with
     another higher-rank Bangumi manga's exact primary title.

Binary format ("BGMD" v2, gzipped):
  Header (20B): "BGMD" | u32(2) | u32(num_strings) | u32(num_subjects) | u32(flags=0)
  Strings:      num_strings * (uvarint(byte_len) + utf8_bytes)
  Subjects:     num_subjects sorted ascending by subject_id:
                  uvarint(delta_subject_id)
                  uvarint(num_aliases) + num_aliases * uvarint(str_id)
                  uvarint(num_publishers) + num_publishers * uvarint(str_id)
  Trailer (4B): IEEE CRC32 (uint32 LE) over all uncompressed bytes before trailer.
"""

from __future__ import annotations

import argparse
import bz2
import collections
import concurrent.futures
import gzip
import io
import json
import os
import re
import struct
import sys
import time
import unicodedata
import urllib.parse
import urllib.request
import zipfile
import zlib
from pathlib import Path
from typing import Any, Dict, Iterable, List, Optional, Set, Tuple

USER_AGENT = "MangaAlphaCrossLingualBuilder/2.0 (https://github.com/xJogger/fake-komga-115)"

WIKI_DISAMBIG_RE = re.compile(
    r"\s*[（(]\s*(?:漫画|漫畫|日本漫画|日本漫畫|轻小说|輕小說|小说|小說|动画|動畫|作品|系列|单行本|單行本|游戏|遊戲|ACG|Manga|manga)\s*[)）]\s*$"
)
ALWAYS_FORBIDDEN_ALIAS_RE = re.compile(
    r"(?i)(?:角色列表|人物列表|登场人物|登場人物|章节列表|章節列表|单行本列表|單行本列表|话数列表|話數列表|剧集列表|劇集列表|"
    r"维基|維基|wikipedia|分类:|template:|系列$|消歧义|消歧義|电视特别版|電視特別版|处理器|處理器|freescale|摩托罗拉|摩托羅拉|"
    r"\btv\s*series\b|\(\s*(?:电影|電影|电视剧|電視劇|动画|動畫|游戏|遊戲|广播剧|廣播劇|舞台剧|舞台劇|真人版|音乐|音樂|歌曲|单曲|單曲|(?:19|20)\d{2}[^)]*)\s*\)|"
    r"\s+s[2-9]$|\s+part\s*(?:ii|iii|iv|v|vi|[2-9])$)"
)
ANIME_OR_DERIV_SUFFIX_RE = re.compile(
    r"(?i)(?:剧场版|劇場版|电影版|電影版|动画版|動畫版|电视动画|電視動畫|\btv\s*动画|\btv\s*動畫|\bova\b|\boad\b|\bona\b|"
    r"第\s*[0-9一二三四五六七八九十]+\s*[季期]|season\s*\d+|外传|外傳|前传|前傳|番外篇|特别篇|特別篇|总集篇|總集編|"
    r"广播剧|廣播劇|真人版|舞台剧|舞台劇|音乐剧|音樂劇|游戏版|遊戲版|轻小说|輕小說|设定集|設定集|画集|畫集|公式书|公式書)"
)
NOTETA_T_PARAM_RE = re.compile(r"\|\s*T\s*=\s*([^|}\n]+)")
PURE_YEAR_OR_VOL_RE = re.compile(
    r"(?i)^(?:19\d{2}|20\d{2}|第?\d+[卷册冊集话話部季期]?|vol\.?\s*\d+|完全版|爱藏版|愛藏版|文库版|文庫版|新装版|新裝版|典藏版|豪华版|豪華版|合订本|合訂本|单行本|單行本|漫画|漫畫|电子版|電子版|全彩|彩版)$"
)
FRACTION_RE = re.compile(r"[0-9０-９]+\s*[/／]\s*[0-9０-９]+")
LATIN_JOIN_RE = re.compile(r"[A-Za-z0-9]+(?:[/;]+[A-Za-z0-9]+)+")
JP_ANIME_TAIL_RE = re.compile(
    r"(?i)(?:\s*(?:the\s+animation|animation|tv|ova|oad|ona|movie|film|第[0-9一二三四五六七八九十]+[期季]|season\s*\d+))+$"
)
YEAR_RE = re.compile(r"\b(19[4-9]\d|20[0-3]\d)\b")
ISBN_RE = re.compile(r"(?:97[89][-\s]?)?(?:\d[-\s]?){9}[\dXx]")
ZH_CONV_RULE_RE = re.compile(r"zh-(?:cn|hans|tw|hk|hant|mo|sg)\s*:\s*([^;}\n]+)", re.IGNORECASE)
NOTETA_G_RE = re.compile(r"\|\s*G\d*\s*=\s*([^|}\n]+)")
CGROUP_ITEM_RE = re.compile(r"Item\s*\(\s*(?:nil|'[^']*'|\"[^\"]*\")\s*,\s*['\"]([^'\"]+)['\"]\s*\)")
INFOBOX_TITLE_KEYS = {
    "中文名", "简体中文名", "簡體中文名", "繁体中文名", "繁體中文名",
    "港台译名", "港台譯名", "台湾译名", "台灣譯名", "香港译名", "香港譯名",
    "台译", "台譯", "港译", "港譯", "译名", "譯名",
}
WIKI_INFOBOX_CN_RE = re.compile(
    r"\|\s*(?:中文名|简体中文名|簡體中文名|繁体中文名|繁體中文名|台湾译名|台灣譯名|香港译名|香港譯名|中国大陆译名|中國大陸譯名|新加坡译名|新加坡譯名|澳門譯名|港澳译名|港澳譯名|别名|別名|譯名|译名|title_cn|title_tw|title_hk|zh-cn|zh-tw|zh-hk)\s*=\s*([^\n|{}]+)",
    re.IGNORECASE,
)
WIKI_INFOBOX_AUTHOR_RE = re.compile(
    r"\|\s*(?:作者|原作|作画|作畫|漫画|漫畫|author|writer|illustrator)\s*=\s*([^\n|{}]+)",
    re.IGNORECASE,
)
WIKI_INFOBOX_YEAR_RE = re.compile(
    r"\|\s*(?:开始|開始|发售|發售|连载|連載|first|start|date|出版)\s*=\s*([^\n|{}]+)",
    re.IGNORECASE,
)

# Minimal traditional -> simplified map for matching consistency (supplemented by opencc if installed)
_OPENCC = None
try:
    import opencc  # type: ignore
    _OPENCC = opencc.OpenCC("t2s")
except Exception:
    _OPENCC = None


def to_simplified(s: str) -> str:
    s = unicodedata.normalize("NFKC", s or "").strip()
    if _OPENCC is not None:
        return _OPENCC.convert(s)
    return s


def norm_key(s: str) -> str:
    s = to_simplified(s).lower()
    out = []
    for ch in s:
        if ch.isalnum() or ("\u4e00" <= ch <= "\u9fff") or ("\u3040" <= ch <= "\u30ff"):
            out.append(ch)
    return "".join(out)


def norm_jp_stem(s: str) -> str:
    s = unicodedata.normalize("NFKC", s or "").strip()
    s = WIKI_DISAMBIG_RE.sub("", s)
    s = JP_ANIME_TAIL_RE.sub("", s).strip()
    return norm_key(s)


def clean_wiki_markup(val: str) -> str:
    s = re.sub(r"<!--.*?-->", "", val, flags=re.DOTALL)
    s = re.sub(r"<ref[^>]*>.*?</ref>", "", s, flags=re.DOTALL | re.IGNORECASE)
    s = re.sub(r"<ref[^>]*/?>", "", s, flags=re.IGNORECASE)
    s = re.sub(r"<br\s*/?>", " / ", s, flags=re.IGNORECASE)
    s = re.sub(r"<[^>]+>", "", s)
    # [[Target|Display]] -> Display, [[Title]] -> Title
    s = re.sub(r"\[\[[^|\]]+\|([^\]]+)\]\]", r"\1", s)
    s = re.sub(r"\[\[([^\]]+)\]\]", r"\1", s)
    # Remove simple templates like {{lj|...}} / {{lang|ja|...}} -> inner text
    s = re.sub(r"\{\{(?:lj|lang\|[a-z-]+|nihongo)\|([^}|]+)[^}]*\}\}", r"\1", s, flags=re.IGNORECASE)
    s = re.sub(r"\{\{[^}]+\}\}", "", s)
    s = s.replace("'''", "").replace("''", "")
    return s.strip()


def split_safe_aliases(raw: str) -> List[str]:
    s = (raw or "").strip()
    if not s:
        return []
    # Protect fractions like 1/2 and Latin abbreviations like Fate/stay
    protected: List[str] = []

    def _stash(m: re.Match[str]) -> str:
        protected.append(m.group(0))
        return f"\x00P{len(protected)-1}\x00"

    s = FRACTION_RE.sub(_stash, s)
    s = LATIN_JOIN_RE.sub(_stash, s)
    parts = re.split(r"[/／、;；]", s)
    out: List[str] = []
    for p in parts:
        for i, orig in enumerate(protected):
            p = p.replace(f"\x00P{i}\x00", orig)
        p = p.strip(" \t\r\n「」『』《》【】\"'")
        if p:
            out.append(p)
    return out


def split_multi_value(raw: str) -> List[str]:
    parts = re.split(r"[/／、,，;；\n]", raw or "")
    out: List[str] = []
    for p in parts:
        p = re.sub(r"[（(][^()（）]{1,24}[)）]", "", p).strip(" \t\r\n[]")
        if p and p not in out:
            out.append(p)
    return out


def parse_bgm_infobox(raw: str) -> Dict[str, Any]:
    info: Dict[str, Any] = {
        "cn_titles": [],
        "aliases": [],
        "authors": [],
        "publishers": [],
        "magazine": "",
        "year": 0,
        "isbns": [],
    }
    if not raw:
        return info
    lines = raw.replace("\r\n", "\n").split("\n")
    in_block = False
    cur_key = ""
    block_items: List[str] = []

    def flush() -> None:
        nonlocal in_block, cur_key, block_items
        if cur_key and block_items:
            sk = to_simplified(cur_key)
            is_alias = sk in {"别名", "译名", "港译", "台译", "其他名称", "其它名称"} or sk.startswith("版本")
            is_pub = sk in {"出版社", "其他出版社"}
            for item in block_items:
                if "|" in item:
                    k, v = item.split("|", 1)
                    k, v = k.strip(), v.strip()
                    ks = to_simplified(k)
                    if is_alias:
                        if not sk.startswith("版本") or ks in {"版本名", "别名", "译名", "港译", "台译"}:
                            for p in split_safe_aliases(v):
                                info["aliases"].append((p, len(split_safe_aliases(v)) > 1))
                    elif is_pub:
                        for p in split_multi_value(v):
                            if p not in info["publishers"]:
                                info["publishers"].append(p)
                else:
                    if is_alias:
                        parts = split_safe_aliases(item)
                        for p in parts:
                            info["aliases"].append((p, len(parts) > 1))
                    elif is_pub:
                        for p in split_multi_value(item):
                            if p not in info["publishers"]:
                                info["publishers"].append(p)
        in_block = False
        cur_key = ""
        block_items = []

    for line in lines:
        t = line.strip()
        if not t or t.startswith("{{") or t == "}}":
            if t == "}}" and in_block:
                flush()
            continue
        if in_block:
            if t == "}":
                flush()
                continue
            if t.startswith("[") and t.endswith("]"):
                block_items.append(t[1:-1].strip())
            continue
        if not t.startswith("|") or "=" not in t:
            continue
        k, v = t[1:].split("=", 1)
        k, v = k.strip(), v.strip()
        if v == "{":
            in_block = True
            cur_key = k
            block_items = []
            continue
        if v.startswith("{") and v.endswith("}"):
            inner = v[1:-1].strip().strip("[]")
            if inner:
                in_block = True
                cur_key = k
                block_items = [inner]
                flush()
            continue
        sk = to_simplified(k)
        if sk in {"中文名", "简体中文名", "繁体中文名", "港台译名", "台湾译名", "香港译名"}:
            if v and v not in info["cn_titles"]:
                info["cn_titles"].append(v)
        elif sk in {"别名", "其它名称", "其他名称", "译名", "港译", "台译"}:
            parts = split_safe_aliases(v)
            for p in parts:
                info["aliases"].append((p, len(parts) > 1))
        elif sk in {"作者", "原作", "脚本", "剧本", "作画", "漫画", "插图", "人物原案"}:
            for a in split_multi_value(v):
                if a not in info["authors"]:
                    info["authors"].append(a)
        elif sk in {"出版社", "其他出版社"}:
            for p in split_multi_value(v):
                if p not in info["publishers"]:
                    info["publishers"].append(p)
        elif sk in {"连载杂志", "杂志"}:
            if not info["magazine"] and v:
                info["magazine"] = split_multi_value(v)[0] if split_multi_value(v) else v
        elif sk in {"发售日", "开始", "发行日期", "连载开始"}:
            if not info["year"]:
                m = YEAR_RE.search(v)
                if m:
                    info["year"] = int(m.group(1))
        elif sk.lower() in {"isbn", "isbn-10", "isbn-13"}:
            for m in ISBN_RE.findall(v):
                digits = re.sub(r"[^0-9Xx]", "", m).upper()
                if len(digits) in (10, 13):
                    info["isbns"].append(digits)
    if in_block:
        flush()
    return info


def download_file(url: str, dst: Path, min_bytes: int = 100) -> Path:
    dst.parent.mkdir(parents=True, exist_ok=True)
    if dst.exists() and dst.stat().st_size >= min_bytes:
        print(f"[cache] {dst.name} ({dst.stat().st_size / 1e6:.1f} MB)")
        return dst
    print(f"[download] {url} -> {dst}")
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    tmp = dst.with_suffix(dst.suffix + ".part")
    with urllib.request.urlopen(req, timeout=180) as resp, open(tmp, "wb") as f:
        total = 0
        while True:
            chunk = resp.read(1 << 20)
            if not chunk:
                break
            f.write(chunk)
            total += len(chunk)
    tmp.replace(dst)
    print(f"[downloaded] {dst.name} ({total / 1e6:.1f} MB)")
    return dst


def fetch_latest_bangumi_archive_zip(work_dir: Path) -> Path:
    cached = sorted(work_dir.glob("bgm-archive-*.zip"))
    if cached and cached[-1].stat().st_size > 10_000_000:
        print(f"[cache] {cached[-1]}")
        return cached[-1]
    tag = "latest"
    asset_url = ""
    # Prefer raw aux/latest.json to avoid GitHub REST API rate limits on shared cloud IPs.
    try:
        req = urllib.request.Request(
            "https://raw.githubusercontent.com/bangumi/Archive/master/aux/latest.json",
            headers={"User-Agent": USER_AGENT},
        )
        with urllib.request.urlopen(req, timeout=60) as resp:
            meta = json.loads(resp.read().decode("utf-8"))
        asset_url = str(meta.get("browser_download_url", "")).strip()
        if meta.get("name"):
            tag = str(meta["name"]).replace(".zip", "")
    except Exception as exc:
        print(f"[bangumi] aux/latest.json fallback ({exc})")
    if not asset_url:
        req = urllib.request.Request(
            "https://api.github.com/repos/bangumi/Archive/releases/latest",
            headers={"User-Agent": USER_AGENT, "Accept": "application/vnd.github+json"},
        )
        with urllib.request.urlopen(req, timeout=60) as resp:
            rel = json.loads(resp.read().decode("utf-8"))
        tag = rel.get("tag_name", "latest")
        for a in rel.get("assets", []):
            name = a.get("name", "")
            if name.endswith(".zip"):
                asset_url = a.get("browser_download_url", "")
                break
    if not asset_url:
        raise RuntimeError("No .zip asset found in bangumi/Archive latest release")
    dst = work_dir / f"bgm-archive-{tag}.zip"
    return download_file(asset_url, dst, min_bytes=10_000_000)


def fetch_wikidata_p5732_and_sitelinks(work_dir: Path) -> Dict[int, Dict[str, Any]]:
    """Query Wikidata SPARQL for Bangumi subject ID (P5732) -> zhwiki/jawiki titles + zh labels/aliases."""
    cache = work_dir / "wikidata_p5732.json"
    if cache.exists() and cache.stat().st_size > 1000:
        print(f"[cache] {cache}")
        return {int(k): v for k, v in json.loads(cache.read_text(encoding="utf-8")).items()}

    out: Dict[int, Dict[str, Any]] = {}
    # Split into two lightweight SPARQL queries (sitelinks + zh labels) to avoid WDQS timeout.
    sparql_sitelinks = """
SELECT ?bgmId ?zhTitle ?jaTitle WHERE {
  ?item wdt:P5732 ?bgmId .
  OPTIONAL { ?zhArticle schema:about ?item ; schema:isPartOf <https://zh.wikipedia.org/> ; schema:name ?zhTitle . }
  OPTIONAL { ?jaArticle schema:about ?item ; schema:isPartOf <https://ja.wikipedia.org/> ; schema:name ?jaTitle . }
}
"""
    sparql_labels = """
SELECT ?bgmId ?lbl WHERE {
  ?item wdt:P5732 ?bgmId ; rdfs:label ?lbl .
  FILTER(LANG(?lbl) IN ("zh", "zh-cn", "zh-tw", "zh-hk", "zh-hant", "zh-hans"))
}
"""
    for qname, sparql in (("sitelinks", sparql_sitelinks), ("labels", sparql_labels)):
        url = "https://query.wikidata.org/sparql?format=json&query=" + urllib.parse.quote(sparql)
        try:
            req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT, "Accept": "application/sparql-results+json"})
            with urllib.request.urlopen(req, timeout=120) as resp:
                data = json.loads(resp.read().decode("utf-8"))
            rows = data.get("results", {}).get("bindings", [])
            for b in rows:
                raw_id = b.get("bgmId", {}).get("value", "").strip()
                if not raw_id.isdigit():
                    continue
                sid = int(raw_id)
                rec = out.setdefault(sid, {"zhwiki": "", "jawiki": "", "labels": []})
                if not rec["zhwiki"] and "zhTitle" in b:
                    rec["zhwiki"] = b["zhTitle"]["value"]
                if not rec["jawiki"] and "jaTitle" in b:
                    rec["jawiki"] = b["jaTitle"]["value"]
                if "lbl" in b:
                    val = b["lbl"]["value"].strip()
                    if val and val not in rec["labels"]:
                        rec["labels"].append(val)
            print(f"[wikidata] P5732 {qname}: rows={len(rows)} total_subjects={len(out)}")
        except Exception as exc:
            print(f"[wikidata] WARN SPARQL {qname} failed (continuing with dumps): {exc}")
    if out:
        cache.write_text(json.dumps(out, ensure_ascii=False), encoding="utf-8")
    return out


def fetch_zhwiki_cgroups(work_dir: Path) -> List[List[str]]:
    """Fetch Module:CGroup/* anime/manga regional conversion groups from zhwiki."""
    cache = work_dir / "zhwiki_cgroups.json"
    if cache.exists() and cache.stat().st_size > 1000:
        print(f"[cache] {cache}")
        return json.loads(cache.read_text(encoding="utf-8"))

    groups: List[List[str]] = []
    modules = [
        "Module:CGroup/Anime", "Module:CGroup/AC", "Module:CGroup/Gundam",
        "Module:CGroup/OnePiece", "Module:CGroup/DetectiveConan", "Module:CGroup/JoJo",
        "Module:CGroup/DragonBall", "Module:CGroup/Naruto", "Module:CGroup/Doraemon",
        "Module:CGroup/SaintSeiya", "Module:CGroup/Pokemon", "Module:CGroup/Games",
    ]
    for mod in modules:
        url = "https://zh.wikipedia.org/w/index.php?title=" + urllib.parse.quote(mod) + "&action=raw"
        try:
            req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
            with urllib.request.urlopen(req, timeout=60) as resp:
                txt = resp.read().decode("utf-8", errors="ignore")
            cnt = 0
            for m in CGROUP_ITEM_RE.finditer(txt):
                rule = m.group(1)
                vals: List[str] = []
                for rm in ZH_CONV_RULE_RE.finditer(rule):
                    v = rm.group(1).strip()
                    if v and v not in vals:
                        vals.append(v)
                if len(vals) >= 2:
                    groups.append(vals)
                    cnt += 1
            print(f"[cgroup] {mod}: {cnt} regional conversion groups")
        except Exception as exc:
            print(f"[cgroup] WARN {mod}: {exc}")
    cache.write_text(json.dumps(groups, ensure_ascii=False), encoding="utf-8")
    return groups


def iter_mysql_tuples(gz_path: Path) -> Iterable[List[str]]:
    """Fast streaming parser for Wikimedia MariaDB/MySQL dumps (both single-line & multi-line VALUES)."""
    in_values = False
    with gzip.open(gz_path, "rt", encoding="utf-8", errors="replace") as f:
        for line in f:
            s = ""
            if line.startswith("INSERT INTO "):
                idx = line.find("VALUES")
                if idx >= 0:
                    in_values = True
                    s = line[idx + 6 :]
            elif in_values:
                s = line
            else:
                continue
            if not s:
                continue
            stripped_end = s.rstrip()
            if stripped_end.endswith(";"):
                in_values = False
            n = len(s)
            i = 0
            while i < n:
                if s[i] != "(":
                    i += 1
                    continue
                i += 1
                row: List[str] = []
                while i < n:
                    if s[i] == "'":
                        i += 1
                        buf: List[str] = []
                        while i < n:
                            ch = s[i]
                            if ch == "\\" and i + 1 < n:
                                nxt = s[i + 1]
                                if nxt == "n":
                                    buf.append("\n")
                                elif nxt == "r":
                                    buf.append("\r")
                                elif nxt == "t":
                                    buf.append("\t")
                                else:
                                    buf.append(nxt)
                                i += 2
                            elif ch == "'":
                                i += 1
                                break
                            else:
                                buf.append(ch)
                                i += 1
                        row.append("".join(buf))
                    else:
                        start = i
                        while i < n and s[i] not in ",)":
                            i += 1
                        row.append(s[start:i])
                    if i < n and s[i] == ",":
                        i += 1
                        continue
                    if i < n and s[i] == ")":
                        i += 1
                        break
                if row:
                    yield row


def load_zhwiki_sql_maps(work_dir: Path) -> Tuple[Dict[int, str], Dict[str, int], Dict[str, List[int]], Dict[int, List[str]]]:
    """
    Download and parse zhwiki page/langlinks/redirect SQL dumps (~170 MB total, <30s parse):
      - id_to_title:      zhwiki page_id -> main-namespace title (spaces)
      - title_to_id:      zhwiki title -> page_id
      - jawiki_to_zhids:  norm_jp_stem(ja_title) -> [zhwiki page_id]
      - target_to_redirs: target zhwiki page_id -> [redirect title]
    """
    base = "https://dumps.wikimedia.org/zhwiki/latest/"
    page_gz = download_file(base + "zhwiki-latest-page.sql.gz", work_dir / "zhwiki-latest-page.sql.gz", 10_000_000)
    ll_gz = download_file(base + "zhwiki-latest-langlinks.sql.gz", work_dir / "zhwiki-latest-langlinks.sql.gz", 10_000_000)
    rd_gz = download_file(base + "zhwiki-latest-redirect.sql.gz", work_dir / "zhwiki-latest-redirect.sql.gz", 5_000_000)

    t0 = time.time()
    id_to_title: Dict[int, str] = {}
    title_to_id: Dict[str, int] = {}
    redir_page_ids: Dict[int, str] = {}
    for row in iter_mysql_tuples(page_gz):
        if len(row) < 5:
            continue
        if row[1] != "0":  # namespace 0 only
            continue
        pid = int(row[0])
        title = row[2].replace("_", " ")
        is_redir = row[3] == "1"
        if is_redir:
            redir_page_ids[pid] = title
        else:
            id_to_title[pid] = title
            title_to_id[title] = pid
    print(f"[zhwiki] pages={len(id_to_title)} redirects={len(redir_page_ids)} ({time.time()-t0:.1f}s)")

    t1 = time.time()
    jawiki_to_zhids: Dict[str, List[int]] = collections.defaultdict(list)
    for row in iter_mysql_tuples(ll_gz):
        if len(row) < 3 or row[1] != "ja":
            continue
        pid = int(row[0])
        if pid not in id_to_title:
            continue
        ja_title = row[2].replace("_", " ")
        jk = norm_jp_stem(ja_title)
        if len(jk) >= 2:
            jawiki_to_zhids[jk].append(pid)
    print(f"[zhwiki] ja<->zh langlinks={len(jawiki_to_zhids)} ({time.time()-t1:.1f}s)")

    t2 = time.time()
    target_to_redirs: Dict[int, List[str]] = collections.defaultdict(list)
    for row in iter_mysql_tuples(rd_gz):
        if len(row) < 3 or row[1] != "0":
            continue
        src_pid = int(row[0])
        src_title = redir_page_ids.get(src_pid)
        if not src_title:
            continue
        dst_title = row[2].replace("_", " ")
        dst_pid = title_to_id.get(dst_title)
        if dst_pid is not None:
            target_to_redirs[dst_pid].append(src_title)
    print(f"[zhwiki] resolved redirect targets={len(target_to_redirs)} ({time.time()-t2:.1f}s)")
    return id_to_title, title_to_id, jawiki_to_zhids, target_to_redirs


def extract_zhwiki_noteta_and_infobox_for_pages(
    work_dir: Path, target_pids: Set[int], max_workers: int = 4
) -> Dict[int, Dict[str, Any]]:
    """
    Use zhwiki multistream index + multistream bz2 to read ONLY the bz2 blocks containing
    our matched manga pages (typically ~5k–12k pages out of 1.4M -> super fast!).
    Extracts {{NoteTA}} regional titles, {{Infobox animanga}} HK/TW/CN titles, authors, year, ISBN.
    """
    cache = work_dir / "zhwiki_manga_extracted.json"
    if cache.exists() and cache.stat().st_size > 1000:
        print(f"[cache] {cache}")
        return {int(k): v for k, v in json.loads(cache.read_text(encoding="utf-8")).items()}

    base = "https://dumps.wikimedia.org/zhwiki/latest/"
    idx_bz2 = download_file(
        base + "zhwiki-latest-pages-articles-multistream-index.txt.bz2",
        work_dir / "zhwiki-latest-pages-articles-multistream-index.txt.bz2",
        5_000_000,
    )
    xml_bz2 = download_file(
        base + "zhwiki-latest-pages-articles-multistream.xml.bz2",
        work_dir / "zhwiki-latest-pages-articles-multistream.xml.bz2",
        100_000_000,
    )

    t0 = time.time()
    offset_to_pids: Dict[int, Set[int]] = collections.defaultdict(set)
    all_offsets_sorted: List[int] = []
    seen_off: Set[int] = set()
    with bz2.open(idx_bz2, "rt", encoding="utf-8", errors="replace") as f:
        for line in f:
            c1 = line.find(":")
            if c1 < 0:
                continue
            c2 = line.find(":", c1 + 1)
            if c2 < 0:
                continue
            off = int(line[:c1])
            if off not in seen_off:
                seen_off.add(off)
                all_offsets_sorted.append(off)
            pid = int(line[c1 + 1 : c2])
            if pid in target_pids:
                offset_to_pids[off].add(pid)

    file_size = xml_bz2.stat().st_size
    all_offsets_sorted.append(file_size)
    off_end: Dict[int, int] = {}
    for i in range(len(all_offsets_sorted) - 1):
        off_end[all_offsets_sorted[i]] = all_offsets_sorted[i + 1]

    print(
        f"[zhwiki-xml] matched {sum(len(v) for v in offset_to_pids.values())} pages "
        f"in {len(offset_to_pids)} bz2 blocks (of {len(seen_off)} total) [{time.time()-t0:.1f}s]"
    )

    page_re = re.compile(r"<page>(.*?)</page>", re.DOTALL)
    id_re = re.compile(r"<id>(\d+)</id>")
    text_re = re.compile(r"<text[^>]*>(.*?)</text>", re.DOTALL)
    noteta_re = re.compile(r"\{\{\s*NoteTA\s*\|(.*?)\}\}", re.DOTALL | re.IGNORECASE)

    def process_chunk(items: List[Tuple[int, int, Set[int]]]) -> Dict[int, Dict[str, Any]]:
        local_out: Dict[int, Dict[str, Any]] = {}
        with open(xml_bz2, "rb") as fh:
            for start_off, end_off, want_pids in items:
                fh.seek(start_off)
                raw_bz = fh.read(end_off - start_off)
                try:
                    xml_str = bz2.decompress(raw_bz).decode("utf-8", errors="replace")
                except Exception:
                    continue
                for pm in page_re.finditer(xml_str):
                    block = pm.group(1)
                    im = id_re.search(block)
                    if not im:
                        continue
                    pid = int(im.group(1))
                    if pid not in want_pids:
                        continue
                    tm = text_re.search(block)
                    if not tm:
                        continue
                    wtxt = tm.group(1)
                    # Only keep pages that look related to manga/anime/books
                    head = wtxt[:6000]
                    is_acg = any(
                        kw in head
                        for kw in (
                            "Infobox animanga", "Infobox Animanga", "日本漫画", "日本漫畫",
                            "漫画", "漫畫", "连载", "連載", "出版社", "单行本", "單行本",
                            "CGroup/Anime", "CGroup/ACG", "NoteTA",
                        )
                    )
                    if not is_acg:
                        continue
                    titles: List[str] = []
                    authors: List[str] = []
                    isbns: List[str] = []
                    years: List[int] = []

                    # 1. {{NoteTA}} TITLE-ONLY rule (strictly |T=... — NEVER |1=, |2=, ... which are character/term conversions!)
                    for nm in noteta_re.finditer(wtxt[:4000]):
                        nt = nm.group(1)
                        for tm2 in NOTETA_T_PARAM_RE.finditer(nt):
                            t_val = tm2.group(1)
                            for rm in ZH_CONV_RULE_RE.finditer(t_val):
                                cand = clean_wiki_markup(rm.group(1))
                                if 2 <= len(cand) <= 40 and cand not in titles:
                                    titles.append(cand)
                    # Also bold lead-sentence '''-{zh-cn:...; zh-tw:...; zh-hk:...;}-''' in first 400 chars only!
                    for im2 in re.finditer(r"'''\s*-\{([^}]{4,220})\}-\s*'''", wtxt[:400]):
                        rule = im2.group(1)
                        if "zh-" not in rule.lower():
                            continue
                        for rm in ZH_CONV_RULE_RE.finditer(rule):
                            cand = clean_wiki_markup(rm.group(1))
                            if 2 <= len(cand) <= 40 and cand not in titles:
                                titles.append(cand)

                    # 2. {{Infobox animanga}} title / author / year
                    for km in WIKI_INFOBOX_CN_RE.finditer(head):
                        val = clean_wiki_markup(km.group(1))
                        for p in split_safe_aliases(val):
                            if 2 <= len(p) <= 44 and p not in titles:
                                titles.append(p)
                    for am in WIKI_INFOBOX_AUTHOR_RE.finditer(head):
                        val = clean_wiki_markup(am.group(1))
                        for a in split_multi_value(val):
                            if len(a) >= 2 and a not in authors:
                                authors.append(a)
                    for ym in WIKI_INFOBOX_YEAR_RE.finditer(head):
                        for y in YEAR_RE.findall(ym.group(1)):
                            yi = int(y)
                            if yi not in years:
                                years.append(yi)
                    for m_isbn in ISBN_RE.findall(head):
                        d = re.sub(r"[^0-9Xx]", "", m_isbn).upper()
                        if len(d) in (10, 13) and d not in isbns:
                            isbns.append(d)

                    local_out[pid] = {
                        "titles": titles[:24],
                        "authors": authors[:8],
                        "years": years[:6],
                        "isbns": isbns[:6],
                    }
        return local_out

    work_items = [(off, off_end[off], pids) for off, pids in offset_to_pids.items() if off in off_end]
    work_items.sort(key=lambda x: x[0])
    batch_size = max(1, (len(work_items) + max_workers * 4 - 1) // (max_workers * 4))
    batches = [work_items[i : i + batch_size] for i in range(0, len(work_items), batch_size)]

    t1 = time.time()
    extracted: Dict[int, Dict[str, Any]] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=max_workers) as pool:
        for part in pool.map(process_chunk, batches):
            extracted.update(part)
    print(f"[zhwiki-xml] extracted {len(extracted)} ACG pages in {time.time()-t1:.1f}s")
    cache.write_text(json.dumps(extracted, ensure_ascii=False), encoding="utf-8")
    return extracted


def encode_uvarint(val: int) -> bytes:
    if val < 0:
        raise ValueError(f"negative uvarint: {val}")
    out = bytearray()
    while val >= 0x80:
        out.append((val & 0x7F) | 0x80)
        val >>= 7
    out.append(val)
    return bytes(out)


def write_bgmd_v2(out_path: Path, entries: Dict[int, Tuple[List[str], List[str]]]) -> Dict[str, int]:
    """Serialize subject_id -> (extra_aliases, extra_publishers) into BGMD v2 gzip binary."""
    str_to_id: Dict[str, int] = {}
    strings: List[str] = []

    def intern(s: str) -> int:
        sid = str_to_id.get(s)
        if sid is None:
            sid = len(strings)
            str_to_id[s] = sid
            strings.append(s)
        return sid

    sorted_ids = sorted(entries.keys())
    encoded_rows: List[Tuple[int, List[int], List[int]]] = []
    total_aliases = 0
    total_pubs = 0
    for subj_id in sorted_ids:
        aliases, pubs = entries[subj_id]
        a_ids = [intern(a) for a in aliases]
        p_ids = [intern(p) for p in pubs]
        if not a_ids and not p_ids:
            continue
        encoded_rows.append((subj_id, a_ids, p_ids))
        total_aliases += len(a_ids)
        total_pubs += len(p_ids)

    buf = bytearray()
    buf.extend(b"BGMD")
    buf.extend(struct.pack("<IIII", 2, len(strings), len(encoded_rows), 0))
    for s in strings:
        raw = s.encode("utf-8")
        buf.extend(encode_uvarint(len(raw)))
        buf.extend(raw)

    prev_id = 0
    for subj_id, a_ids, p_ids in encoded_rows:
        buf.extend(encode_uvarint(subj_id - prev_id))
        prev_id = subj_id
        buf.extend(encode_uvarint(len(a_ids)))
        for aid in a_ids:
            buf.extend(encode_uvarint(aid))
        buf.extend(encode_uvarint(len(p_ids)))
        for pid in p_ids:
            buf.extend(encode_uvarint(pid))

    crc = zlib.crc32(buf) & 0xFFFFFFFF
    buf.extend(struct.pack("<I", crc))

    out_path.parent.mkdir(parents=True, exist_ok=True)
    with gzip.open(out_path, "wb", compresslevel=9) as gz:
        gz.write(buf)

    gz_size = out_path.stat().st_size
    return {
        "subjects": len(encoded_rows),
        "unique_strings": len(strings),
        "total_aliases": total_aliases,
        "total_publishers": total_pubs,
        "raw_bytes": len(buf),
        "gz_bytes": gz_size,
    }


def main() -> None:
    ap = argparse.ArgumentParser(description="Build MangaAlpha BGMD v2 cross-lingual dictionary")
    ap.add_argument("--work-dir", default="/tmp/bgm-crosslingual-work")
    ap.add_argument("--out", default="internal/bangumi/assets/bgm_crosslingual_v2.bin.gz")
    ap.add_argument("--bgm-zip", default="", help="Optional path to local Bangumi archive zip")
    ap.add_argument("--skip-wiki-xml", action="store_true", help="Skip multistream XML NoteTA/Infobox scan")
    ap.add_argument("--workers", type=int, default=4)
    args = ap.parse_args()

    work_dir = Path(args.work_dir)
    work_dir.mkdir(parents=True, exist_ok=True)
    t_start = time.time()

    # =========================================================================
    # HOP 1: Bangumi Official Archive (Type-1 Books + Type-2 Anime Backflow)
    # =========================================================================
    bgm_zip = Path(args.bgm_zip) if args.bgm_zip else fetch_latest_bangumi_archive_zip(work_dir)
    books: Dict[int, Dict[str, Any]] = {}
    animes: Dict[int, Dict[str, Any]] = {}
    book_primary_rank: Dict[str, Tuple[int, int]] = {}  # norm_key -> (best_rank_or_999999, subject_id)
    jp_to_book_ids: Dict[str, List[int]] = collections.defaultdict(list)
    cn_to_book_ids: Dict[str, List[int]] = collections.defaultdict(list)
    isbn_to_book_id: Dict[str, int] = {}
    child_tankobon_ids: Set[int] = set()

    with zipfile.ZipFile(bgm_zip, "r") as zf:
        names = zf.namelist()
        subj_file = next(n for n in names if n.endswith("subject.jsonlines"))
        rel_file = next(n for n in names if n.endswith("subject-relations.jsonlines"))

        # Pass 1a: collect child tankobon relations & book<->anime relations
        book_anime_edges: Dict[int, Set[int]] = collections.defaultdict(set)
        rel_type_counts: Dict[int, int] = collections.Counter()
        with zf.open(rel_file) as rf:
            for raw_line in rf:
                row = json.loads(raw_line)
                rt = int(row.get("relation_type", 0))
                sid = int(row.get("subject_id", 0))
                rid = int(row.get("related_subject_id", 0))
                if sid <= 0 or rid <= 0:
                    continue
                if rt == 1003:  # 系列 -> 单行本 (child tankobon)
                    child_tankobon_ids.add(rid)
                # Record adaptation edges (relation_type 1=改编, 1002=书籍, 1005/etc. filtered by type=1 vs type=2 below)
                if rt in (1, 1002, 1004, 1005, 1006, 1007):
                    book_anime_edges[sid].add(rid)
                    book_anime_edges[rid].add(sid)
                    rel_type_counts[rt] += 1
        print(f"[hop1] child_tankobons={len(child_tankobon_ids)} rel_counts={dict(rel_type_counts)}")

        # Pass 1b: scan subject.jsonlines
        with zf.open(subj_file) as sf:
            for raw_line in sf:
                row = json.loads(raw_line)
                stype = int(row.get("type", 0))
                sid = int(row.get("id", 0))
                if sid <= 0 or stype not in (1, 2):
                    continue
                name = (row.get("name") or "").strip()
                name_cn = (row.get("name_cn") or "").strip()
                infobox = row.get("infobox") or ""
                is_series = bool(row.get("series", False))
                rank = int(row.get("rank") or 0)
                platform = int(row.get("platform") or 0)

                if stype == 1:
                    if not is_series and sid in child_tankobon_ids:
                        continue
                    info = parse_bgm_infobox(infobox)
                    own_keys: Set[str] = set()
                    for t in (name, name_cn):
                        k = norm_key(t)
                        if k:
                            own_keys.add(k)
                    for alt, _ in info["aliases"]:
                        k = norm_key(alt)
                        if k:
                            own_keys.add(k)
                    existing_primary_pub = info["publishers"][0] if info["publishers"] else ""
                    books[sid] = {
                        "id": sid,
                        "name": name,
                        "name_cn": name_cn,
                        "platform": platform,
                        "is_series": is_series,
                        "rank": rank,
                        "cn_titles": info["cn_titles"],
                        "aliases": info["aliases"],
                        "authors": info["authors"],
                        "publishers": info["publishers"],
                        "primary_pub": existing_primary_pub,
                        "year": info["year"],
                        "isbns": info["isbns"],
                        "own_keys": own_keys,
                    }
                    r_ord = rank if rank > 0 else 999999
                    for t in (name, name_cn):
                        k = norm_key(t)
                        if len(k) >= 2:
                            prev = book_primary_rank.get(k)
                            if prev is None or r_ord < prev[0]:
                                book_primary_rank[k] = (r_ord, sid)
                    jk = norm_jp_stem(name)
                    if len(jk) >= 2:
                        jp_to_book_ids[jk].append(sid)
                    ck = norm_key(name_cn)
                    if len(ck) >= 2:
                        cn_to_book_ids[ck].append(sid)
                    for isbn in info["isbns"]:
                        isbn_to_book_id.setdefault(isbn, sid)
                elif stype == 2:
                    info = parse_bgm_infobox(infobox)
                    animes[sid] = {
                        "id": sid,
                        "name": name,
                        "name_cn": name_cn,
                        "cn_titles": info["cn_titles"],
                        "aliases": info["aliases"],
                    }

    print(f"[hop1] loaded books={len(books)} animes={len(animes)} ({time.time()-t_start:.1f}s)")

    # Helper to apply 4-stage anti-pollution filter for a book subject
    result_aliases: Dict[int, List[str]] = collections.defaultdict(list)
    result_alias_keys: Dict[int, Set[str]] = collections.defaultdict(set)
    result_pubs: Dict[int, List[str]] = collections.defaultdict(list)
    source_stats = collections.Counter()

    # Precompute per-book forbidden author/publisher keys
    book_forbidden: Dict[int, Set[str]] = {}
    for sid, b in books.items():
        forb: Set[str] = set()
        for a in b["authors"]:
            k = norm_key(a)
            if len(k) >= 2:
                forb.add(k)
        for p in b["publishers"]:
            k = norm_key(p)
            if len(k) >= 2:
                forb.add(k)
            k2 = norm_key(re.sub(r"出版社?$", "", to_simplified(p)))
            if len(k2) >= 2:
                forb.add(k2)
        book_forbidden[sid] = forb

    def try_add_alias(sid: int, raw_alias: str, src_tag: str) -> bool:
        b = books.get(sid)
        if b is None:
            return False
        cleaned = WIKI_DISAMBIG_RE.sub("", (raw_alias or "").strip()).strip(" \t\r\n「」『』《》【】\"'")
        if not cleaned or len(cleaned) > 48:
            return False
        k = norm_key(cleaned)
        if len(k) < 2:
            return False
        # Stage 1: never collide with own author/publisher
        if k in book_forbidden[sid]:
            return False
        # Stage 2: drop pure year/vol/edition noise and always-forbidden wiki lists/series suffixes
        simp_c = to_simplified(cleaned)
        if PURE_YEAR_OR_VOL_RE.match(simp_c) or ALWAYS_FORBIDDEN_ALIAS_RE.search(simp_c):
            return False
        # Stage 3: drop anime/derivative suffixes unless the book itself carries the same category
        if ANIME_OR_DERIV_SUFFIX_RE.search(simp_c) and not ANIME_OR_DERIV_SUFFIX_RE.search(to_simplified(b["name"] + " " + b["name_cn"])):
            return False
        # Prevent short sequel prefixes / exclamation fragments (e.g. "元氣！", "每度！") from hijacking parent work
        if (cleaned.endswith("!") or cleaned.endswith("！")) and len(k) <= 3 and not (b["name"].endswith(("!", "！")) or b["name_cn"].endswith(("!", "！"))):
            return False
        # Skip if already identical to primary title or already recorded
        if k in b["own_keys"] or k in result_alias_keys[sid]:
            return False
        # Stage 4: NEVER hijack ANY other distinct book's exact primary title (prevents fake 2A homonym ties like
        # "#74201 一拳超人 原作版" hijacking "#55911 一拳超人" or "#108564 拳愿阿修罗" hijacking "#272351 拳愿奥米迦").
        other = book_primary_rank.get(k)
        if other is not None and other[1] != sid:
            return False
        result_alias_keys[sid].add(k)
        result_aliases[sid].append(cleaned)
        source_stats[src_tag] += 1
        return True

    # Hop 1A: Extra publishers (其他出版社 + multi-publisher) & multi-CN titles from latest Bangumi dump
    for sid, b in books.items():
        # Include ALL publishers (excluding the first if it was already stored, or include all beyond index 0,
        # plus if primary_pub had multiple values split them cleanly).
        if len(b["publishers"]) > 1:
            for p in b["publishers"][1:]:
                p = p.strip()
                if p and len(p) <= 32 and p not in result_pubs[sid]:
                    result_pubs[sid].append(p)
                    source_stats["hop1_extra_pub"] += 1
        # Multi-CN titles (dropped by old wiki.go when 中文名 already filled!)
        for cn in b["cn_titles"][1:]:
            try_add_alias(sid, cn, "hop1_multi_cn")

    # Hop 1B: Safe Type-2 Anime -> Type-1 Book HK/TW/CN alias backflow
    for sid, b in books.items():
        if b["platform"] not in (1001, 0):  # Comics / unclassified books primarily
            continue
        b_jp = norm_jp_stem(b["name"])
        if len(b_jp) < 2:
            continue
        for rid in book_anime_edges.get(sid, ()):
            an = animes.get(rid)
            if an is None:
                continue
            a_jp = norm_jp_stem(an["name"])
            if not a_jp:
                continue
            # Strict JP stem match: exact match OR anime JP starts with book JP (only harmless TV/season suffix stripped)
            if a_jp != b_jp:
                continue
            if an["name_cn"]:
                try_add_alias(sid, an["name_cn"], "hop1_anime_cn")
            for cn in an["cn_titles"]:
                try_add_alias(sid, cn, "hop1_anime_cn")
            for alt, _ in an["aliases"]:
                try_add_alias(sid, alt, "hop1_anime_alias")

    print(f"[hop1-done] stats={dict(source_stats)}")

    # =========================================================================
    # HOP 2 & 3: Wikidata P5732 + zhwiki SQL (jawiki langlinks + redirects)
    #            + Module:CGroup/{Anime,ACG,Comics} + targeted zhwiki XML NoteTA
    # =========================================================================
    wd_map = fetch_wikidata_p5732_and_sitelinks(work_dir)
    cgroups = fetch_zhwiki_cgroups(work_dir)
    id_to_title, title_to_id, jawiki_to_zhids, target_to_redirs = load_zhwiki_sql_maps(work_dir)

    # Align Bangumi Book subject_id -> zhwiki page_ids
    book_to_zhpids: Dict[int, Set[int]] = collections.defaultdict(set)
    zhpid_to_books: Dict[int, Set[int]] = collections.defaultdict(set)

    # 2a. Direct Wikidata P5732 alignment
    for sid, rec in wd_map.items():
        if sid not in books:
            continue
        for lbl in rec.get("labels", []):
            try_add_alias(sid, lbl, "hop2_wikidata_label")
        zt = rec.get("zhwiki", "")
        if zt and zt in title_to_id:
            pid = title_to_id[zt]
            book_to_zhpids[sid].add(pid)
            zhpid_to_books[pid].add(sid)
            try_add_alias(sid, zt, "hop2_wikidata_zhwiki")

    # 2b. jawiki <-> zhwiki langlinks alignment on exact normalized JP title
    for jk, sids in jp_to_book_ids.items():
        zh_pids = jawiki_to_zhids.get(jk)
        if not zh_pids:
            continue
        # Only bridge when unique comic series matches this JP stem (or pick highest-rank comic series)
        comic_sids = [s for s in sids if books[s]["platform"] in (1001, 0) and books[s]["is_series"]]
        if len(comic_sids) == 1:
            target_sid = comic_sids[0]
        elif len(comic_sids) > 1:
            # Prefer highest-ranked comic series; XML pass below will also validate author/year if multiple
            comic_sids.sort(key=lambda s: books[s]["rank"] if books[s]["rank"] > 0 else 999999)
            target_sid = comic_sids[0]
        elif len(sids) == 1:
            target_sid = sids[0]
        else:
            continue
        for pid in zh_pids[:2]:
            book_to_zhpids[target_sid].add(pid)
            zhpid_to_books[pid].add(target_sid)
            zt = id_to_title.get(pid, "")
            if zt:
                try_add_alias(target_sid, zt, "hop2_jawiki_zhwiki_title")

    print(f"[hop2] aligned books={len(book_to_zhpids)} zhwiki_pages={len(zhpid_to_books)}")

    # 3a. Redirect titles pointing to aligned zhwiki pages (strictly filtered against
    # character-name, concept, and sequel-arc redirects!)
    redir_arc_tail_re = re.compile(r"(?:篇|之章|之卷|团|團|系列|列表|人物|角色)$")
    for sid, pids in book_to_zhpids.items():
        b = books.get(sid)
        if b is None:
            continue
        ref_titles = [b["name"], b["name_cn"]] + [id_to_title.get(p, "") for p in pids]
        ref_keys = [norm_key(t) for t in ref_titles if norm_key(t)]
        ref_chars = set("".join(ref_keys))
        ref_has_dot = any(("·" in t or "・" in t) for t in ref_titles)
        for pid in pids:
            for rtitle in target_to_redirs.get(pid, ()):
                if ":" in rtitle or "/" in rtitle:
                    continue
                rclean = WIKI_DISAMBIG_RE.sub("", rtitle).strip()
                rk = norm_key(rclean)
                if len(rk) < 3:
                    continue
                if (not ref_has_dot) and ("·" in rclean or "・" in rclean):
                    continue
                if redir_arc_tail_re.search(rclean) and not any(redir_arc_tail_re.search(t) for t in ref_titles):
                    continue
                is_ascii_romaji = all(ord(c) < 128 for c in rclean) and len(rk) >= 5
                if not is_ascii_romaji:
                    # Require meaningful character overlap with the work's own titles or zhwiki title
                    # so character/concept/in-universe redirects (e.g. character names) never leak.
                    overlap = sum(1 for ch in rk if ch in ref_chars)
                    if overlap < 2 or (overlap / float(len(rk))) < 0.35:
                        continue
                try_add_alias(sid, rtitle, "hop3_zhwiki_redirect")

    # 3b. Targeted multistream XML scan of ONLY the aligned zhwiki pages (NoteTA + Infobox animanga)
    if not args.skip_wiki_xml and zhpid_to_books:
        xml_data = extract_zhwiki_noteta_and_infobox_for_pages(work_dir, set(zhpid_to_books.keys()), max_workers=args.workers)
        for pid, info in xml_data.items():
            # Also allow ISBN-based direct matching from zhwiki Infobox!
            matched_sids = set(zhpid_to_books.get(pid, ()))
            for isbn in info.get("isbns", []):
                if isbn in isbn_to_book_id:
                    matched_sids.add(isbn_to_book_id[isbn])
            for sid in matched_sids:
                b = books.get(sid)
                if b is None:
                    continue
                # If multiple books shared a zhwiki page, verify author or year when available
                if len(matched_sids) > 1 and info.get("authors") and b["authors"]:
                    b_auth_keys = {norm_key(a) for a in b["authors"] if len(norm_key(a)) >= 2}
                    w_auth_keys = {norm_key(a) for a in info["authors"] if len(norm_key(a)) >= 2}
                    if b_auth_keys and w_auth_keys and not (b_auth_keys & w_auth_keys):
                        continue
                for t in info.get("titles", []):
                    try_add_alias(sid, t, "hop3_zhwiki_noteta_infobox")

    # 3c. Module:CGroup/{Anime,ACG,Comics} regional conversion groups
    # Match when a conversion variant uniquely identifies a >=3-char CJK Bangumi book
    for grp in cgroups:
        matched_sids: Set[int] = set()
        for v in grp:
            vk = norm_key(v)
            if len(vk) < 3:
                continue
            cand_sids = cn_to_book_ids.get(vk)
            if cand_sids and len(cand_sids) == 1:
                matched_sids.add(cand_sids[0])
            elif cand_sids:
                comics = [s for s in cand_sids if books[s]["platform"] in (1001, 0) and books[s]["is_series"]]
                if len(comics) == 1:
                    matched_sids.add(comics[0])
        if len(matched_sids) == 1:
            sid = next(iter(matched_sids))
            for v in grp:
                try_add_alias(sid, v, "hop3_zhwiki_cgroup")

    # Cap per-subject aliases to top 16 clean distinct entries to keep binary compact (~1 MB)
    final_entries: Dict[int, Tuple[List[str], List[str]]] = {}
    all_sids = set(result_aliases.keys()) | set(result_pubs.keys())
    for sid in all_sids:
        als = result_aliases.get(sid, [])[:16]
        pbs = result_pubs.get(sid, [])[:12]
        if als or pbs:
            final_entries[sid] = (als, pbs)

    out_path = Path(args.out)
    stats = write_bgmd_v2(out_path, final_entries)
    print(f"[BGMD-v2 DONE] {out_path} ({time.time()-t_start:.1f}s)")
    print(f"  summary: {json.dumps(stats, ensure_ascii=False)}")
    print(f"  sources: {json.dumps(dict(source_stats), ensure_ascii=False)}")


if __name__ == "__main__":
    main()
