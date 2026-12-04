#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DATA_DIR="${BEE_WORK_DATA_DIR:-"$ROOT/.dev-data"}"
PID_FILE="$DATA_DIR/pids"

if [[ ! -f "$PID_FILE" ]]; then
  echo "No local PID file found at $PID_FILE"
  exit 0
fi

while read -r pid name; do
  [[ -n "${pid:-}" ]] || continue
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    echo "Stopped $name ($pid)"
  fi
done < "$PID_FILE"
rm -f "$PID_FILE"
