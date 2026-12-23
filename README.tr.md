<div align="center">

# PhoneTunnel

**Android Üzerinden macOS için Sürekli USB ve Hotspot İnternet Tüneli**

macOS'taki tüm internet trafiğini (TCP, UDP ve DNS) — ve Hotspot'unuza bağlı diğer telefonları — otomatik **USB ↔ Hotspot geçişiyle** doğrudan Android telefonunuzun kendi ağ yığını üzerinden internete çıkarın.

[![Platform](https://img.shields.io/badge/macOS-13%2B%20(Apple%20Silicon%20%2F%20Intel)-000000?logo=apple&logoColor=white)](#hızlı-başlangıç)
[![Android](https://img.shields.io/badge/Android-8.0%2B%20(API%2026%2B)-3DDC84?logo=android&logoColor=white)](#mimari)
[![Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](#mimari)
[![Swift](https://img.shields.io/badge/Swift-Yerel%20macOS%20Uygulaması-F05138?logo=swift&logoColor=white)](#hızlı-başlangıç)
[![License: MIT](https://img.shields.io/badge/License-MIT-00D4AA.svg)](LICENSE)

[English](README.md) · **Türkçe**

</div>

---

## Neden PhoneTunnel?

Standart USB tethering veya mobil Hotspot paylaşımları sık sık kopabilir, Wi-Fi kapatıldığında DNS kaybedebilir, proxy ayarını tanımayan masaüstü uygulamaları kapsam dışı bırakabilir ya da telefonun kendi soketlerinden farklı davranabilir.

**PhoneTunnel**, root gerektirmeyen iki parçalı hafif bir mimariyle bu sorunları çözer:

1. **Android Uygulaması (`PhoneTunnel.apk`)** — Kalıcı bir Android Ön Plan Servisi (`specialUse`) olarak çalışır; tüm TCP, UDP ve DNS bağlantılarını doğrudan telefonun kendi ağ arayüzü üzerinden açar.
2. **macOS Servisi + Yerel Menü Çubuğu Uygulaması (`PhoneTunnel.app`)** — Sabit yerel portlar (`127.0.0.1:1080` SOCKS5 ve `127.0.0.1:8080` HTTP) ile isteğe bağlı **Tam Sistem VPN (`utun` + `tun2socks`)** modu sunar. Kabloyu taktığınızda **USB (`adb forward`)**, çıkardığınızda ise 1–2 saniye içinde otomatik **Hotspot** hattına kesintisiz geçiş yapar.

---

## Öne Çıkan Özellikler

- **Otomatik USB ↔ Hotspot Geçişi:** USB kablosu takılıyken en yüksek hız için `adb forward` kullanır; kablo çıkarıldığında otomatik olarak Hotspot'a, tekrar takıldığında USB'ye döner.
- **Tam Sistem macOS VPN Modu (`--tun`):** `tun2socks` (`utun`, `MTU 1280`, saf IPv4) ile tarayıcılar, Terminal, `curl`, `git`, SSH ve arka plan servisleri dahil **Mac'teki tüm uygulamaları** telefon üzerinden geçirir.
- **Wi-Fi Kapalıyken Sadece USB ile Çalışma:** `scutil` üzerinden kendi `State:/Network/Service/PhoneTunnel` IPv4 ve DNS (`1.1.1.1` / `8.8.8.8`) servisini kaydeder; Wi-Fi tamamen kapalı olsa bile macOS çevrimiçi kalır.
- **USB Üzerinden Tam UDP ve DNS (Özel UDP-over-TCP `0xF3`):** `adb forward` yalnızca TCP desteklediği için UDP paketleri (DNS dahil) kimlik doğrulamalı SOCKS5 `0xF3` akışı içinde taşınır; QUIC (`UDP/443`) filtrelenerek tarayıcıların kararlı HTTP/2 TCP kullanması sağlanır.
- **4 Katmanlı Hotspot Ağ Geçidi Algılama:** `utun` aktifken bile macOS DHCP (`ipconfig getoption en0 router`), `scutil`, yönlendirme tablosu ve disk önbelleği (`~/.config/phonetunnel/last_hotspot`) ile telefonun Hotspot IP'sini anında bulur.
- **Yerel macOS Masaüstü & Menü Çubuğu Uygulaması (`PhoneTunnel.app`):** Koyu temalı kontrol penceresi, üst menü çubuğu durum göstergesi (`● PT USB` / `● PT Wi-Fi` / `● PT VPN`), ilk onaydan sonra şifresiz tek tıkla VPN Başlat/Durdur ve canlı IP/trafik takibi.
- **Hotspot'a Bağlı Diğer Telefonlarla Paylaşım:** Hotspot'unuza bağlanan diğer Android veya iOS cihazlar hiçbir uygulama kurmadan yalnızca Wi-Fi Proxy (`<Hotspot IP>:10809`) girerek aynı tünelden internete çıkabilir.
- **7/24 Sürekli Çalışma:** Android `FOREGROUND_SERVICE_SPECIAL_USE`, `WakeLock`/`WifiLock`, Doze pil muafiyeti, `BOOT_COMPLETED` açılışta başlatma, sınırlı `ThreadPoolExecutor` ve macOS `LaunchDaemon`/`LaunchAgent` desteği.

---

## Mimari

```mermaid
flowchart TB
    subgraph MAC["macOS Bilgisayar"]
        APPS["Tüm macOS Uygulamaları<br/>(Tarayıcılar, Terminal, CLI, Sistem)"]
        UTUN["Tam Sistem VPN (utun + tun2socks)<br/>MTU 1280 · IPv4 · scutil DNS"]
        MUX["phonetunnel Çekirdek Servisi<br/>Yerel SOCKS5 :1080 (TCP+UDP) · HTTP :8080<br/>Otomatik İzleyici (USB ↔ Hotspot)"]
        UI["PhoneTunnel.app<br/>Yerel Swift Kontrol Penceresi & Menü Çubuğu"]

        APPS --> UTUN
        UTUN --> MUX
        APPS -. "veya Sistem Proxy modu (sudo gerekmez)" .-> MUX
        UI -. "durum / kontrol" .-> MUX
    end

    subgraph ANDROID["Android Telefon (PhoneTunnel.apk)"]
        SVC["Ön Plan Servisi (specialUse)<br/>SOCKS5 + UoT 0xF3 (:10808)<br/>HTTP/HTTPS CONNECT + /health (:10809)"]
        NET["Telefonun Kendi Ağ Yığını<br/>(Mobil Veri / Wi-Fi)"]
        SVC --> NET
    end

    OTHER["Hotspot'taki Diğer Telefonlar<br/>(Wi-Fi Proxy :10809)"]

    MUX -- "Öncelik 1: USB (adb forward, token korumalı)" --> SVC
    MUX -- "Öncelik 2: Hotspot Wi-Fi (token korumalı)" --> SVC
    OTHER -- "Hotspot Yerel Proxy" --> SVC
    NET --> INET(("İnternet<br/>(Telefonun Çıkış IP'si)"))
```

---

## Hızlı Başlangıç

### 1. Android Uygulamasını Kurun
Android telefonunuzu USB Hata Ayıklama açık şekilde Mac'e bağlayın ve çalıştırın:
```bash
git clone https://github.com/azadky/phonetunnel.git
cd phonetunnel
./scripts/install-android.sh --rebuild
```
Bu betik `PhoneTunnel.apk` dosyasını derleyip kurar, bildirim iznini ve pil muafiyetini tanımlar, `~/.config/phonetunnel/token` güvenlik anahtarını oluşturur ve ön plan servisini başlatır.

### 2. Mac Çekirdeğini ve Uygulamasını Derleyin
```bash
(cd mac && go mod tidy && go build -o phonetunnel .)
./mac-app/build-app.sh
cp -R mac/PhoneTunnel.app /Applications/PhoneTunnel.app
open /Applications/PhoneTunnel.app
```
- Uygulama açıldığında **Sistem Proxy** modunu şifresiz olarak hemen etkinleştirir.
- Penceredeki **"Tam Sistem VPN Başlat"** butonuna bir kez tıklayıp macOS şifrenizi onayladığınızda kalıcı `LaunchDaemon` kurulur ve sonrasında şifresiz tek tıkla çalışır.

### Terminal (CLI) Komutları
```bash
# Tam sistem VPN (tüm uygulamalar, TCP + UDP + DNS)
sudo ./scripts/start-vpn.sh

# Yalnızca Sistem Proxy (sudo gerekmez)
./scripts/start-proxy.sh

# Canlı durum ve çıkış IP kontrolü
./scripts/status.sh

# Servisleri kaldır ve ağ ayarlarını eski haline döndür
./scripts/uninstall-service.sh
```

---

## Diğer Telefonları Hotspot Üzerinden Bağlama

Başka bir Android veya iPhone cihazını telefonunuzun Hotspot'una bağladıktan sonra:
1. **Ayarlar → Wi-Fi** üzerinden Hotspot ağ ayarlarına girin.
2. **Proxy → Manuel** seçin:
   - **Sunucu:** Telefonunuzdaki `PhoneTunnel` ekranında görünen Hotspot IP'si (ör. `10.24.13.136`).
   - **Port:** `10809`
3. Kaydettiğiniz anda diğer telefon da aynı tünel üzerinden internete çıkar.

---

## Lisans

[MIT Lisansı](LICENSE) ile lisanslanmıştır.
