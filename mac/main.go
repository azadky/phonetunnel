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
	client := &http.Client{Timeout: 3 * time.Second}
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
	sysProxy := flag.Bool("system-proxy", true, "macOS Sistem Proxy ayarlarını otomatik yönet (TUN modunda kapalı önerilir)")
	socksListen := flag.String("socks-listen", "127.0.0.1:1080", "Yerel SOCKS5 dinleme adresi")
	httpListen := flag.String("http-listen", "127.0.0.1:8080", "Yerel HTTP/HTTPS proxy dinleme adresi")
	serial := flag.String("serial", "", "Belirli bir Android cihaz seri numarası (boş = ilk bağlı cihaz)")
	hotspotHost := flag.String("hotspot-host", "", "Manuel Hotspot IP adresi (boş = otomatik ağ geçidi algılama)")
	tokenFile := flag.String("token-file", defaultTokenPath(), "Paylaşılan kimlik doğrulama token dosyası")
	adbPath := flag.String("adb", "", "adb ikili dosya yolu (boş = otomatik)")
	adbHome := flag.String("adb-home", "", "ADB anahtarları için kullanıcı HOME dizini (root/LaunchDaemon için)")
	flag.Parse()

	token, err := loadOrCreateToken(*tokenFile)
	if err != nil {
		log.Fatalf("Token okunamadı/oluşturulamadı (%s): %v", *tokenFile, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	upstream := NewUpstreamManager(*mode, *serial, *hotspotHost, *adbPath, *adbHome, token)
	upstream.Start(ctx)

	socksSrv := NewLocalSocks5Server(*socksListen, upstream)
	if err := socksSrv.Start(ctx); err != nil {
		log.Fatalf("SOCKS5 başlatılamadı: %v", err)
	}

	var tunMgr *MacTunManager
	httpSrv := NewLocalHTTPServer(*httpListen, upstream, socksSrv, func() (bool, string) {
		return tunMgr.IsActive()
	})
	if err := httpSrv.Start(ctx); err != nil {
		log.Fatalf("HTTP proxy başlatılamadı: %v", err)
	}

	var sysProxyMgr *SysProxyManager
	if *tunMode {
		if os.Geteuid() != 0 {
			log.Fatalf("--tun modu için root yetkisi gerekir. Lütfen `sudo` ile çalıştırın.")
		}
		// Wait up to 6 seconds for an initial upstream before switching system routes
		for i := 0; i < 12; i++ {
			if upstream.Active().Mode != ModeNone {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		var err error
		tunMgr, err = StartMacTun(*socksListen)
		if err != nil {
			log.Fatalf("TUN başlatılamadı: %v", err)
		}
	} else if *sysProxy {
		hh, hp, _ := net.SplitHostPort(*httpListen)
		sh, sp, _ := net.SplitHostPort(*socksListen)
		sysProxyMgr = EnableMacSystemProxy(hh, hp, sh, sp)
	}

	log.Printf("[READY] PhoneTunnel Mac yöneticisi sürekli çalışıyor (mode=%s, tun=%v). Durdurmak için Ctrl+C.", *mode, *tunMode)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	sig := <-sigCh
	log.Printf("[SHUTDOWN] Sinyal alındı (%v), temiz kapatılıyor...", sig)

	if tunMgr != nil {
		tunMgr.Stop()
	}
	if sysProxyMgr != nil {
		sysProxyMgr.Restore()
	}
	cancel()
	time.Sleep(200 * time.Millisecond)
}
