#!/usr/bin/env bash
set -euo pipefail

# One-time privileged installer for PhoneTunnel's root-owned VPN helper & LaunchDaemon.
# Grants the current Mac user passwordless start/stop/status ONLY for the root-owned vpn-ctl helper.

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
NEWSYSLOG_CONF="/etc/newsyslog.d/phonetunnel.conf"

mkdir -p "$HELPER_DIR" "$LOG_DIR"

# 1. Stop any running daemon cleanly BEFORE overwriting the Mach-O binary (avoids CS_KILL / bus errors)
/bin/launchctl bootout system "$PLIST" 2>/dev/null || true
for _ in $(seq 1 30); do
  if ! /usr/bin/pgrep -f '/usr/local/libexec/phonetunnel/phonetunnel-core' >/dev/null 2>&1; then
    break
  fi
  sleep 0.1
done
/usr/bin/pkill -TERM -f '/usr/local/libexec/phonetunnel/phonetunnel-core' 2>/dev/null || true
sleep 0.2

# 1b. Kill any legacy root-owned adb server so adb runs cleanly under REAL_USER
if /usr/bin/pgrep -u root -f 'adb.*fork-server' >/dev/null 2>&1; then
  "$ADB_BIN" kill-server 2>/dev/null || /usr/bin/pkill -u root -f 'adb.*fork-server' 2>/dev/null || true
  sleep 0.3
fi

# 2. Clean up any legacy persistent Wi-Fi DNS overrides from older versions (v1.2+ uses ephemeral scutil only)
while IFS= read -r svc; do
  case "$svc" in
    *"Wi-Fi"*|*"Ethernet"*|*"USB"*|*"LAN"*)
      cur="$(/usr/sbin/networksetup -getdnsservers "$svc" 2>/dev/null || true)"
      if echo "$cur" | /usr/bin/grep -q '^1\.1\.1\.1$' && echo "$cur" | /usr/bin/grep -q '^8\.8\.8\.8$'; then
        /usr/sbin/networksetup -setdnsservers "$svc" empty 2>/dev/null || true
      fi
      ;;
  esac
done < <(/usr/sbin/networksetup -listallnetworkservices | /usr/bin/tail -n +2 | /usr/bin/grep -v '^\*')

# 3. Atomic binary install
cp "$CORE_SRC" "${CORE_DST}.tmp"
chown root:wheel "$HELPER_DIR" "${CORE_DST}.tmp"
chmod 755 "$HELPER_DIR" "${CORE_DST}.tmp"
mv -f "${CORE_DST}.tmp" "$CORE_DST"

# 4. LaunchDaemon plist (runs phonetunnel-core as root for utun; drops adb to REAL_USER)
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
        <string>--adb-user</string>
        <string>${REAL_USER}</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
    </dict>
    <key>ThrottleInterval</key>
    <integer>3</integer>
    <key>StandardOutPath</key>
    <string>${LOG_DIR}/vpn-stdout.log</string>
    <key>StandardErrorPath</key>
    <string>${LOG_DIR}/vpn-stderr.log</string>
</dict>
</plist>
EOF
chown root:wheel "$PLIST"
chmod 644 "$PLIST"

# 5. Root-owned vpn-ctl helper (NO kickstart -k after bootstrap; clean wait on stop; disable/enable persistence)
cat > "$CTL_DST" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"
LABEL="system/com.phonetunnel.vpn"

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

wait_core_exit() {
  for _ in $(seq 1 30); do
    if ! /usr/bin/pgrep -f 'phonetunnel-core' >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.1
  done
  return 0
}

case "${1:-}" in
  start)
    /usr/bin/pkill -TERM -f 'phonetunnel-core.*--system-proxy=true' 2>/dev/null || true
    disable_sysproxy
    /bin/launchctl bootout system "$PLIST" 2>/dev/null || true
    wait_core_exit
    /bin/launchctl enable "$LABEL" 2>/dev/null || true
    /bin/launchctl bootstrap system "$PLIST"
    ;;
  stop)
    /bin/launchctl disable "$LABEL" 2>/dev/null || true
    /bin/launchctl bootout system "$PLIST" 2>/dev/null || true
    wait_core_exit
    ;;
  status)
    /bin/launchctl print "$LABEL" 2>/dev/null | /usr/bin/grep -E "state =|pid =|runs =|forks =|last exit" || echo "not loaded"
    ;;
  *)
    echo "Usage: vpn-ctl {start|stop|status}"
    exit 1
    ;;
esac
EOF
chown root:wheel "$CTL_DST"
chmod 755 "$CTL_DST"

# 6. Log rotation rule so /var/log/phonetunnel stays bounded
cat > "$NEWSYSLOG_CONF" <<EOF
# logfilename                                   mode count size  when  flags
${LOG_DIR}/vpn-stderr.log                       644  3     2048  *     J
${LOG_DIR}/vpn-stdout.log                       644  3     1024  *     J
EOF
chown root:wheel "$NEWSYSLOG_CONF"
chmod 644 "$NEWSYSLOG_CONF"

# 7. Validate and install narrowly-scoped sudoers rule (ONLY vpn-ctl!)
TMP_SUDOERS="$(mktemp /tmp/phonetunnel-sudoers.XXXXXX)"
cat > "$TMP_SUDOERS" <<EOF
${REAL_USER} ALL=(root) NOPASSWD: ${CTL_DST}
EOF
chmod 440 "$TMP_SUDOERS"
/usr/sbin/visudo -cf "$TMP_SUDOERS"
mv "$TMP_SUDOERS" "$SUDOERS_FILE"
chown root:wheel "$SUDOERS_FILE"
chmod 440 "$SUDOERS_FILE"

# 8. Truncate old bloated log and start fresh VPN daemon
: > "${LOG_DIR}/vpn-stderr.log"
: > "${LOG_DIR}/vpn-stdout.log"
"$CTL_DST" start
echo "OK: PhoneTunnel v1.2.0 VPN helper and LaunchDaemon installed and started."
