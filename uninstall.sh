#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
command -v python3 >/dev/null 2>&1 || { echo '需要 Python 3.9+，请先安装 python3' >&2; exit 1; }
export PYTHONDONTWRITEBYTECODE=1
exec python3 "$SCRIPT_DIR/scripts/lifecycle.py" uninstall "$@"
