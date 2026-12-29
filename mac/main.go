package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

func defaultTokenPath() string {
	home, _ := os.UserHomeDir()
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		home = filepath.Join("/Users", sudoUser)
	}
	return filepath.Join(home, ".config", "phonetunnel", "token")
}

func loadOrCreateToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if tok != "" {
			return tok, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(raw)
	if err := os.WriteFile(path, []byte(tok+"\n"), 0600); err != nil {
		return "", err
	}
	return tok, nil
}

func runStatus(httpListen string) {
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}
	resp, err := client.Get("http://" + httpListen + "/status")
	if err != nil {
		fmt.Fprintf(os.Stderr, "PhoneTunnel çalışmıyor (%s): %v\n", httpListen, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Println(string(body))
}

func main() {
	log.SetFlags(log.Ltime | log.Lmsgprefix)

	if len(os.Args) > 1 && os.Args[1] == "status" {
		addr := "127.0.0.1:8080"
		if len(os.Args) > 2 {
			addr = os.Args[2]
		}
		runStatus(addr)
		return
	}

	mode := flag.String("mode", "auto", "Bağlantı modu: auto (önce USB, sonra Hotspot), usb veya hotspot")
	tunMode := flag.Bool("tun", false, "Tam sistem VPN/TUN modu (tüm uygulamalar TCP+UDP+DNS, sudo gerekir)")
	killSwitch := flag.Bool("kill-switch", false, "Telefon koptuğunda normal Wi-Fi'ye düşmeyi engelle (varsayılan: kapalı / otomatik çöz)")
	sysProxy := flag.Bool("system-proxy", true, "macOS Sistem Proxy ayarlarını otomatik yönet (TUN modunda kapalı önerilir)")
	socksListen := flag.String("socks-listen", "127.0.0.1:1080", "Yerel SOCKS5 dinleme adresi")
	httpListen := flag.String("http-listen", "127.0.0.1:8080", "Yerel HTTP/HTTPS proxy dinleme adresi")
	serial := flag.String("serial", "", "Belirli bir Android cihaz seri numarası (boş = ilk bağlı cihaz)")
	hotspotHost := flag.String("hotspot-host", "", "Manuel Hotspot IP adresi (boş = otomatik ağ geçidi algılama)")
	tokenFile := flag.String("token-file", defaultTokenPath(), "Paylaşılan kimlik doğrulama token dosyası")
	adbPath := flag.String("adb", "", "adb ikili dosya yolu (boş = otomatik)")
	adbHome := flag.String("adb-home", "", "ADB anahtarları için kullanıcı HOME dizini (root/LaunchDaemon için)")
	adbUser := flag.String("adb-user", "", "ADB çalıştırılacak macOS kullanıcı adı (root/LaunchDaemon için)")
	flag.Parse()

	// Register signal handler FIRST so SIGTERM during startup always triggers clean teardown!
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	token, err := loadOrCreateToken(*tokenFile)
	if err != nil {
		log.Fatalf("Token okunamadı/oluşturulamadı (%s): %v", *tokenFile, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upstream := NewUpstreamManager(*mode, *serial, *hotspotHost, *adbPath, *adbHome, *adbUser, token)

	// Bind local SOCKS5 & HTTP FIRST (non-blocking) so /status is immediately available on boot!
	socksSrv := NewLocalSocks5Server(*socksListen, upstream)
	if err := socksSrv.Start(ctx); err != nil {
		log.Fatalf("SOCKS5 başlatılamadı: %v", err)
	}

	var tunPtr atomic.Pointer[MacTunManager]
	httpSrv := NewLocalHTTPServer(*httpListen, upstream, socksSrv, func() (bool, string, bool) {
		tm := tunPtr.Load()
		on, ifc := tm.IsActive()
		return on, ifc, tm.RoutesAttached()
	})
	if err := httpSrv.Start(ctx); err != nil {
		log.Fatalf("HTTP proxy başlatılamadı: %v", err)
	}

	// Start async upstream discovery now that local listeners are bound
	upstream.Start(ctx)

	var sysProxyMgr *SysProxyManager
	if *tunMode {
		if os.Geteuid() != 0 {
			log.Fatalf("--tun modu için root yetkisi gerekir. Lütfen `sudo` ile çalıştırın.")
		}
		// Give initial probe up to 3s to find an already-connected phone before creating utun
		waitDeadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(waitDeadline) {
			if upstream.Active().Mode != ModeNone {
				break
			}
			select {
			case sig := <-sigCh:
				log.Printf("[SHUTDOWN] Başlangıçta sinyal alındı (%v), çıkılıyor.", sig)
				cancel()
				return
			case <-time.After(200 * time.Millisecond):
			}
		}

		tm, err := StartMacTun(*socksListen, upstream, *killSwitch)
		if err != nil {
			log.Fatalf("TUN başlatılamadı: %v", err)
		}
		tunPtr.Store(tm)
		upstream.SetOnModeChange(func(newMode TunnelMode) {
			tm.OnUpstreamChange(newMode)
		})
	} else if *sysProxy {
		hh, hp, _ := net.SplitHostPort(*httpListen)
		sh, sp, _ := net.SplitHostPort(*socksListen)
		sysProxyMgr = EnableMacSystemProxy(hh, hp, sh, sp)
	}

	log.Printf("[READY] PhoneTunnel v1.2.0 Mac yöneticisi sürekli çalışıyor (mode=%s, tun=%v, killSwitch=%v).", *mode, *tunMode, *killSwitch)

	sig := <-sigCh
	log.Printf("[SHUTDOWN] Sinyal alındı (%v), temiz kapatılıyor...", sig)

	if tm := tunPtr.Load(); tm != nil {
		tm.Stop()
	}
	if sysProxyMgr != nil {
		sysProxyMgr.Restore()
	}
	cancel()
	time.Sleep(150 * time.Millisecond)
}
