"""Unified PID liveness tracking and fail-closed JNI/symbol logcat crash auditor."""

from __future__ import annotations

from pathlib import Path
import re
import time

from .adb import AdbClient

CIRCUIT_BREAKER_MESSAGES: tuple[str, ...] = (
    "DISABLED_INSUFFICIENT_RAM",
    "当前设备内存低于 4GB，不支持智能气泡放大",
    "设备可用内存不足，已自动关闭气泡放大",
    "内存紧张，已自动关闭气泡放大以保障阅读流畅",
    "当前设备暂不支持原生气泡检测，已自动关闭气泡放大",
    "气泡检测暂时不可用，已自动关闭气泡放大",
)

_THREADTIME_LINE_RE = re.compile(
    r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+[VDIWEFA]\s+([^:\r\n]+?)\s*:\s*(.*)$"
)
_TOMBSTONE_PID_RE = re.compile(r"\bpid\s*:\s*(\d+)\s*,\s*tid\s*:\s*\d+", re.IGNORECASE)
_EXPLICIT_PID_RE = re.compile(r"\b(?:PID|pid)\s*:\s*(\d+)\b")
_LIBC_INLINE_PID_RE = re.compile(r",\s*pid\s+(\d+)\b", re.IGNORECASE)
_HTTP_403_LOG_RE = re.compile(
    r"(?:\bHTTP(?:/[0-9.]+)?[\s:_-]*403(?!\d)"
    r"|(?<!\d)403\s+Forbidden\b"
    r"|\b(?:status|statusCode|code)\s*[:=]\s*403(?!\d)"
    r"|EinkHttpException[^\r\n]*(?<!\d)403(?!\d))",
    re.IGNORECASE,
)
_GUARD_ERROR_LOG_RE = re.compile(
    r"(?:\bGUARD_COOKIE\b|EinkHttpException[^\r\n]*(?<!\d)404(?!\d))",
    re.IGNORECASE,
)
_LOCAL_EINK_LOG_MARKERS: tuple[str, ...] = (
    "127.0.0.1",
    "fk115_mobile_guard",
    "einkbookshelf",
    "originwebrequests",
    "readerservice",
    "guard_cookie",
    "einkhttpexception",
)


def observe_app_pids(
    adb: AdbClient,
    package: str,
    tracked_pids: set[int],
    last_live_pids: set[int],
    step_label: str,
    *,
    allow_restart: bool = False,
    wait_timeout_sec: float = 0.0,
) -> set[int]:
    """Sample live PIDs for `package`, merge into `tracked_pids`, and fail-closed on death/unexpected restart."""
    deadline = time.monotonic() + max(0.0, wait_timeout_sec)
    current_pids: set[int] = set()
    while True:
        raw_pids = adb.find_pids(package) or []
        current_pids = {int(p) for p in raw_pids if int(p) > 0}
        if current_pids or time.monotonic() >= deadline:
            break
        time.sleep(0.25)

    if not current_pids:
        raise RuntimeError(
            f"[{step_label}] App process '{package}' is not running "
            f"(previous live pids={sorted(last_live_pids)}, tracked={sorted(tracked_pids)})"
        )

    if last_live_pids and not allow_restart and current_pids.isdisjoint(last_live_pids):
        tracked_pids.update(current_pids)
        raise RuntimeError(
            f"[{step_label}] App process '{package}' unexpectedly restarted or died "
            f"(previous live pids={sorted(last_live_pids)}, current pids={sorted(current_pids)})"
        )

    tracked_pids.update(current_pids)
    last_live_pids.clear()
    last_live_pids.update(current_pids)
    return set(current_pids)


def _is_uiautomator_cli_teardown_fatal(lines: list[str], idx: int, package: str) -> bool:
    """Return True only for AOSP `uiautomator dump` CLI teardown races outside the app under test."""
    line = lines[idx]
    if "FATAL EXCEPTION: UiAutomation" not in line:
        return False
    m_pid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", line)
    pid = m_pid.group(1) if m_pid else None
    window = []
    for follow in lines[idx + 1 : idx + 40]:
        if pid is not None:
            m_fpid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", follow)
            if m_fpid and m_fpid.group(1) != pid:
                continue
        window.append(follow)
        if len(window) >= 16:
            break
    joined = "\n".join(window)
    if package in joined or "io.github.xjogger" in joined:
        return False
    for follow in window:
        m_proc = re.search(r"Process:\s*([^,\r\n]*)", follow)
        if m_proc:
            proc_name = m_proc.group(1).strip()
            return proc_name in ("", "null", "(null)", "com.android.commands.uiautomator")
    # Android 14+ bare CLI app_process (`uiautomator dump`) omits `Process:` and logs only
    # `AndroidRuntime: PID: <pid>` while shutting down its VM during an incoming accessibility callback.
    has_bare_pid = any(re.search(r"AndroidRuntime:\s*PID:\s*\d+\s*$", follow) for follow in window)
    has_a11y_marker = any(
        tok in joined
        for tok in (
            "android.app.UiAutomation",
            "com.android.commands.uiautomator",
            "android.accessibilityservice.",
            "android.view.accessibility.Accessibility",
        )
    )
    if has_bare_pid and has_a11y_marker:
        return True
    if pid is not None:
        prev_same_pid = []
        for prev in lines[max(0, idx - 25) : idx]:
            m_ppid = re.match(r"^\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}\.\d+\s+(\d+)\s+\d+\s+", prev)
            if m_ppid and m_ppid.group(1) == pid:
                prev_same_pid.append(prev)
        prev_joined = "\n".join(prev_same_pid)
        if "AccessibilityNodeInfoDumper" in prev_joined or "AndroidRuntime: Shutting down VM" in prev_joined:
            return has_bare_pid or has_a11y_marker or not window
    return "android.app.UiAutomation" in joined or "com.android.commands.uiautomator" in joined or not window


def _parse_threadtime_line(line: str) -> tuple[int | None, str, str]:
    m = _THREADTIME_LINE_RE.match(line)
    if not m:
        return None, "", line
    return int(m.group(1)), m.group(2).strip(), m.group(3)


def _is_dumper_tag(tag: str) -> bool:
    lower = tag.strip().lower()
    return lower == "debug" or lower.startswith("tombstone") or lower.startswith("crash_dump")


def _extract_explicit_pid(text: str) -> int | None:
    for pat in (_TOMBSTONE_PID_RE, _EXPLICIT_PID_RE, _LIBC_INLINE_PID_RE):
        m = pat.search(text)
        if m:
            return int(m.group(1))
    return None


def _app_symbol_keywords(package: str) -> tuple[str, ...]:
    kws = [
        "io.github.xjogger",
        "fakekomga115",
        "libmangaresample",
        "libgojni",
    ]
    if package and package.lower() not in kws:
        kws.insert(0, package.lower())
    return tuple(kws)


def _classify_external_crash(
    lines: list[str],
    idx: int,
    app_pid_set: set[int],
    app_keywords: tuple[str, ...],
) -> tuple[bool, int | None]:
    """Return (True, crash_pid) ONLY when Fail-Closed dual checks prove an unrelated external process crashed."""
    if not app_pid_set:
        return False, None

    header_pid, tag, msg = _parse_threadtime_line(lines[idx])
    dumper = _is_dumper_tag(tag)

    # If the emitting process itself is one of the tracked app PIDs, always fail.
    if header_pid is not None and header_pid in app_pid_set:
        return False, header_pid

    crash_pid: int | None = None
    extra_pids: set[int] = set()
    tombstone_header_lines: list[str] = []

    if dumper:
        # Tombstone dumper (DEBUG / crash_dump / tombstoned): header_pid is the dumper,
        # never the crashed process. Must locate explicit `pid: <N>` inside the current tombstone.
        preferred_pid: int | None = None
        fallback_pid: int | None = _extract_explicit_pid(msg)
        m_tomb = _TOMBSTONE_PID_RE.search(msg)
        if m_tomb:
            preferred_pid = int(m_tomb.group(1))
        if fallback_pid is not None:
            extra_pids.add(fallback_pid)

        # Scan backward within the same tombstone (up to 35 lines, stop at `*** *** ***` inclusive).
        back_start = max(0, idx - 35)
        for j in range(idx - 1, back_start - 1, -1):
            lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
            if header_pid is not None:
                if lp is not None and lp != header_pid:
                    continue
            elif lp is not None:
                continue
            tombstone_header_lines.append(lines[j])
            mt = _TOMBSTONE_PID_RE.search(lmsg)
            if mt:
                p = int(mt.group(1))
                extra_pids.add(p)
                if preferred_pid is None:
                    preferred_pid = p
            else:
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    extra_pids.add(found)
                    if fallback_pid is None:
                        fallback_pid = found
            if "*** *** ***" in lmsg:
                break

        if preferred_pid is None and fallback_pid is None:
            # Fallback: scan forward up to 15 lines in the same tombstone in case of truncated head.
            fwd_end = min(len(lines), idx + 16)
            for j in range(idx + 1, fwd_end):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
                    continue
                if "*** *** ***" in lmsg:
                    break
                mt = _TOMBSTONE_PID_RE.search(lmsg)
                if mt:
                    p = int(mt.group(1))
                    extra_pids.add(p)
                    preferred_pid = p
                    break
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    extra_pids.add(found)
                    fallback_pid = found
                    break

        crash_pid = preferred_pid if preferred_pid is not None else fallback_pid
    else:
        explicit_pid = _extract_explicit_pid(msg)
        if explicit_pid is None:
            # Check immediate follow-up lines (e.g. `AndroidRuntime: Process: ..., PID: 1234` or `PID: 1234`).
            for j in range(idx + 1, min(len(lines), idx + 6)):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
                    continue
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    explicit_pid = found
                    break
        if explicit_pid is None:
            # Check closely preceding lines (e.g. `UnsatisfiedLinkError` logged after `PID: 1234`).
            for j in range(idx - 1, max(-1, idx - 6), -1):
                lp, _ltag, lmsg = _parse_threadtime_line(lines[j])
                if header_pid is not None:
                    if lp is not None and lp != header_pid:
                        continue
                elif lp is not None:
                    continue
                found = _extract_explicit_pid(lmsg)
                if found is not None:
                    explicit_pid = found
                    break
        if header_pid is not None:
            extra_pids.add(header_pid)
        if explicit_pid is not None:
            extra_pids.add(explicit_pid)
        crash_pid = explicit_pid if explicit_pid is not None else header_pid

    if crash_pid is None:
        return False, None
    if crash_pid in app_pid_set or (extra_pids & app_pid_set):
        return False, crash_pid

    # Build context window `lines[max(0, idx - 5) : min(len(lines), idx + 30)]` scoped to
    # crash-associated lines (same header_pid, same crash_pid, non-threadtime lines, tombstone
    # dumper lines, or explicit `pid <crash_pid>` references) plus tombstone header lines.
    win_start = max(0, idx - 5)
    win_end = min(len(lines), idx + 30)
    crash_pid_ref_re = re.compile(rf"\bpid(?:\s*[:=]\s*|\s+){crash_pid}\b", re.IGNORECASE)
    window_lines: list[str] = list(tombstone_header_lines)
    for j in range(win_start, win_end):
        raw = lines[j]
        if j == idx:
            window_lines.append(raw)
            continue
        lp, ltag, lmsg = _parse_threadtime_line(raw)
        if (
            lp is None
            or (header_pid is not None and lp == header_pid)
            or lp == crash_pid
            or _is_dumper_tag(ltag)
            or crash_pid_ref_re.search(lmsg) is not None
        ):
            window_lines.append(raw)

    window_lower = "\n".join(window_lines).lower()
    if any(kw in window_lower for kw in app_keywords):
        return False, crash_pid

    return True, crash_pid


def analyze_logcat(
    logcat_text: str,
    package: str,
    tail_path: Path,
    app_pids: set[int] | list[int] | None = None,
    *,
    check_oom: bool = False,
    circuit_breaker_messages: tuple[str, ...] = (),
) -> dict:
    lines = logcat_text.splitlines()
    tail_lines = lines[-4000:] if len(lines) > 4000 else lines
    tail_path.write_text("\n".join(tail_lines) + ("\n" if tail_lines else ""), encoding="utf-8")

    anr_re = re.compile(r"ANR in\s+" + re.escape(package) + r"(?:\b|\s|$)")
    checks: dict[str, list[str]] = {
        "fatalExceptions": [],
        "unsatisfiedLinkErrors": [],
        "fatalSignalCount": [],
        "sigsegvCount": [],
        "backtraceCount": [],
        "anrCount": [],
    }
    if check_oom:
        checks["oomCount"] = []
    if circuit_breaker_messages:
        checks["circuitBreakerCount"] = []

    ignored_uiautomation = 0
    ignored_external_fatals = 0
    app_pid_set = {int(p) for p in app_pids if int(p) > 0} if app_pids is not None else None
    app_keywords = _app_symbol_keywords(package)
    last_ignored_by_key: dict[tuple[int | None, str], int] = {}

    for idx, ln in enumerate(lines):
        if anr_re.search(ln):
            checks["anrCount"].append(ln)
        if circuit_breaker_messages and any(marker in ln for marker in circuit_breaker_messages):
            checks["circuitBreakerCount"].append(ln)

        matched_categories = []
        if "FATAL EXCEPTION" in ln:
            matched_categories.append("fatalExceptions")
        if "UnsatisfiedLinkError" in ln:
            matched_categories.append("unsatisfiedLinkErrors")
        if "Fatal signal" in ln:
            matched_categories.append("fatalSignalCount")
        if "SIGSEGV" in ln:
            matched_categories.append("sigsegvCount")
        if "backtrace:" in ln:
            matched_categories.append("backtraceCount")
        if check_oom and "OutOfMemoryError" in ln:
            matched_categories.append("oomCount")

        if not matched_categories:
            continue

        if app_pid_set is None:
            # Backward-compatible mode for legacy callers without app_pids.
            for cat in matched_categories:
                if cat == "fatalExceptions" and _is_uiautomator_cli_teardown_fatal(lines, idx, package):
                    ignored_uiautomation += 1
                    ignored_external_fatals += 1
                else:
                    checks[cat].append(ln)
            continue

        is_external, crash_pid = _classify_external_crash(lines, idx, app_pid_set, app_keywords)
        if not is_external:
            for cat in matched_categories:
                checks[cat].append(ln)
            continue

        is_java = (
            "fatalExceptions" in matched_categories
            or "unsatisfiedLinkErrors" in matched_categories
            or "oomCount" in matched_categories
        )
        event_kind = "java" if is_java else "native"
        event_key = (crash_pid, event_kind)
        prev_idx = last_ignored_by_key.get(event_key)
        if prev_idx is None or idx - prev_idx > 60:
            ignored_external_fatals += 1
            if "fatalExceptions" in matched_categories and (
                "FATAL EXCEPTION: UiAutomation" in ln or _is_uiautomator_cli_teardown_fatal(lines, idx, package)
            ):
                ignored_uiautomation += 1
        last_ignored_by_key[event_key] = idx

    failures = {k: v[:10] for k, v in checks.items() if v}
    if failures:
        excerpt = "\n".join(f"  {k} ({len(checks[k])}):\n    " + "\n    ".join(v) for k, v in failures.items())
        header = (
            "Crash / OOM / degradation indicators detected in logcat:"
            if (check_oom or circuit_breaker_messages)
            else "Crash/ANR indicators detected in logcat:"
        )
        raise RuntimeError(f"{header}\n{excerpt}")

    stats = {
        "totalLines": len(lines),
        "fatalExceptions": 0,
        "ignoredUiAutomationFatals": ignored_uiautomation,
        "ignoredExternalProcessFatals": ignored_external_fatals,
        "unsatisfiedLinkErrors": 0,
        "fatalSignalCount": 0,
        "sigsegvCount": 0,
        "backtraceCount": 0,
        "anrCount": 0,
        "tailFile": str(tail_path),
    }
    if check_oom:
        stats["oomCount"] = 0
    if circuit_breaker_messages:
        stats["circuitBreakerCount"] = 0
    return stats


def extract_logcat_delta(before_text: str, after_text: str) -> str:
    """Return only newly emitted logcat lines between `before_text` and `after_text`."""
    before_lines = (before_text or "").splitlines()
    after_lines = (after_text or "").splitlines()
    if not after_lines:
        return ""
    if not before_lines:
        return "\n".join(after_lines)
    if len(after_lines) >= len(before_lines) and after_lines[: len(before_lines)] == before_lines:
        return "\n".join(after_lines[len(before_lines) :])

    # Ring-buffer trim / rotation overlap: search from the end for the longest trailing anchor block.
    max_anchor = min(20, len(before_lines), len(after_lines))
    for anchor_len in (max_anchor, min(8, max_anchor), min(3, max_anchor), 1):
        if anchor_len <= 0:
            continue
        anchor = before_lines[-anchor_len:]
        if anchor_len == 1 and not anchor[0].strip():
            continue
        for start in range(len(after_lines) - anchor_len, -1, -1):
            if after_lines[start : start + anchor_len] == anchor:
                return "\n".join(after_lines[start + anchor_len :])

    # Complete ring-buffer rotation: fail closed and audit all retained lines.
    return "\n".join(after_lines)


def _is_app_attributed_log_line(
    line: str,
    header_pid: int | None,
    app_pid_set: set[int] | None,
    app_keywords: tuple[str, ...],
) -> bool:
    if app_pid_set is None or not app_pid_set:
        return True
    if header_pid is None or header_pid in app_pid_set:
        return True
    lower = line.lower()
    if any(kw in lower for kw in app_keywords):
        return True
    return any(marker in lower for marker in _LOCAL_EINK_LOG_MARKERS)


def audit_stage_logcat_no_403(
    logcat_text: str,
    package: str,
    app_pids: set[int] | list[int] | None = None,
    *,
    stage_label: str = "standard:local_eink_roundtrip",
) -> dict:
    """Fail-closed stage logcat audit: zero FATAL/uncaught crashes, zero HTTP 403, zero guard failures."""
    lines = (logcat_text or "").splitlines()
    anr_re = re.compile(r"ANR in\s+" + re.escape(package) + r"(?:\b|\s|$)")
    uncaught_re = re.compile(r"(?:UncaughtException|uncaught\s+exception)", re.IGNORECASE)
    checks: dict[str, list[str]] = {
        "fatalExceptions": [],
        "uncaughtExceptions": [],
        "unsatisfiedLinkErrors": [],
        "fatalSignalCount": [],
        "sigsegvCount": [],
        "backtraceCount": [],
        "anrCount": [],
        "http403Count": [],
        "guardErrorCount": [],
    }
    app_pid_set = {int(p) for p in app_pids if int(p) > 0} if app_pids is not None else None
    app_keywords = _app_symbol_keywords(package)
    ignored_external_fatals = 0
    ignored_external_403 = 0

    for idx, ln in enumerate(lines):
        if anr_re.search(ln):
            checks["anrCount"].append(ln)

        crash_cats = []
        if "FATAL EXCEPTION" in ln:
            crash_cats.append("fatalExceptions")
        if uncaught_re.search(ln):
            crash_cats.append("uncaughtExceptions")
        if "UnsatisfiedLinkError" in ln:
            crash_cats.append("unsatisfiedLinkErrors")
        if "Fatal signal" in ln:
            crash_cats.append("fatalSignalCount")
        if "SIGSEGV" in ln:
            crash_cats.append("sigsegvCount")
        if "backtrace:" in ln:
            crash_cats.append("backtraceCount")

        if crash_cats:
            if app_pid_set is None:
                for cat in crash_cats:
                    if cat == "fatalExceptions" and _is_uiautomator_cli_teardown_fatal(lines, idx, package):
                        ignored_external_fatals += 1
                    else:
                        checks[cat].append(ln)
            else:
                is_external, _crash_pid = _classify_external_crash(lines, idx, app_pid_set, app_keywords)
                if is_external:
                    ignored_external_fatals += 1
                else:
                    for cat in crash_cats:
                        checks[cat].append(ln)

        has_403 = _HTTP_403_LOG_RE.search(ln) is not None
        has_guard = _GUARD_ERROR_LOG_RE.search(ln) is not None
        if has_403 or has_guard:
            header_pid, _tag, _msg = _parse_threadtime_line(ln)
            if _is_app_attributed_log_line(ln, header_pid, app_pid_set, app_keywords):
                if has_403:
                    checks["http403Count"].append(ln)
                if has_guard:
                    checks["guardErrorCount"].append(ln)
            else:
                ignored_external_403 += 1

    failures = {k: v[:10] for k, v in checks.items() if v}
    if failures:
        excerpt = "\n".join(
            f"  {k} ({len(checks[k])}):\n    " + "\n    ".join(v) for k, v in failures.items()
        )
        raise RuntimeError(f"[{stage_label}] Stage logcat audit detected errors:\n{excerpt}")

    return {
        "stageLines": len(lines),
        "fatalExceptions": 0,
        "uncaughtExceptions": 0,
        "http403Count": 0,
        "guardErrorCount": 0,
        "ignoredExternalHttp403": ignored_external_403,
        "ignoredExternalProcessFatals": ignored_external_fatals,
    }
