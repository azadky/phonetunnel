#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APP_SRC="$ROOT/mac-app"
BUILD_DIR="$APP_SRC/build"
APP_BUNDLE="$ROOT/mac/PhoneTunnel.app"

rm -rf "$BUILD_DIR" "$APP_BUNDLE"
mkdir -p "$BUILD_DIR/AppIcon.iconset" "$APP_BUNDLE/Contents/MacOS" "$APP_BUNDLE/Contents/Resources"

echo "[1/4] Generating app icon (.icns)..."
swift "$APP_SRC/make_icon.swift" "$BUILD_DIR/icon_1024.png"
for sz in 16 32 128 256 512; do
  sips -z "$sz" "$sz" "$BUILD_DIR/icon_1024.png" --out "$BUILD_DIR/AppIcon.iconset/icon_${sz}x${sz}.png" >/dev/null
  sz2=$((sz * 2))
  sips -z "$sz2" "$sz2" "$BUILD_DIR/icon_1024.png" --out "$BUILD_DIR/AppIcon.iconset/icon_${sz}x${sz}@2x.png" >/dev/null
done
iconutil -c icns "$BUILD_DIR/AppIcon.iconset" -o "$APP_BUNDLE/Contents/Resources/AppIcon.icns"

echo "[2/4] Compiling native macOS Swift app..."
swiftc -O \
  -framework AppKit \
  -framework Foundation \
  "$APP_SRC/PhoneTunnelApp.swift" \
  -o "$APP_BUNDLE/Contents/MacOS/PhoneTunnel"

echo "[3/4] Embedding phonetunnel-core binary, VPN helper installer and Info.plist..."
cp "$APP_SRC/Info.plist" "$APP_BUNDLE/Contents/Info.plist"
cp "$ROOT/mac/phonetunnel" "$APP_BUNDLE/Contents/Resources/phonetunnel-core"
cp "$ROOT/scripts/install-vpn-helper.sh" "$APP_BUNDLE/Contents/Resources/install-vpn-helper.sh"
chmod +x "$APP_BUNDLE/Contents/MacOS/PhoneTunnel" "$APP_BUNDLE/Contents/Resources/phonetunnel-core" "$APP_BUNDLE/Contents/Resources/install-vpn-helper.sh"

echo "[4/4] Ad-hoc signing PhoneTunnel.app..."
codesign --force --deep --sign - "$APP_BUNDLE" 2>&1 || true

echo "Built: $APP_BUNDLE"
