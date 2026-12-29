#!/usr/bin/env bash
set -euo pipefail

AGENT_PLIST="$HOME/Library/LaunchAgents/com.phonetunnel.proxy.plist"
APP_PLIST="$HOME/Library/LaunchAgents/com.phonetunnel.app.plist"
DAEMON_PLIST="/Library/LaunchDaemons/com.phonetunnel.vpn.plist"

for p in "$AGENT_PLIST" "$APP_PLIST"; do
  if [ -f "$p" ]; then
    launchctl bootout "gui/$(id -u)" "$p" 2>/dev/null || true
    rm -f "$p"
    echo "✓ Kaldırıldı: $p"
  fi
done

if [ -f "$DAEMON_PLIST" ] || [ -f "/etc/sudoers.d/phonetunnel" ] || [ -d "/usr/local/libexec/phonetunnel" ]; then
  if [ "$(id -u)" -ne 0 ]; then
    echo "VPN servisini ve yardımcı dosyaları kaldırmak için sudo gerekiyor..."
    exec sudo "$0"
  fi
  launchctl disable system/com.phonetunnel.vpn 2>/dev/null || true
  launchctl bootout system "$DAEMON_PLIST" 2>/dev/null || true
  rm -f "$DAEMON_PLIST" "/etc/sudoers.d/phonetunnel" "/etc/newsyslog.d/phonetunnel.conf"
  rm -rf "/usr/local/libexec/phonetunnel"
  scutil <<'SC' 2>/dev/null || true
remove State:/Network/Service/PhoneTunnel/IPv4
remove State:/Network/Service/PhoneTunnel/DNS
quit
SC
  echo "✓ Tam sistem VPN servisi (LaunchDaemon), scutil kayıtları ve root yardımcısı kaldırıldı."
fi

# Cleanly restore proxies and reset any old PhoneTunnel DNS override
while IFS= read -r svc; do
  case "$svc" in
    *"Wi-Fi"*|*"Ethernet"*|*"USB"*|*"LAN"*)
      networksetup -setwebproxystate "$svc" off 2>/dev/null || true
      networksetup -setsecurewebproxystate "$svc" off 2>/dev/null || true
      networksetup -setsocksfirewallproxystate "$svc" off 2>/dev/null || true
      cur="$(networksetup -getdnsservers "$svc" 2>/dev/null || true)"
      if echo "$cur" | grep -q '^1\.1\.1\.1$' && echo "$cur" | grep -q '^8\.8\.8\.8$'; then
        networksetup -setdnsservers "$svc" empty 2>/dev/null || true
      fi
      ;;
  esac
done < <(networksetup -listallnetworkservices | tail -n +2 | grep -v '^\*')

dscacheutil -flushcache 2>/dev/null || true
echo "Temizlik tamamlandı."
