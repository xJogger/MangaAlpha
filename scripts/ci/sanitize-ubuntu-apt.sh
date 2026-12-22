#!/usr/bin/env bash
# INVARIANT(§6.13)
# Sanitize third-party APT sources on Ubuntu CI runners to prevent unrelated
# upstream outages (e.g. packages.microsoft.com 403) from failing apt-get or
# `playwright install --with-deps`.
#
# Usage (direct execution):
#   sudo bash scripts/ci/sanitize-ubuntu-apt.sh [--sources-dir <dir>] [--mirror-root <dir>] [--dry-run] [--run-update]
#
# Usage (sourced for retry helper):
#   source scripts/ci/sanitize-ubuntu-apt.sh
#   apt_retry sudo apt-get update
#
# Environment variables:
#   MA_APT_KEEP_REGEX         Optional extended regex (case-insensitive) matching
#                             source filenames or contents to explicitly keep.
#   MA_APT_RETRY_MAX_ATTEMPTS Optional max retry attempts for apt_retry (default: 3).
#   MA_APT_RETRY_SLEEP        Optional fixed sleep seconds between apt_retry
#                             attempts (set to 0 in unit tests for instant runs;
#                             unset uses 3s / 8s backoff).

_ma_apt_usage() {
  cat <<'EOF'
Usage: sanitize-ubuntu-apt.sh [OPTIONS]

Remove non-Ubuntu/Canonical third-party APT source files (.list / .sources) and
stale backup leftovers (.list.save / .sources.save / *.distUpgrade) from an
APT sources.list.d directory.

Options:
  --sources-dir <dir>   Target directory (default: /etc/apt/sources.list.d)
  --mirror-root <dir>   Optional root prefix for resolving mirror+file: paths (for testing)
  --dry-run             Report planned removals without deleting any files
  --run-update          Run `apt_retry apt-get update` after sanitizing
  -h, --help            Show this help message

Environment:
  MA_APT_KEEP_REGEX         ERE allowlist (matched against filename or contents)
  MA_APT_RETRY_MAX_ATTEMPTS Max attempts for apt_retry (default: 3)
  MA_APT_RETRY_SLEEP        Override retry sleep seconds (0 skips sleeping)
EOF
}

_ma_apt_uri_host() {
  local uri="$1"
  local rest=""
  local host=""

  if [[ "${uri}" != *"://"* ]]; then
    printf '\n'
    return 0
  fi

  rest="${uri#*://}"
  host="${rest%%/*}"
  host="${host##*@}"
  host="${host%%:*}"
  host="$(printf '%s' "${host}" | tr '[:upper:]' '[:lower:]')"
  while [[ "${host}" == *. ]]; do
    host="${host%.}"
  done
  printf '%s\n' "${host}"
}

_ma_apt_is_official_host() {
  local host="$1"
  if [[ -z "${host}" || "${host}" == .* || "${host}" == *..* ]]; then
    return 1
  fi
  case "${host}" in
    ubuntu.com|*.ubuntu.com|canonical.com|*.canonical.com)
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

_ma_apt_mirror_file_path() {
  local uri="$1"
  local mirror_root="${2:-}"
  local scheme_prefix=""
  local raw_path=""

  scheme_prefix="$(printf '%s' "${uri}" | cut -c1-12 | tr '[:upper:]' '[:lower:]')"
  if [[ "${scheme_prefix}" != "mirror+file:" ]]; then
    return 1
  fi

  local after_scheme="${uri:12}"
  if [[ "${after_scheme}" == "///"* ]]; then
    raw_path="${after_scheme#//}"
  elif [[ "${after_scheme}" == "/"* && "${after_scheme}" != "//"* ]]; then
    raw_path="${after_scheme}"
  else
    return 1
  fi

  if [[ -z "${raw_path}" || "${raw_path}" == "/" ]]; then
    return 1
  fi

  if [[ -n "${mirror_root}" ]]; then
    case "/${raw_path}/" in
      */../*)
        return 1
        ;;
    esac
    printf '%s/%s\n' "${mirror_root%/}" "${raw_path#/}"
  else
    printf '%s\n' "${raw_path}"
  fi
  return 0
}

_ma_apt_extract_mirror_uris() {
  local mirror_file="$1"
  awk '
    {
      sub(/\r$/, "")
      sub(/#.*/, "")
      gsub(/^[[:space:]]+|[[:space:]]+$/, "")
      if ($0 == "") next
      n = split($0, parts, /[[:space:]]+/)
      if (n >= 1 && parts[1] != "") print parts[1]
    }
  ' "${mirror_file}"
}

_ma_apt_is_known_third_party_name() {
  local base_lower=""
  base_lower="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  [[ "${base_lower}" =~ (microsoft|azure-cli|dotnet|github-cli|github_git-lfs|gh-cli|google-chrome|yarn|adoptium|nodesource|heroku|postgresql|pgdg|ondrej) ]]
}

_ma_apt_matches_keep_regex() {
  local file="$1"
  local base="$2"
  local keep_re="${MA_APT_KEEP_REGEX:-}"

  if [[ -z "${keep_re}" ]]; then
    return 1
  fi
  if grep -Eiq -- "${keep_re}" <<< "${base}"; then
    return 0
  fi
  if [[ -r "${file}" ]] && grep -Eiq -- "${keep_re}" "${file}"; then
    return 0
  fi
  return 1
}

_ma_apt_extract_uris() {
  local file="$1"
  local format="$2"

  if [[ "${format}" == "sources" ]]; then
    awk '
      {
        sub(/\r$/, "")
        sub(/#.*/, "")
        if ($0 ~ /^[[:space:]]*$/) {
          in_uris = 0
          next
        }
        if ($0 ~ /^[[:space:]]*[Uu][Rr][Ii][Ss][[:space:]]*:/) {
          in_uris = 1
          sub(/^[[:space:]]*[Uu][Rr][Ii][Ss][[:space:]]*:[[:space:]]*/, "")
          n = split($0, parts, /[[:space:]]+/)
          for (i = 1; i <= n; i++) {
            if (parts[i] != "") print parts[i]
          }
          next
        }
        if (in_uris && $0 ~ /^[[:space:]]+/) {
          n = split($0, parts, /[[:space:]]+/)
          for (i = 1; i <= n; i++) {
            if (parts[i] != "") print parts[i]
          }
          next
        }
        in_uris = 0
      }
    ' "${file}"
  else
    awk '
      {
        sub(/\r$/, "")
        sub(/#.*/, "")
        gsub(/^[[:space:]]+|[[:space:]]+$/, "")
        if ($0 == "") next
        if ($0 !~ /^deb(-src)?[[:space:]]+/) next
        sub(/^deb(-src)?[[:space:]]+/, "")
        while ($0 ~ /^\[/) {
          if (!sub(/^\[[^\]]*\][[:space:]]*/, "")) break
        }
        n = split($0, parts, /[[:space:]]+/)
        if (n >= 1 && parts[1] != "") print parts[1]
      }
    ' "${file}"
  fi
}

apt_retry() {
  if [[ $# -eq 0 ]]; then
    echo "[apt-retry] ERROR: missing command" >&2
    return 2
  fi

  local max_attempts="${MA_APT_RETRY_MAX_ATTEMPTS:-3}"
  if ! [[ "${max_attempts}" =~ ^[1-9][0-9]*$ ]]; then
    echo "[apt-retry] ERROR: invalid MA_APT_RETRY_MAX_ATTEMPTS=${max_attempts}" >&2
    return 2
  fi

  local -a args=("$@")
  local -a cmd=()
  local inject_idx=-1
  local i=0
  local base_arg=""

  base_arg="$(basename -- "${args[0]}")"
  if [[ "${base_arg}" == "apt-get" ]]; then
    inject_idx=0
  elif [[ "${base_arg}" == "sudo" && ${#args[@]} -ge 2 ]]; then
    i=1
    while [[ ${i} -lt ${#args[@]} ]]; do
      case "${args[${i}]}" in
        --)
          i=$((i + 1))
          break
          ;;
        -u|-g|-C|-h|-p|-r|-t|-T|-U)
          i=$((i + 2))
          ;;
        -*)
          i=$((i + 1))
          ;;
        *)
          break
          ;;
      esac
    done
    if [[ ${i} -lt ${#args[@]} ]]; then
      base_arg="$(basename -- "${args[${i}]}")"
      if [[ "${base_arg}" == "apt-get" ]]; then
        inject_idx="${i}"
      fi
    fi
  fi

  if [[ ${inject_idx} -ge 0 ]]; then
    local has_retries=0
    local has_timeout=0
    local tok=""
    for tok in "${args[@]}"; do
      case "${tok}" in
        Acquire::Retries=*) has_retries=1 ;;
        Acquire::http::Timeout=*) has_timeout=1 ;;
      esac
    done
    for ((i = 0; i < ${#args[@]}; i++)); do
      cmd+=("${args[${i}]}")
      if [[ ${i} -eq ${inject_idx} ]]; then
        if [[ ${has_retries} -eq 0 ]]; then
          cmd+=(-o "Acquire::Retries=3")
        fi
        if [[ ${has_timeout} -eq 0 ]]; then
          cmd+=(-o "Acquire::http::Timeout=30")
        fi
      fi
    done
  else
    cmd=("${args[@]}")
  fi

  local -a default_backoffs=(3 8)
  local attempt=1
  local rc=0
  local sleep_sec="0"
  local backoff_idx=0

  while true; do
    if "${cmd[@]}"; then
      return 0
    else
      rc=$?
    fi

    if [[ "${attempt}" -ge "${max_attempts}" ]]; then
      echo "[apt-retry] Command failed after ${attempt}/${max_attempts} attempts (exit ${rc}): ${cmd[*]}" >&2
      return "${rc}"
    fi

    if [[ -n "${MA_APT_RETRY_SLEEP:-}" ]]; then
      sleep_sec="${MA_APT_RETRY_SLEEP}"
    else
      backoff_idx=$((attempt - 1))
      if [[ "${backoff_idx}" -lt "${#default_backoffs[@]}" ]]; then
        sleep_sec="${default_backoffs[${backoff_idx}]}"
      else
        sleep_sec="${default_backoffs[$((${#default_backoffs[@]} - 1))]}"
      fi
    fi

    echo "[apt-retry] Attempt ${attempt}/${max_attempts} failed (exit ${rc}); retrying in ${sleep_sec}s: ${cmd[*]}" >&2
    if [[ "${sleep_sec}" =~ ^[1-9][0-9]*$ ]]; then
      sleep "${sleep_sec}"
    fi
    attempt=$((attempt + 1))
  done
}

sanitize_ubuntu_apt_sources() {
  local sources_dir="${1:-/etc/apt/sources.list.d}"
  local dry_run="${2:-false}"
  local mirror_root="${3:-}"

  if [[ ! -d "${sources_dir}" ]]; then
    echo "[apt-sanitize] ERROR: sources directory does not exist: ${sources_dir}" >&2
    return 1
  fi

  if [[ -n "${MA_APT_KEEP_REGEX:-}" ]]; then
    local re_rc=0
    if grep -Eiq -- "${MA_APT_KEEP_REGEX}" <<< "" 2>/dev/null; then
      re_rc=0
    else
      re_rc=$?
    fi
    if [[ "${re_rc}" -eq 2 ]]; then
      echo "[apt-sanitize] ERROR: invalid MA_APT_KEEP_REGEX: ${MA_APT_KEEP_REGEX}" >&2
      return 2
    fi
  fi

  echo "[apt-sanitize] Scanning ${sources_dir} (dry_run=${dry_run})"

  local removed_count=0
  local kept_count=0
  local ignored_count=0
  local entry=""
  local base=""
  local format=""
  local should_remove=0
  local reason=""
  local uris_raw=""
  local uri=""
  local uri_scheme_lower=""
  local host=""
  local mirror_file=""
  local mirror_uris_raw=""
  local mirror_uri=""
  local mirror_host=""
  local mirror_uri_count=0
  local uri_count=0
  local official_hosts=""
  local non_official_host=""

  for entry in "${sources_dir}"/*; do
    if [[ ! -e "${entry}" && ! -L "${entry}" ]]; then
      continue
    fi
    if [[ -d "${entry}" ]]; then
      continue
    fi

    base="$(basename -- "${entry}")"
    should_remove=0
    reason=""
    format=""

    case "${base}" in
      *.list.save|*.sources.save|*.list.distUpgrade|*.sources.distUpgrade)
        if _ma_apt_matches_keep_regex "${entry}" "${base}"; then
          echo "[apt-sanitize] KEEP   ${base} (matched MA_APT_KEEP_REGEX)"
          kept_count=$((kept_count + 1))
          continue
        fi
        should_remove=1
        reason="stale backup leftover"
        ;;
      *.sources)
        format="sources"
        ;;
      *.list)
        format="list"
        ;;
      *)
        ignored_count=$((ignored_count + 1))
        continue
        ;;
    esac

    if [[ -n "${format}" ]]; then
      if _ma_apt_matches_keep_regex "${entry}" "${base}"; then
        echo "[apt-sanitize] KEEP   ${base} (matched MA_APT_KEEP_REGEX)"
        kept_count=$((kept_count + 1))
        continue
      fi

      if [[ -L "${entry}" && ! -e "${entry}" ]]; then
        should_remove=1
        reason="broken symlink"
      else
        uri_count=0
        official_hosts=""
        non_official_host=""
        uris_raw="$(_ma_apt_extract_uris "${entry}" "${format}")"

        while IFS= read -r uri; do
          [[ -n "${uri}" ]] || continue
          uri_count=$((uri_count + 1))
          uri_scheme_lower="$(printf '%s' "${uri}" | cut -c1-12 | tr '[:upper:]' '[:lower:]')"
          if [[ "${uri_scheme_lower}" == "mirror+file:" ]]; then
            mirror_file=""
            if ! mirror_file="$(_ma_apt_mirror_file_path "${uri}" "${mirror_root}")"; then
              non_official_host="${uri}"
              break
            fi
            if [[ ! -f "${mirror_file}" || ! -r "${mirror_file}" ]]; then
              non_official_host="mirror+file missing/unreadable: ${mirror_file}"
              break
            fi
            mirror_uri_count=0
            mirror_uris_raw="$(_ma_apt_extract_mirror_uris "${mirror_file}")"
            while IFS= read -r mirror_uri; do
              [[ -n "${mirror_uri}" ]] || continue
              mirror_uri_count=$((mirror_uri_count + 1))
              mirror_host="$(_ma_apt_uri_host "${mirror_uri}")"
              if _ma_apt_is_official_host "${mirror_host}"; then
                if [[ -z "${official_hosts}" ]]; then
                  official_hosts="${mirror_host}"
                elif [[ ",${official_hosts}," != *",${mirror_host},"* ]]; then
                  official_hosts="${official_hosts},${mirror_host}"
                fi
              else
                non_official_host="${mirror_host:-${mirror_uri}}"
                break
              fi
            done <<< "${mirror_uris_raw}"
            if [[ -n "${non_official_host}" ]]; then
              break
            fi
            if [[ ${mirror_uri_count} -eq 0 ]]; then
              non_official_host="mirror+file empty: ${mirror_file}"
              break
            fi
            continue
          fi
          host="$(_ma_apt_uri_host "${uri}")"
          if _ma_apt_is_official_host "${host}"; then
            if [[ -z "${official_hosts}" ]]; then
              official_hosts="${host}"
            elif [[ ",${official_hosts}," != *",${host},"* ]]; then
              official_hosts="${official_hosts},${host}"
            fi
          else
            non_official_host="${host:-${uri}}"
            break
          fi
        done <<< "${uris_raw}"

        if [[ -n "${non_official_host}" ]]; then
          should_remove=1
          reason="third-party host: ${non_official_host}"
        elif _ma_apt_is_known_third_party_name "${base}"; then
          should_remove=1
          reason="third-party source filename"
        elif [[ ${uri_count} -gt 0 ]]; then
          echo "[apt-sanitize] KEEP   ${base} (official: ${official_hosts})"
          kept_count=$((kept_count + 1))
          continue
        else
          echo "[apt-sanitize] KEEP   ${base} (no active URIs)"
          kept_count=$((kept_count + 1))
          continue
        fi
      fi
    fi

    if [[ ${should_remove} -eq 1 ]]; then
      if [[ "${dry_run}" == "true" ]]; then
        echo "[apt-sanitize] DRY-REMOVE ${base} (${reason})"
      else
        rm -f -- "${entry}"
        echo "[apt-sanitize] REMOVE ${base} (${reason})"
      fi
      removed_count=$((removed_count + 1))
    fi
  done

  if [[ "${dry_run}" == "true" ]]; then
    echo "[apt-sanitize] Summary: would_remove=${removed_count} kept=${kept_count} ignored=${ignored_count} (dir=${sources_dir}, dry_run=true)"
  else
    echo "[apt-sanitize] Summary: removed=${removed_count} kept=${kept_count} ignored=${ignored_count} (dir=${sources_dir}, dry_run=false)"
  fi
}

_ma_apt_main() {
  local sources_dir="/etc/apt/sources.list.d"
  local mirror_root=""
  local dry_run="false"
  local run_update="false"

  while [[ $# -gt 0 ]]; do
    case "$1" in
      --sources-dir)
        if [[ $# -lt 2 || -z "$2" ]]; then
          echo "[apt-sanitize] ERROR: --sources-dir requires a directory argument" >&2
          return 2
        fi
        sources_dir="$2"
        shift 2
        ;;
      --sources-dir=*)
        sources_dir="${1#*=}"
        if [[ -z "${sources_dir}" ]]; then
          echo "[apt-sanitize] ERROR: --sources-dir requires a non-empty directory argument" >&2
          return 2
        fi
        shift
        ;;
      --mirror-root)
        if [[ $# -lt 2 || -z "$2" ]]; then
          echo "[apt-sanitize] ERROR: --mirror-root requires a directory argument" >&2
          return 2
        fi
        mirror_root="$2"
        shift 2
        ;;
      --mirror-root=*)
        mirror_root="${1#*=}"
        if [[ -z "${mirror_root}" ]]; then
          echo "[apt-sanitize] ERROR: --mirror-root requires a non-empty directory argument" >&2
          return 2
        fi
        shift
        ;;
      --dry-run)
        dry_run="true"
        shift
        ;;
      --run-update)
        run_update="true"
        shift
        ;;
      -h|--help)
        _ma_apt_usage
        return 0
        ;;
      *)
        echo "[apt-sanitize] ERROR: unknown option: $1" >&2
        _ma_apt_usage >&2
        return 2
        ;;
    esac
  done

  sanitize_ubuntu_apt_sources "${sources_dir}" "${dry_run}" "${mirror_root}"

  if [[ "${run_update}" == "true" ]]; then
    if [[ "${dry_run}" == "true" ]]; then
      echo "[apt-sanitize] DRY-RUN skipping: apt_retry apt-get update"
    else
      apt_retry apt-get update
    fi
  fi
}

if [[ "${BASH_SOURCE[0]:-}" == "${0}" ]]; then
  set -euo pipefail
  _ma_apt_main "$@"
fi
