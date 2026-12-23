#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
echo "=== PhoneTunnel Mac Durumu ==="
"$ROOT/mac/phonetunnel" status 127.0.0.1:8080 || exit 1

echo ""
echo "=== Canlı Çıkış IP Kontrolü ==="
echo -n "Doğrudan (TUN aktifse telefon IP'si): "
curl -sS --max-time 6 https://api.ipify.org || echo "erişilemedi"
echo ""
echo -n "SOCKS5 (127.0.0.1:1080)             : "
curl -sS --max-time 6 --socks5-hostname 127.0.0.1:1080 https://api.ipify.org || echo "erişilemedi"
echo ""
echo -n "HTTP Proxy (127.0.0.1:8080)         : "
curl -sS --max-time 6 -x http://127.0.0.1:8080 https://api.ipify.org || echo "erişilemedi"
echo ""
