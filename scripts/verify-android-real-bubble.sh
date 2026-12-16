#!/usr/bin/env bash
set -euo pipefail

# Thin CLI wrapper delegating Android KVM real-manga bubble verification to
# scripts/lib/android_harness/real_bubble_runner.py (see --help for full options).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if ! command -v python3 >/dev/null 2>&1; then
  echo "ERROR: Required command not found in PATH: python3" >&2
  exit 1
fi

export PYTHONDONTWRITEBYTECODE=1
PYTHONPATH="${REPO_ROOT}/scripts/lib${PYTHONPATH:+:${PYTHONPATH}}" \
  exec python3 -m android_harness.real_bubble_runner "$@"
