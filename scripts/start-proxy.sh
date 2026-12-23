#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="$ROOT/mac/phonetunnel"

exec "$BIN" \
  --mode auto \
  --system-proxy=true \
  "$@"
