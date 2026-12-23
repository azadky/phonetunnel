#!/usr/bin/env bash
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
SDK="${ANDROID_HOME:-$HOME/Library/Android/sdk}"
BUILD_TOOLS="$SDK/build-tools/36.0.0"
PLATFORM="$SDK/platforms/android-36/android.jar"

BUILD_DIR="$DIR/build"
GEN_DIR="$BUILD_DIR/gen"
OBJ_DIR="$BUILD_DIR/obj"
DEX_DIR="$BUILD_DIR/dex"
RES_ZIP="$BUILD_DIR/res.zip"
KEYSTORE="$DIR/phonetunnel-debug.keystore"
APK_UNALIGNED="$BUILD_DIR/PhoneTunnel-unaligned.apk"
APK_ALIGNED="$BUILD_DIR/PhoneTunnel-aligned.apk"
APK_SIGNED="$DIR/PhoneTunnel.apk"

rm -rf "$BUILD_DIR"
mkdir -p "$GEN_DIR" "$OBJ_DIR" "$DEX_DIR"

echo "[1/5] Compiling resources with aapt2..."
"$BUILD_TOOLS/aapt2" compile --dir "$DIR/res" -o "$RES_ZIP"
"$BUILD_TOOLS/aapt2" link \
  -I "$PLATFORM" \
  --manifest "$DIR/AndroidManifest.xml" \
  --java "$GEN_DIR" \
  -o "$APK_UNALIGNED" \
  "$RES_ZIP"

echo "[2/5] Compiling Java sources..."
javac \
  --release 11 \
  -classpath "$PLATFORM" \
  -d "$OBJ_DIR" \
  "$GEN_DIR"/com/phonetunnel/app/R.java \
  "$DIR"/src/com/phonetunnel/app/*.java

echo "[3/5] Converting classes to DEX..."
"$BUILD_TOOLS/d8" \
  --lib "$PLATFORM" \
  --min-api 26 \
  --output "$DEX_DIR" \
  "$OBJ_DIR"/com/phonetunnel/app/*.class

echo "[4/5] Packaging and aligning APK..."
(cd "$DEX_DIR" && zip -q -u "$APK_UNALIGNED" classes*.dex)
"$BUILD_TOOLS/zipalign" -f -p 4 "$APK_UNALIGNED" "$APK_ALIGNED"

echo "[5/5] Signing APK..."
if [ ! -f "$KEYSTORE" ]; then
  keytool -genkeypair -v \
    -keystore "$KEYSTORE" \
    -storepass phonetunnel \
    -keypass phonetunnel \
    -alias phonetunnel \
    -keyalg RSA \
    -keysize 2048 \
    -validity 10000 \
    -dname "CN=PhoneTunnel, OU=Local, O=PhoneTunnel, L=Local, S=Local, C=TR" >/dev/null 2>&1
fi

"$BUILD_TOOLS/apksigner" sign \
  --ks "$KEYSTORE" \
  --ks-pass pass:phonetunnel \
  --key-pass pass:phonetunnel \
  --ks-key-alias phonetunnel \
  --out "$APK_SIGNED" \
  "$APK_ALIGNED"

echo "Built signed APK: $APK_SIGNED"
