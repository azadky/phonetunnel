#!/usr/bin/env bash
set -euo pipefail

AGENT_PLIST="$HOME/Library/LaunchAgents/com.phonetunnel.proxy.plist"
DAEMON_PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"

if [ -f "$AGENT_PLIST" ]; then
  launchctl bootout "gui/$(id -u)" "$AGENT_PLIST" 2>/dev/null || true
  rm -f "$AGENT_PLIST"
  echo "✓ Sistem Proxy servisi (LaunchAgent) kaldırıldı."
fi

if [ -f "$DAEMON_PLIST" ] || [ -f "/etc/sudoers.d/phonetunnel" ] || [ -d "/usr/local/libexec/phonetunnel" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "VPN servisini ve yardımcı dosyaları kaldırmak için sudo gerekiyor..."
    exec sudo "$0"
  fi
  launchctl bootout system "$DAEMON_PLIST" 2>/dev/null || true
  rm -f "$DAEMON_PLIST" "/etc/sudoers.d/phonetunnel"
  rm -rf "/usr/local/libexec/phonetunnel"
  echo "✓ Tam sistem VPN servisi (LaunchDaemon) ve root yardımcısı kaldırıldı."
fi

# Ensure system proxies are cleanly disabled if left on
while IFS= read -r svc; do
  case "$svc" in
    *"Wi-Fi"*|*"Ethernet"*|*"USB"*|*"LAN"*)
      networksetup -setwebproxystate "$svc" off 2>/dev/null || true
      networksetup -setsecurewebproxystate "$svc" off 2>/dev/null || true
      networksetup -setsocksfirewallproxystate "$svc" off 2>/dev/null || true
      ;;
  esac
done < <(networksetup -listallnetworkservices | tail -n +2 | grep -v '^\*')

echo "Temizlik tamamlandı."
