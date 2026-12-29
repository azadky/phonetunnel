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

adb install --user 0 -r "$APK"
adb shell pm uninstall --user 95 com.phonetunnel.app 2>/dev/null || true
adb shell pm grant --user 0 com.phonetunnel.app android.permission.POST_NOTIFICATIONS 2>/dev/null || true
adb shell dumpsys deviceidle whitelist +com.phonetunnel.app 2>/dev/null || true
adb shell cmd appops set --user 0 com.phonetunnel.app RUN_IN_BACKGROUND allow 2>/dev/null || true
adb shell cmd appops set --user 0 com.phonetunnel.app RUN_ANY_IN_BACKGROUND allow 2>/dev/null || true
adb shell cmd appops set --user 0 com.phonetunnel.app START_FOREGROUND allow 2>/dev/null || true
adb shell am set-standby-bucket --user 0 com.phonetunnel.app active 2>/dev/null || true

# Wake via DUMP-protected AdbControlReceiver (TunnelService is not exported to 3rd-party apps)
adb shell am broadcast --user 0 \
  -n com.phonetunnel.app/.AdbControlReceiver \
  -a com.phonetunnel.app.ADB_START \
  --es token "$TOKEN"

echo "✓ PhoneTunnel v1.2.0 Android cihazına kuruldu ve güvenli ADB alıcısıyla başlatıldı."
