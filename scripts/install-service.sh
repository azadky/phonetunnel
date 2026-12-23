#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="$ROOT/mac/phonetunnel"
MODE="${1:-vpn}"

case "$MODE" in
  vpn)
    if [ "$(id -u)" -ne 0 ]; then
      echo "Tam sistem sürekli VPN servisi (LaunchDaemon) kurulumu için sudo gerekiyor..."
      exec sudo "$0" vpn
    fi
    REAL_USER="${SUDO_USER:-$USER}"
    REAL_HOME="$(eval echo "~$REAL_USER")"
    ADB_BIN="$(command -v adb || echo "$REAL_HOME/Library/Android/sdk/platform-tools/adb")"
    PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"
    LOG_DIR="/var/log/phonetunnel"
    mkdir -p "$LOG_DIR"

    launchctl bootout system "$PLIST" 2>/dev/null || true

    cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.phonetunnel.vpn</string>
    <key>ProgramArguments</key>
    <array>
        <string>${BIN}</string>
        <string>--mode</string>
        <string>auto</string>
        <string>--tun</string>
        <string>--system-proxy=false</string>
        <string>--token-file</string>
        <string>${REAL_HOME}/.config/phonetunnel/token</string>
        <string>--adb</string>
        <string>${ADB_BIN}</string>
        <string>--adb-home</string>
        <string>${REAL_HOME}</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>${LOG_DIR}/stdout.log</string>
    <key>StandardErrorPath</key>
    <string>${LOG_DIR}/stderr.log</string>
</dict>
</plist>
EOF
    chown root:wheel "$PLIST"
    chmod 644 "$PLIST"
    launchctl bootstrap system "$PLIST"
    echo "✓ Tam sistem VPN servisi (LaunchDaemon) kuruldu ve başlatıldı."
    echo "  Loglar: $LOG_DIR/stderr.log"
    ;;

  proxy)
    PLIST="$HOME/Library/LaunchAgents/com.phonetunnel.proxy.plist"
    LOG_DIR="$HOME/Library/Logs/phonetunnel"
    mkdir -p "$HOME/Library/LaunchAgents" "$LOG_DIR"
    ADB_BIN="$(command -v adb || echo "$HOME/Library/Android/sdk/platform-tools/adb")"

    launchctl bootout "gui/$(id -u)" "$PLIST" 2>/dev/null || true

    cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.phonetunnel.proxy</string>
    <key>ProgramArguments</key>
    <array>
        <string>${BIN}</string>
        <string>--mode</string>
        <string>auto</string>
        <string>--system-proxy=true</string>
        <string>--adb</string>
        <string>${ADB_BIN}</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>${LOG_DIR}/stdout.log</string>
    <key>StandardErrorPath</key>
    <string>${LOG_DIR}/stderr.log</string>
</dict>
</plist>
EOF
    launchctl bootstrap "gui/$(id -u)" "$PLIST"
    echo "✓ Sistem Proxy servisi (LaunchAgent) kuruldu ve başlatıldı."
    echo "  Loglar: $LOG_DIR/stderr.log"
    ;;

  *)
    echo "Kullanım: $0 [vpn|proxy]"
    exit 1
    ;;
esac
