#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="$ROOT/mac/phonetunnel"

if [ "$(id -u)" -ne 0 ]; then
  echo "Tam sistem VPN (TUN) modu tüm uygulamaları (TCP+UDP+DNS) yönlendirmek için sudo gerektirir."
  exec sudo "$0" "$@"
fi

REAL_USER="${SUDO_USER:-$USER}"
REAL_HOME="$(eval echo "~$REAL_USER")"
ADB_BIN="$(command -v adb || echo "$REAL_HOME/Library/Android/sdk/platform-tools/adb")"

exec "$BIN" \
  --mode auto \
  --tun \
  --system-proxy=false \
  --token-file "$REAL_HOME/.config/phonetunnel/token" \
  --adb "$ADB_BIN" \
  --adb-home "$REAL_HOME" \
  "$@"
