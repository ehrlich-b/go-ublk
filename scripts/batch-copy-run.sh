#!/usr/bin/env bash
# No transport, sudo, module loading, CPU configuration or concurrent collectors.
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/.." && pwd)
mkdir -p "$root/.scratch/tmp"
export TMPDIR="$root/.scratch/tmp" GOTMPDIR="$root/.scratch/tmp"
export PYTHONDONTWRITEBYTECODE=1 GOMAXPROCS=2
exec python3 -B "$root/scripts/batch-copy-guest.py" "$@"
