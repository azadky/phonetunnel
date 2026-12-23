#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APK="$ROOT/android/PhoneTunnel.apk"

if [ ! -f "$APK" ] || [ "${1:-}" = "--rebuild" ]; then
  "$ROOT/android/build.sh"
fi

mkdir -p "$HOME/.config/phonetunnel"
chmod 700 "$HOME/.config/phonetunnel"
if [ ! -f "$HOME/.config/phonetunnel/token" ]; then
  openssl rand -hex 16 > "$HOME/.config/phonetunnel/token"
  chmod 600 "$HOME/.config/phonetunnel/token"
fi
TOKEN="$(cat "$HOME/.config/phonetunnel/token")"

adb install -r "$APK"
adb shell pm grant com.phonetunnel.app android.permission.POST_NOTIFICATIONS 2>/dev/null || true
adb shell dumpsys deviceidle whitelist +com.phonetunnel.app 2>/dev/null || true
adb shell am start-foreground-service \
  -n com.phonetunnel.app/.TunnelService \
  -a com.phonetunnel.app.START \
  --es token "$TOKEN"

echo "✓ PhoneTunnel Android cihazına kuruldu, pil kısıtlaması kaldırıldı ve başlatıldı."
