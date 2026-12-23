<div align="center">

# PhoneTunnel

**Continuous USB & Hotspot Internet Tunneling for macOS via Android**

Route all macOS traffic (TCP, UDP, and DNS) — plus other mobile devices on your Hotspot — directly through your Android phone's native network stack with seamless automatic **USB ↔ Hotspot failover**.

[![Platform](https://img.shields.io/badge/macOS-13%2B%20(Apple%20Silicon%20%2F%20Intel)-000000?logo=apple&logoColor=white)](#quick-start)
[![Android](https://img.shields.io/badge/Android-8.0%2B%20(API%2026%2B)-3DDC84?logo=android&logoColor=white)](#android-server-phonetunnelapk)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](#architecture)
[![Swift](https://img.shields.io/badge/Swift-Native%20macOS%20App-F05138?logo=swift&logoColor=white)](#macos-desktop--menu-bar-app)
[![License: MIT](https://img.shields.io/badge/License-MIT-00D4AA.svg)](LICENSE)

**English** · [Türkçe](README.tr.md)

</div>

---

## Why PhoneTunnel?

Standard USB tethering or mobile hotspots often drop connections, lose DNS when Wi-Fi toggles, fail to route non-proxy desktop apps, or behave differently from connections originated on the phone itself.

**PhoneTunnel** solves this with a lightweight, zero-root, two-part architecture:

1. **Android App (`PhoneTunnel.apk`)** — Runs persistently as a native Android Foreground Service (`specialUse`), opening all outbound TCP, UDP, and DNS connections directly from your Android phone's own network stack.
2. **macOS Daemon + Native Menu Bar App (`PhoneTunnel.app`)** — Exposes fixed local endpoints (`127.0.0.1:1080` SOCKS5 & `127.0.0.1:8080` HTTP) and an optional **Full-System VPN (`utun` + `tun2socks`)** mode that captures **every app on macOS**, automatically switching between **USB (`adb forward`)** and **Wi-Fi Hotspot** in ~1–2 seconds with zero manual reconfiguration.

---

## Key Features

- **Automatic USB ↔ Hotspot Failover** — Prioritizes high-speed USB (`adb forward`) when plugged in; unplug the cable and traffic seamlessly switches to Hotspot within seconds (and switches back automatically when replugged).
- **Full-System macOS VPN Mode (`--tun`)** — Powered by `tun2socks` (`utun`, `MTU 1280`, IPv4-only to avoid carrier IPv6 blackholes) so **every application** (browsers, Terminal, `curl`, `git`, SSH, Docker, background agents) routes through your Android phone.
- **Works Over USB-Only (Even With macOS Wi-Fi Turned Off)** — Registers a dedicated `SystemConfiguration` (`scutil`) IPv4 & DNS service (`1.1.1.1` / `8.8.8.8`) and route watchdog so macOS stays online with working DNS even when Wi-Fi is completely disabled.
- **Full UDP & DNS Over USB via Custom UDP-over-TCP (`0xF3`)** — Since `adb forward` only forwards TCP, PhoneTunnel encapsulates UDP datagrams (including DNS queries) inside an authenticated SOCKS5 `0xF3` stream over both USB and Hotspot, while cleanly dropping QUIC (`UDP/443`) to prevent TCP-over-TCP stalls.
- **4-Layer Hotspot Gateway Discovery** — Automatically finds the phone's Hotspot IP even while `utun` holds the default route, checking macOS DHCP (`ipconfig getoption en0 router`), `scutil`, routing tables, and persisted last-known Hotspot IP.
- **Native macOS Desktop & Menu Bar App (`PhoneTunnel.app`)** — Dark-mode control window + persistent menu bar status indicator (`● PT USB` / `● PT Wi-Fi` / `● PT VPN`), one-click passwordless VPN toggle after one-time `LaunchDaemon` setup, and live IP/traffic telemetry.
- **Share With Other Phones Over Hotspot** — Other Android or iOS devices connected to your phone's WPA2/WPA3 Hotspot can route through the same tunnel via manual Wi-Fi Proxy (`<Hotspot IP>:10809`) without installing any extra app.
- **Built for 24/7 Continuous Operation** — Android `FOREGROUND_SERVICE_SPECIAL_USE`, `WakeLock`/`WifiLock`, Doze battery whitelist, `BOOT_COMPLETED` auto-start, bounded `ThreadPoolExecutor`, and macOS `LaunchDaemon` / `LaunchAgent` support.

---

## Architecture

```mermaid
flowchart TB
    subgraph MAC["macOS Host"]
        APPS["All macOS Apps<br/>(Browsers, Terminal, CLI, System)"]
        UTUN["Full-System VPN (utun + tun2socks)<br/>MTU 1280 · IPv4 · scutil DNS"]
        MUX["phonetunnel Core Daemon<br/>Local SOCKS5 :1080 (TCP+UDP) · HTTP :8080<br/>Auto Watchdog (USB ↔ Hotspot)"]
        UI["PhoneTunnel.app<br/>Native SwiftUI/AppKit Window & Menu Bar"]

        APPS --> UTUN
        UTUN --> MUX
        APPS -. "or System Proxy mode (no sudo)" .-> MUX
        UI -. "status / control" .-> MUX
    end

    subgraph ANDROID["Android Device (PhoneTunnel.apk)"]
        SVC["Foreground Service (specialUse)<br/>SOCKS5 + UoT 0xF3 (:10808)<br/>HTTP/HTTPS CONNECT + /health (:10809)"]
        NET["Phone Native Network Stack<br/>(Mobile Data / Wi-Fi)"]
        SVC --> NET
    end

    OTHER["Other Android / iOS Phones<br/>on Hotspot (Wi-Fi Proxy :10809)"]

    MUX -- "Priority 1: USB (adb forward, token auth)" --> SVC
    MUX -- "Priority 2: Hotspot Wi-Fi (token auth)" --> SVC
    OTHER -- "Hotspot LAN Proxy" --> SVC
    NET --> INET(("Internet<br/>(Phone's Public IP)"))
```

---

## Project Structure

```text
.
├── android/                  # Native Java Android app (zero Gradle overhead, builds in ~2s)
│   ├── AndroidManifest.xml
│   ├── build.sh              # Builds & signs PhoneTunnel.apk via aapt2 + javac + d8 + apksigner
│   ├── res/
│   └── src/com/phonetunnel/app/
│       ├── MainActivity.java      # Live status UI, Hotspot proxy info, boot & auth toggles
│       ├── TunnelService.java     # Persistent specialUse Foreground Service + WakeLock/WifiLock
│       ├── Socks5Server.java      # RFC 1928/1929 SOCKS5 + CMD 0xF3 UDP-over-TCP relay
│       ├── HttpProxyServer.java   # HTTP/HTTPS CONNECT proxy + authenticated /health endpoint
│       ├── BootReceiver.java      # Auto-start after device reboot
│       └── TunnelStats.java       # Thread-safe traffic counters & network interface helpers
├── mac/                      # Go daemon & full-system TUN engine
│   ├── main.go               # CLI flags, token management, lifecycle & clean signal shutdown
│   ├── upstream.go           # USB (ADB) ↔ Hotspot watchdog, 4-layer gateway discovery, hysteresis
│   ├── socks5_local.go       # Local SOCKS5 multiplexer (TCP + UDP ASSOCIATE ↔ UoT 0xF3)
│   ├── http_local.go         # Local HTTP/HTTPS proxy + /status JSON API
│   ├── tun_darwin.go         # macOS utun + tun2socks + scutil IPv4/DNS + route watchdog
│   └── sysproxy_darwin.go    # Automatic macOS System Proxy setup & clean restore
├── mac-app/                  # Native Swift macOS app bundle (PhoneTunnel.app)
│   ├── PhoneTunnelApp.swift  # Menu bar icon, dark control window, 1-click VPN helper control
│   ├── make_icon.swift       # Procedural CoreGraphics 1024px .icns generator
│   ├── Info.plist
│   └── build-app.sh          # Compiles, bundles phonetunnel-core, and ad-hoc signs .app
└── scripts/                  # One-command install, run, service, and status helpers
    ├── install-android.sh    # Builds, installs APK, whitelists battery, syncs token & starts service
    ├── install-vpn-helper.sh # One-time root LaunchDaemon + least-privilege vpn-ctl installer
    ├── start-vpn.sh          # Foreground full-system VPN runner
    ├── start-proxy.sh        # Foreground no-sudo System Proxy runner
    ├── install-service.sh    # Install macOS LaunchDaemon (vpn) or LaunchAgent (proxy)
    ├── uninstall-service.sh  # Cleanly remove services & restore macOS network settings
    └── status.sh             # Live status & outbound IP verification
```

---

## Prerequisites

- **macOS 13+** (Apple Silicon or Intel)
- **Go 1.22+**, **JDK 11+** (`javac` + `keytool`), **Xcode Command Line Tools** (`swiftc`)
- **Android SDK** (`platform-tools/adb`, `build-tools/36.0.0`, `platforms/android-36`)
- **Android 8.0+ (API 26+)** device with **USB Debugging** enabled

---

## Quick Start

### 1. Clone & Install the Android App
Connect your Android phone via USB and run:
```bash
git clone https://github.com/azadky/phonetunnel.git
cd phonetunnel
./scripts/install-android.sh --rebuild
```
This builds `PhoneTunnel.apk`, installs it, grants notification permission, exempts it from Android Doze battery optimization, generates a shared auth token at `~/.config/phonetunnel/token`, and starts the persistent Foreground Service.

### 2. Build the macOS Core & Native App
```bash
(cd mac && go mod tidy && go build -o phonetunnel .)
./mac-app/build-app.sh
cp -R mac/PhoneTunnel.app /Applications/PhoneTunnel.app
```

### 3. Launch `PhoneTunnel.app`
```bash
open /Applications/PhoneTunnel.app
```
- **System Proxy Mode** starts immediately with no password required (`HTTP 127.0.0.1:8080`, `SOCKS5 127.0.0.1:1080`).
- Click **"Tam Sistem VPN Başlat"** inside the window to approve the root `LaunchDaemon` **once** — after that, Full-System VPN (`utun`) runs continuously across reboots and toggles with one click (zero future password prompts).

### Alternative: CLI-Only Usage
```bash
# Full-system VPN (all apps, TCP + UDP + DNS)
sudo ./scripts/start-vpn.sh

# System Proxy only (no sudo)
./scripts/start-proxy.sh

# Check live status & verify public IP
./scripts/status.sh

# Uninstall background services & restore network settings
./scripts/uninstall-service.sh
```

---

## Sharing With Other Phones Over Hotspot

When another Android or iOS device connects to your phone's Wi-Fi Hotspot:

1. Open **Settings → Wi-Fi** on the secondary phone and tap your Hotspot's settings.
2. Set **Proxy** to **Manual**:
   - **Host:** Your primary phone's Hotspot IP (displayed live inside the `PhoneTunnel` Android app, e.g., `10.24.13.136` or `192.168.43.1`).
   - **Port:** `10809`
3. Save — the secondary device immediately routes through your primary phone's `PhoneTunnel` service.

> You can toggle **"Hotspot cihazlarına şifresiz proxy"** anytime inside the Android `PhoneTunnel` UI. When toggled off, all clients must authenticate with RFC 1929 / Basic Auth (`tunnel` + your token).

---

## Security Model

- **Authenticated Control & Upstream Tunnel:** A 128-bit random token (`~/.config/phonetunnel/token`, `chmod 600`) authenticates `/health`, SOCKS5 (RFC 1929), and HTTP proxy requests using constant-time comparison (`MessageDigest.isEqual`).
- **Loopback-Only Local Listeners:** macOS local SOCKS5 (`127.0.0.1:1080`) and HTTP (`127.0.0.1:8080`) bind strictly to loopback.
- **Least-Privilege macOS Helper:** The root VPN helper (`/usr/local/libexec/phonetunnel/vpn-ctl`) and core binary are owned by `root:wheel` (`0755`), and the optional `/etc/sudoers.d/phonetunnel` rule (validated via `visudo -cf`) permits passwordless execution **only** of `vpn-ctl` (`start`/`stop`/`status`).
- **Clean Teardown:** Stopping the tunnel deletes `/1` split routes, removes `scutil` virtual service entries, restores original DNS & proxy settings, and flushes `mDNSResponder`.

---

## License

Licensed under the [MIT License](LICENSE).
