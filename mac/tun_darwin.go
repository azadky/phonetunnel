package main

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/xjasonlyu/tun2socks/v2/engine"
)

type MacTunManager struct {
	mu          sync.Mutex
	active      bool
	ifaceName   string
	origDNS     map[string][]string
	dnsServices []string
	stopCh      chan struct{}
}

func pickFreeUtunName() string {
	ifaces, _ := net.Interfaces()
	used := map[string]bool{}
	for _, ifc := range ifaces {
		used[ifc.Name] = true
	}
	for i := 7; i < 64; i++ {
		name := fmt.Sprintf("utun%d", i)
		if !used[name] {
			return name
		}
	}
	return "utun9"
}

func StartMacTun(socksListenAddr string) (*MacTunManager, error) {
	utunName := pickFreeUtunName()
	mgr := &MacTunManager{
		ifaceName: utunName,
		origDNS:   map[string][]string{},
		stopCh:    make(chan struct{}),
	}

	// MTU 1280 matches cellular rmnet links and prevents fragmentation/blackholes.
	// UDPTimeout 15s keeps DNS/UDP sessions lean and avoids socket exhaustion over ADB.
	key := &engine.Key{
		MTU:        1280,
		Mark:       0,
		Proxy:      "socks5://" + socksListenAddr,
		Device:     "tun://" + utunName,
		LogLevel:   "warning",
		UDPTimeout: 15 * time.Second,
	}
	engine.Insert(key)
	engine.Start()

	var found bool
	for i := 0; i < 20; i++ {
		if _, err := net.InterfaceByName(utunName); err == nil {
			found = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !found {
		engine.Stop()
		return nil, fmt.Errorf("utun arayüzü oluşturulamadı (%s) — root/sudo yetkisi gerekiyor", utunName)
	}

	// IPv4-only utun: avoids IPv6 blackholes on IPv4-only mobile carriers.
	if out, err := exec.Command("ifconfig", utunName, "inet", "198.18.0.1", "198.18.0.2", "netmask", "255.254.0.0", "mtu", "1280", "up").CombinedOutput(); err != nil {
		engine.Stop()
		return nil, fmt.Errorf("ifconfig inet hatası: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	mgr.applyRoutes(utunName)
	mgr.registerScutilService(utunName)
	mgr.setTunnelDNS()
	flushMacDNS()

	mgr.active = true
	go mgr.watchdogLoop(utunName)

	log.Printf("[TUN] Tam sistem VPN tüneli aktif (%s, MTU=1280, IPv4 -> socks5://%s). Wi-Fi kapalıyken bile USB üzerinden tam DNS & trafik hazır.", utunName, socksListenAddr)
	return mgr, nil
}

func (m *MacTunManager) applyRoutes(utunName string) {
	// /1 split routes capture all public IPv4 traffic while preserving loopback (127/8)
	// and directly connected Hotspot/LAN subnets (e.g. 10.24.13.0/24 on en0).
	_ = exec.Command("route", "-n", "delete", "-net", "0.0.0.0/1").Run()
	_ = exec.Command("route", "-n", "delete", "-net", "128.0.0.0/1").Run()
	if out, err := exec.Command("route", "-n", "add", "-net", "0.0.0.0/1", "-interface", utunName).CombinedOutput(); err != nil {
		log.Printf("[TUN] 0/1 rota uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("route", "-n", "add", "-net", "128.0.0.0/1", "-interface", utunName).CombinedOutput(); err != nil {
		log.Printf("[TUN] 128/1 rota uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	// If Wi-Fi/Ethernet are OFF (USB-only mode), ensure a default route exists on utun
	// so Safari / Network.framework treat the Mac as online.
	if len(getPhysicalGateways()) == 0 {
		_ = exec.Command("route", "-n", "add", "-net", "default", "-interface", utunName).Run()
	}
}

// registerScutilService registers PhoneTunnel as an active IPv4 + DNS service in macOS
// SystemConfiguration so that macOS stays "online" with working DNS even when Wi-Fi is OFF
// and only the USB cable is connected!
func (m *MacTunManager) registerScutilService(utunName string) {
	script := fmt.Sprintf(`d.init
d.add Addresses * 198.18.0.1
d.add DestAddresses * 198.18.0.2
d.add SubnetMasks * 255.254.0.0
d.add InterfaceName %s
d.add Router 198.18.0.2
set State:/Network/Service/PhoneTunnel/IPv4
d.init
d.add ServerAddresses * 1.1.1.1 8.8.8.8
d.add SupplementalMatchDomains * ""
d.add SearchOrder # 1
set State:/Network/Service/PhoneTunnel/DNS
quit
`, utunName)
	cmd := exec.Command("scutil")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("[TUN] scutil kayıt uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
}

func (m *MacTunManager) removeScutilService() {
	script := `remove State:/Network/Service/PhoneTunnel/IPv4
remove State:/Network/Service/PhoneTunnel/DNS
quit
`
	cmd := exec.Command("scutil")
	cmd.Stdin = strings.NewReader(script)
	_ = cmd.Run()
}

func (m *MacTunManager) watchdogLoop(utunName string) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.mu.Lock()
			stillActive := m.active
			m.mu.Unlock()
			if !stillActive {
				return
			}
			// Ensure scutil DNS + IPv4 stay registered if macOS configd resets on Wi-Fi toggle
			out, err := exec.Command("scutil", "--dns").Output()
			if err != nil || !bytes.Contains(out, []byte("1.1.1.1")) {
				m.registerScutilService(utunName)
				flushMacDNS()
			}
			// Ensure /1 routes still point to our utun interface
			rtOut, err := exec.Command("route", "-n", "get", "1.1.1.1").Output()
			if err != nil || !bytes.Contains(rtOut, []byte("interface: "+utunName)) {
				m.applyRoutes(utunName)
			}
			// Keep a default route on utun ONLY when no physical Wi-Fi/Ethernet gateway exists (USB-only mode)
			if len(getPhysicalGateways()) == 0 {
				if defOut, err := exec.Command("route", "-n", "get", "default").Output(); err != nil || !bytes.Contains(defOut, []byte("interface: "+utunName)) {
					_ = exec.Command("route", "-n", "add", "-net", "default", "-interface", utunName).Run()
				}
			} else {
				_ = exec.Command("route", "-n", "delete", "-net", "default", "-interface", utunName).Run()
			}
		}
	}
}

func (m *MacTunManager) IsActive() (bool, string) {
	if m == nil {
		return false, ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active, m.ifaceName
}

func (m *MacTunManager) setTunnelDNS() {
	svcs := getActiveMacServices()
	m.dnsServices = svcs
	for _, svc := range svcs {
		out, err := exec.Command("networksetup", "-getdnsservers", svc).Output()
		if err == nil {
			text := strings.TrimSpace(string(out))
			if strings.Contains(text, "There aren't any DNS Servers") {
				m.origDNS[svc] = []string{"empty"}
			} else {
				lines := strings.Split(text, "\n")
				var clean []string
				for _, l := range lines {
					if t := strings.TrimSpace(l); t != "" {
						clean = append(clean, t)
					}
				}
				if len(clean) == 0 {
					clean = []string{"empty"}
				}
				m.origDNS[svc] = clean
			}
		}
		_ = exec.Command("networksetup", "-setdnsservers", svc, "1.1.1.1", "8.8.8.8").Run()
	}
}

func flushMacDNS() {
	_ = exec.Command("dscacheutil", "-flushcache").Run()
	_ = exec.Command("killall", "-HUP", "mDNSResponder").Run()
}

func (m *MacTunManager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return
	}
	m.active = false
	utun := m.ifaceName
	close(m.stopCh)
	m.mu.Unlock()

	_ = exec.Command("route", "-n", "delete", "-net", "0.0.0.0/1", "-interface", utun).Run()
	_ = exec.Command("route", "-n", "delete", "-net", "128.0.0.0/1", "-interface", utun).Run()
	_ = exec.Command("route", "-n", "delete", "-net", "default", "-interface", utun).Run()
	m.removeScutilService()

	for _, svc := range m.dnsServices {
		orig := m.origDNS[svc]
		if len(orig) == 0 {
			orig = []string{"empty"}
		}
		args := append([]string{"-setdnsservers", svc}, orig...)
		_ = exec.Command("networksetup", args...).Run()
	}
	flushMacDNS()

	engine.Stop()
	log.Printf("[TUN] Tam sistem VPN tüneli (%s) kapatıldı, rotalar ve DNS eski haline döndürüldü.", utun)
}
