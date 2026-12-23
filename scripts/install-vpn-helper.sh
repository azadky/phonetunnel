#!/usr/bin/env bash
set -euo pipefail

# One-time privileged installer for PhoneTunnel's root-owned VPN helper & LaunchDaemon.
# Grants the current Mac user passwordless start/stop ONLY for the root-owned vpn-ctl helper.

if [ "$(id -u)" -ne 0 ]; then
  echo "Bu kurulum betiği root yetkisi gerektirir."
  exit 1
fi

CORE_SRC="${1:?phonetunnel-core binary path required}"
REAL_USER="${2:?macOS username required}"
REAL_HOME="${3:?macOS user home path required}"
ADB_BIN="${4:-$REAL_HOME/Library/Android/sdk/platform-tools/adb}"
TOKEN_FILE="$REAL_HOME/.config/phonetunnel/token"

HELPER_DIR="/usr/local/libexec/phonetunnel"
CORE_DST="$HELPER_DIR/phonetunnel-core"
CTL_DST="$HELPER_DIR/vpn-ctl"
PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"
SUDOERS_FILE="/etc/sudoers.d/phonetunnel"
LOG_DIR="/var/log/phonetunnel"

mkdir -p "$HELPER_DIR" "$LOG_DIR"
cp "$CORE_SRC" "$CORE_DST"
chown root:wheel "$HELPER_DIR" "$CORE_DST"
chmod 755 "$HELPER_DIR" "$CORE_DST"

cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.phonetunnel.vpn</string>
    <key>ProgramArguments</key>
    <array>
        <string>${CORE_DST}</string>
        <string>--mode</string>
        <string>auto</string>
        <string>--tun</string>
        <string>--system-proxy=false</string>
        <string>--token-file</string>
        <string>${TOKEN_FILE}</string>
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
    <string>${LOG_DIR}/vpn-stdout.log</string>
    <key>StandardErrorPath</key>
    <string>${LOG_DIR}/vpn-stderr.log</string>
</dict>
</plist>
EOF
chown root:wheel "$PLIST"
chmod 644 "$PLIST"

cat > "$CTL_DST" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"

disable_sysproxy() {
  while IFS= read -r svc; do
    case "$svc" in
      *"Wi-Fi"*|*"Ethernet"*|*"USB"*|*"LAN"*)
        /usr/sbin/networksetup -setwebproxystate "$svc" off 2>/dev/null || true
        /usr/sbin/networksetup -setsecurewebproxystate "$svc" off 2>/dev/null || true
        /usr/sbin/networksetup -setsocksfirewallproxystate "$svc" off 2>/dev/null || true
        ;;
    esac
  done < <(/usr/sbin/networksetup -listallnetworkservices | /usr/bin/tail -n +2 | /usr/bin/grep -v '^\*')
}

case "${1:-}" in
  start)
    # Stop any leftover non-root proxy instance so ports 1080/8080 are free
    /usr/bin/pkill -TERM -f 'phonetunnel-core.*--system-proxy=true' 2>/dev/null || true
    disable_sysproxy
    sleep 0.4
    /bin/launchctl bootout system "$PLIST" 2>/dev/null || true
    /bin/launchctl bootstrap system "$PLIST"
    /bin/launchctl kickstart -k system/com.phonetunnel.vpn 2>/dev/null || true
    ;;
  stop)
    /bin/launchctl bootout system "$PLIST" 2>/dev/null || true
    /usr/bin/pkill -TERM -f '/usr/local/libexec/phonetunnel/phonetunnel-core' 2>/dev/null || true
    ;;
  status)
    /bin/launchctl print system/com.phonetunnel.vpn 2>/dev/null | /usr/bin/head -n 20 || echo "not loaded"
    ;;
  *)
    echo "Usage: vpn-ctl {start|stop|status}"
    exit 1
    ;;
esac
EOF
chown root:wheel "$CTL_DST"
chmod 755 "$CTL_DST"

# Validate and install narrowly-scoped sudoers rule (ONLY vpn-ctl!)
TMP_SUDOERS="$(mktemp /tmp/phonetunnel-sudoers.XXXXXX)"
cat > "$TMP_SUDOERS" <<EOF
${REAL_USER} ALL=(root) NOPASSWD: ${CTL_DST}
EOF
chmod 440 "$TMP_SUDOERS"
/usr/sbin/visudo -cf "$TMP_SUDOERS"
mv "$TMP_SUDOERS" "$SUDOERS_FILE"
chown root:wheel "$SUDOERS_FILE"
chmod 440 "$SUDOERS_FILE"

# Start full-system VPN daemon immediately
"$CTL_DST" start
echo "OK: PhoneTunnel VPN helper and LaunchDaemon installed and started."
