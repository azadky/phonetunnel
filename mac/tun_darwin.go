package main

import (
	"bytes"
	"context"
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
	mu             sync.Mutex
	engineRunning  bool
	routesAttached bool
	killSwitch     bool
	ifaceName      string
	offlineSince   time.Time
	upstream       *UpstreamManager
	stopCh         chan struct{}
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

func runCmdTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func runScutilScript(script string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/scutil")
	cmd.Stdin = strings.NewReader(script)
	return cmd.CombinedOutput()
}

// StartMacTun creates the utun interface and starts tun2socks.
// Unless killSwitch is true, routes are attached automatically once an upstream phone connects
// and cleanly detached if the phone stays offline >10s while normal Wi-Fi is available.
func StartMacTun(socksListenAddr string, upstream *UpstreamManager, killSwitch bool) (*MacTunManager, error) {
	utunName := pickFreeUtunName()
	mgr := &MacTunManager{
		ifaceName:  utunName,
		killSwitch: killSwitch,
		upstream:   upstream,
		stopCh:     make(chan struct{}),
	}

	// MTU 1280 matches cellular rmnet links; LogLevel=error avoids 4MB/day warn spam;
	// UDPTimeout 30s keeps online games (Rise of Kingdoms, etc.) responsive while lazy UoT avoids bloat.
	key := &engine.Key{
		MTU:        1280,
		Mark:       0,
		Proxy:      "socks5://" + socksListenAddr,
		Device:     "tun://" + utunName,
		LogLevel:   "error",
		UDPTimeout: 30 * time.Second,
	}
	engine.Insert(key)
	engine.Start()

	var found bool
	for i := 0; i < 25; i++ {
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

	if err := mgr.configureUtunIPv4(utunName); err != nil {
		engine.Stop()
		return nil, err
	}

	mgr.engineRunning = true

	// Attach immediately if upstream is already ready OR kill-switch is explicitly requested
	if upstream.Active().Mode != ModeNone || killSwitch {
		mgr.AttachRoutes()
	} else {
		log.Printf("[TUN] %s hazır; telefon (USB/Hotspot) bağlandığında sistem rotaları otomatik devreye girecek.", utunName)
	}

	go mgr.watchdogLoop(utunName)
	return mgr, nil
}

func (m *MacTunManager) configureUtunIPv4(utunName string) error {
	out, err := runCmdTimeout(4*time.Second, "/sbin/ifconfig", utunName, "inet", "198.18.0.1", "198.18.0.2", "netmask", "255.254.0.0", "mtu", "1280", "up")
	if err != nil {
		return fmt.Errorf("ifconfig inet hatası: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *MacTunManager) OnUpstreamChange(mode TunnelMode) {
	if m == nil {
		return
	}
	if mode != ModeNone {
		m.mu.Lock()
		m.offlineSince = time.Time{}
		m.mu.Unlock()
		m.AttachRoutes()
	} else {
		m.mu.Lock()
		if m.offlineSince.IsZero() {
			m.offlineSince = time.Now()
		}
		m.mu.Unlock()
	}
}

func (m *MacTunManager) AttachRoutes() {
	m.mu.Lock()
	if !m.engineRunning || m.routesAttached {
		m.mu.Unlock()
		return
	}
	utunName := m.ifaceName
	m.routesAttached = true
	m.mu.Unlock()

	_ = m.configureUtunIPv4(utunName)
	m.applyRoutes(utunName)
	m.registerScutilDNS(utunName, !hasPhysicalGateway())
	flushMacDNS()
	log.Printf("[TUN] Sistem VPN rotaları AKTİF (%s, MTU=1280, IPv4). Tüm trafik telefona yönlendirildi.", utunName)
}

func (m *MacTunManager) DetachRoutes() {
	m.mu.Lock()
	if !m.routesAttached {
		m.mu.Unlock()
		return
	}
	utunName := m.ifaceName
	m.routesAttached = false
	m.mu.Unlock()

	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "0.0.0.0/1", "-interface", utunName)
	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "128.0.0.0/1", "-interface", utunName)
	deleteUtunDefaultRoute(utunName)
	m.removeScutilService()
	flushMacDNS()
	log.Printf("[TUN] Telefon çevrimdışı — normal Wi-Fi'nin kilitlenmemesi için sistem rotaları geçici olarak çözüldü.")
}

func (m *MacTunManager) applyRoutes(utunName string) {
	// /1 split routes capture all public IPv4 traffic while preserving loopback (127/8)
	// and directly connected Hotspot/LAN subnets (e.g. 10.140.223.0/24 on en0).
	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "0.0.0.0/1")
	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "128.0.0.0/1")
	if out, err := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "add", "-net", "0.0.0.0/1", "-interface", utunName); err != nil {
		log.Printf("[TUN] 0/1 rota uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "add", "-net", "128.0.0.0/1", "-interface", utunName); err != nil {
		log.Printf("[TUN] 128/1 rota uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	// ONLY add an unscoped default route on utun when Wi-Fi/Ethernet are OFF (USB-only mode),
	// so we NEVER destroy or fight en0's real default route!
	if !hasPhysicalGateway() {
		_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "add", "-net", "default", "-interface", utunName)
	} else {
		deleteUtunDefaultRoute(utunName)
	}
}

// deleteUtunDefaultRoute deletes the unscoped default route ONLY IF it currently belongs to utunName.
// Fixes macOS/BSD bug where `route delete default -interface utun7` ignores -interface and deletes en0's default!
func deleteUtunDefaultRoute(utunName string) {
	out, err := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "get", "default")
	if err != nil {
		return
	}
	if bytes.Contains(out, []byte("interface: "+utunName+"\n")) || bytes.HasSuffix(bytes.TrimSpace(out), []byte("interface: "+utunName)) {
		_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "default")
	}
}

// registerScutilDNS registers ephemeral DNS (and IPv4 service ONLY in USB-only Wi-Fi-OFF mode)
// inside macOS configd RAM. Never mutates persistent networksetup Wi-Fi DNS!
func (m *MacTunManager) registerScutilDNS(utunName string, usbOnly bool) {
	var sb strings.Builder
	sb.WriteString("d.init\n")
	sb.WriteString("d.add ServerAddresses * 1.1.1.1 8.8.8.8\n")
	sb.WriteString("d.add SupplementalMatchDomains * \"\"\n")
	sb.WriteString("d.add SearchOrder # 1\n")
	sb.WriteString("set State:/Network/Service/PhoneTunnel/DNS\n")
	if usbOnly {
		sb.WriteString("d.init\n")
		sb.WriteString("d.add Addresses * 198.18.0.1\n")
		sb.WriteString("d.add DestAddresses * 198.18.0.2\n")
		sb.WriteString("d.add SubnetMasks * 255.254.0.0\n")
		sb.WriteString(fmt.Sprintf("d.add InterfaceName %s\n", utunName))
		sb.WriteString("d.add Router 198.18.0.2\n")
		sb.WriteString("set State:/Network/Service/PhoneTunnel/IPv4\n")
	} else {
		sb.WriteString("remove State:/Network/Service/PhoneTunnel/IPv4\n")
	}
	sb.WriteString("quit\n")
	if out, err := runScutilScript(sb.String()); err != nil {
		log.Printf("[TUN] scutil kayıt uyarısı: %v (%s)", err, strings.TrimSpace(string(out)))
	}
}

func (m *MacTunManager) removeScutilService() {
	_, _ = runScutilScript("remove State:/Network/Service/PhoneTunnel/IPv4\nremove State:/Network/Service/PhoneTunnel/DNS\nquit\n")
}

func (m *MacTunManager) hasScutilPhoneTunnelDNS() bool {
	out, err := runScutilScript("show State:/Network/Service/PhoneTunnel/DNS\nquit\n")
	if err != nil {
		return false
	}
	return bytes.Contains(out, []byte("1.1.1.1"))
}

func (m *MacTunManager) watchdogLoop(utunName string) {
	ticker := time.NewTicker(8 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.mu.Lock()
			running := m.engineRunning
			attached := m.routesAttached
			ks := m.killSwitch
			offSince := m.offlineSince
			m.mu.Unlock()
			if !running {
				return
			}

			mode := m.upstream.Active().Mode
			if mode == ModeNone {
				if attached && !ks && hasPhysicalGateway() {
					if offSince.IsZero() {
						m.mu.Lock()
						m.offlineSince = time.Now()
						m.mu.Unlock()
					} else if time.Since(offSince) >= 10*time.Second {
						m.DetachRoutes()
					}
				}
				continue
			}

			// Upstream is active -> ensure routes are attached!
			if !attached {
				m.AttachRoutes()
				continue
			}

			// Verify utun interface is still UP after sleep/wake
			if ifc, err := net.InterfaceByName(utunName); err != nil || ifc.Flags&net.FlagUp == 0 {
				_ = m.configureUtunIPv4(utunName)
			}

			// Verify BOTH 0.0.0.0/1 and 128.0.0.0/1 routes point to utunName
			rt1, err1 := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "get", "1.1.1.1")
			rt2, err2 := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "get", "128.0.0.1")
			if err1 != nil || !bytes.Contains(rt1, []byte("interface: "+utunName)) ||
				err2 != nil || !bytes.Contains(rt2, []byte("interface: "+utunName)) {
				m.applyRoutes(utunName)
			}

			// Verify ephemeral scutil DNS exists (and USB-only IPv4 state matches physical gateway state)
			usbOnly := !hasPhysicalGateway()
			if !m.hasScutilPhoneTunnelDNS() {
				m.registerScutilDNS(utunName, usbOnly)
				flushMacDNS()
			} else if usbOnly {
				// Ensure unscoped default exists in USB-only mode
				if defOut, err := runCmdTimeout(3*time.Second, "/sbin/route", "-n", "get", "default"); err != nil || !bytes.Contains(defOut, []byte("interface: "+utunName)) {
					m.registerScutilDNS(utunName, true)
					_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "add", "-net", "default", "-interface", utunName)
				}
			} else {
				deleteUtunDefaultRoute(utunName)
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
	return m.engineRunning, m.ifaceName
}

func (m *MacTunManager) RoutesAttached() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.routesAttached
}

func flushMacDNS() {
	_, _ = runCmdTimeout(3*time.Second, "/usr/bin/dscacheutil", "-flushcache")
	_, _ = runCmdTimeout(3*time.Second, "/usr/bin/killall", "-HUP", "mDNSResponder")
}

func (m *MacTunManager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.engineRunning {
		m.mu.Unlock()
		return
	}
	m.engineRunning = false
	utun := m.ifaceName
	m.routesAttached = false
	close(m.stopCh)
	m.mu.Unlock()

	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "0.0.0.0/1", "-interface", utun)
	_, _ = runCmdTimeout(3*time.Second, "/sbin/route", "-n", "delete", "-net", "128.0.0.0/1", "-interface", utun)
	deleteUtunDefaultRoute(utun)
	m.removeScutilService()
	flushMacDNS()

	engine.Stop()
	log.Printf("[TUN] Tam sistem VPN tüneli (%s) kapatıldı, rotalar ve DNS temizce geri yüklendi.", utun)
}
