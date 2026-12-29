package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const darwinIPBoundIF = 25 // IP_BOUND_IF on macOS/Darwin

type TunnelMode string

const (
	ModeNone    TunnelMode = "none"
	ModeUSB     TunnelMode = "usb"
	ModeHotspot TunnelMode = "hotspot"
)

type PhysicalGateway struct {
	IP         string
	IfaceName  string
	IfaceIndex int
	Subnet     *net.IPNet
}

type UpstreamTarget struct {
	Mode       TunnelMode `json:"mode"`
	SocksAddr  string     `json:"socks_addr"`
	HTTPAddr   string     `json:"http_addr"`
	Serial     string     `json:"usb_serial,omitempty"`
	HotspotIP  string     `json:"hotspot_ip,omitempty"`
	IfaceName  string     `json:"iface_name,omitempty"`
	IfaceIndex int        `json:"-"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

type DiagnosticInfo struct {
	LastUSBErr     string `json:"last_usb_err,omitempty"`
	LastHotspotIP  string `json:"last_hotspot_ip,omitempty"`
	LastHotspotErr string `json:"last_hotspot_err,omitempty"`
	Summary        string `json:"summary,omitempty"`
}

type PhoneHealth struct {
	Status     string   `json:"status"`
	ActiveTCP  int      `json:"active_tcp"`
	ActiveUDP  int      `json:"active_udp"`
	TotalConns int64    `json:"total_conns"`
	BytesTx    int64    `json:"bytes_tx"`
	BytesRx    int64    `json:"bytes_rx"`
	UptimeSec  int64    `json:"uptime_sec"`
	IPs        []string `json:"ips"`
}

type UpstreamManager struct {
	prefMode    string // auto, usb, hotspot
	serial      string
	hotspotHost string
	adbPath     string
	adbHome     string
	adbUser     string
	token       string
	usbSocks    int
	usbHTTP     int

	mu               sync.RWMutex
	active           UpstreamTarget
	lastHealth       *PhoneHealth
	diag             DiagnosticInfo
	genCtx           context.Context
	genCancel        context.CancelFunc
	knownHotspots    []string
	lastSavedHotspot string
	lastHotspotFile  string

	usbFailStreak    int
	usbOkStreak      int
	noneFailStreak   int
	lastADBStartTime time.Time
	lastUSBCheck     time.Time

	fastProbeCh  chan struct{}
	modeNotifyCh chan TunnelMode
	onModeChange func(TunnelMode)
}

func NewUpstreamManager(prefMode, serial, hotspotHost, adbPath, adbHome, adbUser, token string) *UpstreamManager {
	if adbPath == "" {
		adbPath = findADB(adbHome)
	}
	if adbHome == "" {
		adbHome, _ = os.UserHomeDir()
		if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
			adbHome = filepath.Join("/Users", sudoUser)
		}
	}
	if adbUser == "" {
		if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
			adbUser = sudoUser
		} else if strings.HasPrefix(adbHome, "/Users/") {
			parts := strings.Split(strings.TrimPrefix(adbHome, "/Users/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				adbUser = parts[0]
			}
		}
	}

	var lastFile string
	if os.Geteuid() == 0 {
		lastFile = "/var/run/phonetunnel/last_hotspot"
	} else {
		lastFile = filepath.Join(adbHome, ".config", "phonetunnel", "last_hotspot")
	}

	genCtx, genCancel := context.WithCancel(context.Background())
	m := &UpstreamManager{
		prefMode:        strings.ToLower(prefMode),
		serial:          serial,
		hotspotHost:     hotspotHost,
		adbPath:         adbPath,
		adbHome:         adbHome,
		adbUser:         adbUser,
		token:           token,
		usbSocks:        10808,
		usbHTTP:         10809,
		lastHotspotFile: lastFile,
		genCtx:          genCtx,
		genCancel:       genCancel,
		fastProbeCh:     make(chan struct{}, 1),
		modeNotifyCh:    make(chan TunnelMode, 1),
		active: UpstreamTarget{
			Mode: ModeNone,
		},
	}
	// Seed last known hotspot IP (only probed if it matches an active physical subnet!)
	for _, path := range []string{lastFile, filepath.Join(adbHome, ".config", "phonetunnel", "last_hotspot")} {
		if b, err := os.ReadFile(path); err == nil {
			if ip := strings.TrimSpace(string(b)); net.ParseIP(ip) != nil {
				m.knownHotspots = append(m.knownHotspots, ip)
				m.lastSavedHotspot = ip
				break
			}
		}
	}
	return m
}

func (m *UpstreamManager) SetOnModeChange(fn func(TunnelMode)) {
	m.mu.Lock()
	m.onModeChange = fn
	m.mu.Unlock()
}

func findADB(adbHome string) string {
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	home := adbHome
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	candidates := []string{
		filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb"),
		"/opt/homebrew/bin/adb",
		"/usr/local/bin/adb",
	}
	if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
		candidates = append([]string{
			filepath.Join("/Users", sudoUser, "Library", "Android", "sdk", "platform-tools", "adb"),
		}, candidates...)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return "adb"
}

// Start launches the non-blocking probe loop + serialized mode-change notifier.
func (m *UpstreamManager) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case mode := <-m.modeNotifyCh:
				m.mu.RLock()
				cb := m.onModeChange
				m.mu.RUnlock()
				if cb != nil {
					cb(mode)
				}
			}
		}
	}()
	go func() {
		m.probeOnce(ctx)
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.fastProbeCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				m.probeOnce(ctx)
				timer.Reset(3 * time.Second)
			case <-timer.C:
				m.probeOnce(ctx)
				timer.Reset(3 * time.Second)
			}
		}
	}()
}

func (m *UpstreamManager) NotifyDialFailure() {
	select {
	case m.fastProbeCh <- struct{}{}:
	default:
	}
}

func (m *UpstreamManager) Active() UpstreamTarget {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active
}

func (m *UpstreamManager) GenContext() context.Context {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.genCtx
}

func (m *UpstreamManager) LastHealth() *PhoneHealth {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.lastHealth == nil {
		return nil
	}
	cp := *m.lastHealth
	return &cp
}

func (m *UpstreamManager) Diagnostic() DiagnosticInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.diag
}

func (m *UpstreamManager) BasicAuthHeader() string {
	cred := "tunnel:" + m.token
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(cred))
}

func newBoundDialer(ifaceIndex int, timeout time.Duration) *net.Dialer {
	d := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 20 * time.Second,
	}
	if ifaceIndex > 0 {
		d.Control = func(network, address string, c syscall.RawConn) error {
			var sockErr error
			if err := c.Control(func(fd uintptr) {
				sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, darwinIPBoundIF, ifaceIndex)
			}); err != nil {
				return err
			}
			return sockErr
		}
	}
	return d
}

func (m *UpstreamManager) probeOnce(ctx context.Context) {
	cur := m.Active()

	// FAST-PATH 1: If USB is already active, check 127.0.0.1:10809/health directly (zero adb fork!)
	if cur.Mode == ModeUSB && (m.prefMode == "auto" || m.prefMode == "usb") {
		if health, err := m.checkHealth(ctx, cur.HTTPAddr, 0); err == nil {
			m.mu.Lock()
			m.usbFailStreak = 0
			m.noneFailStreak = 0
			m.diag.LastUSBErr = ""
			m.diag.Summary = "USB tüneli sağlıklı"
			m.mu.Unlock()
			m.setActive(UpstreamTarget{
				Mode:      ModeUSB,
				SocksAddr: cur.SocksAddr,
				HTTPAddr:  cur.HTTPAddr,
				Serial:    cur.Serial,
				UpdatedAt: time.Now(),
			}, health)
			return
		} else {
			m.mu.Lock()
			m.usbFailStreak++
			streak := m.usbFailStreak
			m.diag.LastUSBErr = err.Error()
			m.mu.Unlock()
			// Hysteresis: tolerate up to 2 transient glitches under heavy load before switching off USB
			if streak < 3 {
				// Try quick adb forward repair without dropping active USB yet
				if serial, serr := m.findConnectedDevice(ctx); serr == nil && serial != "" {
					_ = m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbSocks), "tcp:10808")
					_ = m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbHTTP), "tcp:10809")
					if health2, err2 := m.checkHealth(ctx, cur.HTTPAddr, 0); err2 == nil {
						m.mu.Lock()
						m.usbFailStreak = 0
						m.noneFailStreak = 0
						m.diag.LastUSBErr = ""
						m.mu.Unlock()
						m.setActive(UpstreamTarget{
							Mode:      ModeUSB,
							SocksAddr: cur.SocksAddr,
							HTTPAddr:  cur.HTTPAddr,
							Serial:    serial,
							UpdatedAt: time.Now(),
						}, health2)
						return
					}
				}
				if streak < 2 {
					return
				}
			}
		}
	}

	// FAST-PATH 2: If Hotspot is already active, verify Hotspot first (bound to physical iface!)
	// and check USB promotion only every 8s with 2-success hysteresis so Hotspot never flaps!
	if cur.Mode == ModeHotspot && (m.prefMode == "auto" || m.prefMode == "hotspot") {
		if health, err := m.checkHealth(ctx, cur.HTTPAddr, cur.IfaceIndex); err == nil {
			m.mu.Lock()
			m.noneFailStreak = 0
			m.diag.LastHotspotIP = cur.HotspotIP
			m.diag.LastHotspotErr = ""
			m.diag.Summary = fmt.Sprintf("Hotspot tüneli sağlıklı (%s)", cur.HotspotIP)
			shouldCheckUSB := m.prefMode == "auto" && time.Since(m.lastUSBCheck) >= 8*time.Second
			if shouldCheckUSB {
				m.lastUSBCheck = time.Now()
			}
			m.mu.Unlock()

			// Periodically check if USB was plugged back in (without waking Android since Hotspot is already up!)
			if shouldCheckUSB {
				if usbTarget, usbHealth, ok := m.tryUSB(ctx, false); ok {
					m.mu.Lock()
					m.usbOkStreak++
					okStreak := m.usbOkStreak
					m.mu.Unlock()
					if okStreak >= 2 {
						m.mu.Lock()
						m.usbFailStreak = 0
						m.usbOkStreak = 0
						m.mu.Unlock()
						m.setActive(usbTarget, usbHealth)
						return
					}
				} else {
					m.mu.Lock()
					m.usbOkStreak = 0
					m.mu.Unlock()
				}
			}

			m.setActive(UpstreamTarget{
				Mode:       ModeHotspot,
				SocksAddr:  cur.SocksAddr,
				HTTPAddr:   cur.HTTPAddr,
				HotspotIP:  cur.HotspotIP,
				IfaceName:  cur.IfaceName,
				IfaceIndex: cur.IfaceIndex,
				UpdatedAt:  time.Now(),
			}, health)
			return
		}
	}

	// FULL DISCOVERY PATH
	// 1. Try USB (allow waking Android via AdbControlReceiver only if no Hotspot is healthy)
	if m.prefMode == "auto" || m.prefMode == "usb" {
		if target, health, ok := m.tryUSB(ctx, true); ok {
			m.mu.Lock()
			m.usbFailStreak = 0
			m.usbOkStreak = 0
			m.noneFailStreak = 0
			m.diag.LastUSBErr = ""
			m.diag.Summary = "USB tüneli aktif"
			m.mu.Unlock()
			m.setActive(target, health)
			return
		}
	}

	// 2. Try Hotspot (strictly bound via IP_BOUND_IF to physical interface matching subnet!)
	if m.prefMode == "auto" || m.prefMode == "hotspot" {
		if target, health, ok := m.tryHotspot(ctx); ok {
			m.mu.Lock()
			m.usbOkStreak = 0
			m.noneFailStreak = 0
			m.diag.LastHotspotIP = target.HotspotIP
			m.diag.LastHotspotErr = ""
			m.diag.Summary = fmt.Sprintf("Hotspot tüneli aktif (%s)", target.HotspotIP)
			m.mu.Unlock()
			m.setActive(target, health)
			return
		}
	}

	// Hysteresis before dropping active upstream to ModeNone
	m.mu.Lock()
	m.noneFailStreak++
	streak := m.noneFailStreak
	hadActive := m.active.Mode != ModeNone
	m.mu.Unlock()
	if hadActive && streak < 2 {
		return
	}

	m.setActive(UpstreamTarget{Mode: ModeNone, UpdatedAt: time.Now()}, nil)
}

func (m *UpstreamManager) setActive(target UpstreamTarget, health *PhoneHealth) {
	m.mu.Lock()
	prev := m.active
	m.active = target
	m.lastHealth = health

	if health != nil {
		for _, entry := range health.IPs {
			parts := strings.SplitN(entry, ":", 2)
			if len(parts) == 2 {
				iface := strings.ToLower(strings.TrimSpace(parts[0]))
				ip := strings.TrimSpace(parts[1])
				// Only remember true hotspot/tether interfaces (never generic wlan0)
				if strings.HasPrefix(iface, "swlan") || strings.HasPrefix(iface, "ap") || strings.HasPrefix(iface, "rndis") {
					m.rememberHotspotLocked(ip)
				}
			}
		}
	}

	// Cancel stale connections whenever the upstream endpoint actually changes
	endpointChanged := prev.SocksAddr != target.SocksAddr
	var oldCancel context.CancelFunc
	if endpointChanged && prev.SocksAddr != "" {
		oldCancel = m.genCancel
		m.genCtx, m.genCancel = context.WithCancel(context.Background())
	}
	modeChanged := prev.Mode != target.Mode
	m.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}

	if modeChanged || endpointChanged {
		switch target.Mode {
		case ModeUSB:
			log.Printf("[UPSTREAM] Aktif mod: USB (cihaz=%s, socks=%s)", target.Serial, target.SocksAddr)
		case ModeHotspot:
			log.Printf("[UPSTREAM] Aktif mod: HOTSPOT (ip=%s, iface=%s, socks=%s)", target.HotspotIP, target.IfaceName, target.SocksAddr)
		default:
			log.Printf("[UPSTREAM] Telefon bekleniyor (USB veya Hotspot bulunamadı)...")
		}
	}

	if modeChanged {
		// Non-blocking latest-value delivery into the single serialized callback worker
		select {
		case m.modeNotifyCh <- target.Mode:
		default:
			select {
			case <-m.modeNotifyCh:
			default:
			}
			select {
			case m.modeNotifyCh <- target.Mode:
			default:
			}
		}
	}
}

func (m *UpstreamManager) rememberHotspotLocked(ip string) {
	if net.ParseIP(ip) == nil {
		return
	}
	// Only write to disk if the IP actually changed (avoids 43,200 SSD writes/day!)
	if ip != m.lastSavedHotspot && m.lastHotspotFile != "" {
		_ = os.MkdirAll(filepath.Dir(m.lastHotspotFile), 0755)
		if err := os.WriteFile(m.lastHotspotFile, []byte(ip+"\n"), 0644); err == nil {
			m.lastSavedHotspot = ip
		}
	}
	for _, existing := range m.knownHotspots {
		if existing == ip {
			return
		}
	}
	m.knownHotspots = append([]string{ip}, m.knownHotspots...)
	if len(m.knownHotspots) > 4 {
		m.knownHotspots = m.knownHotspots[:4]
	}
}

func (m *UpstreamManager) tryUSB(ctx context.Context, allowWake bool) (UpstreamTarget, *PhoneHealth, bool) {
	serial, err := m.findConnectedDevice(ctx)
	if err != nil || serial == "" {
		m.mu.Lock()
		if err != nil {
			m.diag.LastUSBErr = "adb hatası: " + err.Error()
		} else {
			m.diag.LastUSBErr = "USB cihaz bağlı değil"
		}
		m.mu.Unlock()
		return UpstreamTarget{}, nil, false
	}

	httpAddr := fmt.Sprintf("127.0.0.1:%d", m.usbHTTP)
	socksAddr := fmt.Sprintf("127.0.0.1:%d", m.usbSocks)

	if health, err := m.checkHealth(ctx, httpAddr, 0); err == nil {
		return UpstreamTarget{
			Mode:      ModeUSB,
			SocksAddr: socksAddr,
			HTTPAddr:  httpAddr,
			Serial:    serial,
			UpdatedAt: time.Now(),
		}, health, true
	}

	// Ensure adb forward is active; abort early if adb forward itself fails
	if err := m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbSocks), "tcp:10808"); err != nil {
		m.mu.Lock()
		m.diag.LastUSBErr = "adb forward hatası: " + err.Error()
		m.mu.Unlock()
		return UpstreamTarget{}, nil, false
	}
	if err := m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbHTTP), "tcp:10809"); err != nil {
		m.mu.Lock()
		m.diag.LastUSBErr = "adb forward hatası: " + err.Error()
		m.mu.Unlock()
		return UpstreamTarget{}, nil, false
	}

	if health, err := m.checkHealth(ctx, httpAddr, 0); err == nil {
		return UpstreamTarget{
			Mode:      ModeUSB,
			SocksAddr: socksAddr,
			HTTPAddr:  httpAddr,
			Serial:    serial,
			UpdatedAt: time.Now(),
		}, health, true
	}

	if !allowWake {
		return UpstreamTarget{}, nil, false
	}

	// Wake Android TunnelService via DUMP-protected AdbControlReceiver (rate-limited to once per 30s)
	m.mu.Lock()
	shouldStart := time.Since(m.lastADBStartTime) > 30*time.Second
	if shouldStart {
		m.lastADBStartTime = time.Now()
	}
	m.mu.Unlock()
	if shouldStart {
		log.Printf("[USB] Android PhoneTunnel servisi uyandırılıyor (%s)...", serial)
		_ = m.runADB(ctx, serial, "shell", "am", "broadcast", "--user", "0",
			"-n", "com.phonetunnel.app/.AdbControlReceiver",
			"-a", "com.phonetunnel.app.ADB_START",
			"--es", "token", m.token)
		// Fallback for older APK v1.0/v1.1 if still installed
		_ = m.runADB(ctx, serial, "shell", "am", "start-foreground-service", "--user", "0",
			"-n", "com.phonetunnel.app/.TunnelService",
			"-a", "com.phonetunnel.app.START",
			"--es", "token", m.token)

		time.Sleep(600 * time.Millisecond)
		if health, err := m.checkHealth(ctx, httpAddr, 0); err == nil {
			return UpstreamTarget{
				Mode:      ModeUSB,
				SocksAddr: socksAddr,
				HTTPAddr:  httpAddr,
				Serial:    serial,
				UpdatedAt: time.Now(),
			}, health, true
		}
	}

	m.mu.Lock()
	m.diag.LastUSBErr = "Telefonda PhoneTunnel servisi yanıt vermiyor"
	m.mu.Unlock()
	return UpstreamTarget{}, nil, false
}

func (m *UpstreamManager) tryHotspot(ctx context.Context) (UpstreamTarget, *PhoneHealth, bool) {
	gws := getPhysicalGateways()
	type candidate struct {
		ip         string
		ifaceName  string
		ifaceIndex int
	}
	seen := map[string]bool{}
	var candidates []candidate
	addCand := func(ip, ifName string, ifIdx int) {
		if ip == "" || ifIdx <= 0 || seen[ip] {
			return
		}
		seen[ip] = true
		candidates = append(candidates, candidate{ip: ip, ifaceName: ifName, ifaceIndex: ifIdx})
	}

	// 1. Primary: actual DHCP routers on physical interfaces
	for _, gw := range gws {
		addCand(gw.IP, gw.IfaceName, gw.IfaceIndex)
	}

	// 2. Manual --hotspot-host or remembered hotspot IP ONLY if it belongs to a currently UP physical subnet!
	checkAndAdd := func(ipStr string) {
		parsed := net.ParseIP(strings.TrimSpace(ipStr))
		if parsed == nil || parsed.To4() == nil {
			return
		}
		for _, gw := range gws {
			if gw.Subnet != nil && gw.Subnet.Contains(parsed) {
				addCand(parsed.String(), gw.IfaceName, gw.IfaceIndex)
				return
			}
		}
	}
	if m.hotspotHost != "" {
		checkAndAdd(m.hotspotHost)
	}
	m.mu.RLock()
	remembered := append([]string{}, m.knownHotspots...)
	m.mu.RUnlock()
	for _, ip := range remembered {
		checkAndAdd(ip)
	}

	if len(candidates) == 0 {
		m.mu.Lock()
		m.diag.LastHotspotIP = ""
		m.diag.LastHotspotErr = "Fiziksel Wi-Fi/Hotspot ağı bağlı değil"
		m.mu.Unlock()
		return UpstreamTarget{}, nil, false
	}

	var lastIP, lastErr string
	for _, c := range candidates {
		lastIP = c.ip
		httpAddr := net.JoinHostPort(c.ip, "10809")
		socksAddr := net.JoinHostPort(c.ip, "10808")
		if health, err := m.checkHealth(ctx, httpAddr, c.ifaceIndex); err == nil {
			m.mu.Lock()
			m.rememberHotspotLocked(c.ip)
			m.mu.Unlock()
			return UpstreamTarget{
				Mode:       ModeHotspot,
				SocksAddr:  socksAddr,
				HTTPAddr:   httpAddr,
				HotspotIP:  c.ip,
				IfaceName:  c.ifaceName,
				IfaceIndex: c.ifaceIndex,
				UpdatedAt:  time.Now(),
			}, health, true
		} else {
			lastErr = err.Error()
		}
	}

	m.mu.Lock()
	m.diag.LastHotspotIP = lastIP
	m.diag.LastHotspotErr = lastErr
	if strings.Contains(lastErr, "connection refused") {
		m.diag.Summary = fmt.Sprintf("Hotspot bağlı (%s) ama telefonda PhoneTunnel kapalı", lastIP)
	} else {
		m.diag.Summary = fmt.Sprintf("Hotspot (%s) yanıt vermiyor: %s", lastIP, lastErr)
	}
	m.mu.Unlock()
	return UpstreamTarget{}, nil, false
}

// getPhysicalGateways discovers active non-utun interfaces via Go net.Interfaces() + ipconfig router.
// Dynamically covers en0..enN / bridge / USB LAN with minimal subprocess forks and strict timeouts.
func getPhysicalGateways() []PhysicalGateway {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []PhysicalGateway
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := ifc.Name
		if strings.HasPrefix(name, "utun") || strings.HasPrefix(name, "awdl") ||
			strings.HasPrefix(name, "llw") || strings.HasPrefix(name, "anpi") ||
			strings.HasPrefix(name, "ap") || strings.HasPrefix(name, "gif") ||
			strings.HasPrefix(name, "stf") || strings.HasPrefix(name, "lo") {
			continue
		}

		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		var subnet *net.IPNet
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() || ip4.IsLoopback() {
				continue
			}
			subnet = &net.IPNet{IP: ip4.Mask(ipNet.Mask), Mask: ipNet.Mask}
			break
		}
		if subnet == nil {
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		gwOut, err := exec.CommandContext(ctx, "/usr/sbin/ipconfig", "getoption", name, "router").Output()
		cancel()
		gwIP := ""
		if err == nil {
			if p := net.ParseIP(strings.TrimSpace(string(gwOut))); p != nil && p.To4() != nil && !strings.HasPrefix(p.String(), "198.18.") {
				gwIP = p.String()
			}
		}
		out = append(out, PhysicalGateway{
			IP:         gwIP,
			IfaceName:  name,
			IfaceIndex: ifc.Index,
			Subnet:     subnet,
		})
	}
	return out
}

func hasPhysicalGateway() bool {
	for _, gw := range getPhysicalGateways() {
		if gw.IP != "" {
			return true
		}
	}
	return false
}

func (m *UpstreamManager) adbCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, m.adbPath, args...)
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "ANDROID_USER_HOME=") || strings.HasPrefix(kv, "USER=") {
			continue
		}
		env = append(env, kv)
	}
	if m.adbHome != "" {
		env = append(env,
			"HOME="+m.adbHome,
			"ANDROID_USER_HOME="+filepath.Join(m.adbHome, ".android"),
		)
	}
	if m.adbUser != "" {
		env = append(env, "USER="+m.adbUser)
	}
	cmd.Env = env

	// Drop root privileges when invoking adb from LaunchDaemon so adb server runs as the real user!
	if os.Geteuid() == 0 && m.adbUser != "" {
		if u, err := user.Lookup(m.adbUser); err == nil {
			uid, err1 := strconv.ParseUint(u.Uid, 10, 32)
			gid, err2 := strconv.ParseUint(u.Gid, 10, 32)
			if err1 == nil && err2 == nil {
				cmd.SysProcAttr = &syscall.SysProcAttr{
					Credential: &syscall.Credential{
						Uid: uint32(uid),
						Gid: uint32(gid),
					},
				}
			}
		}
	}
	return cmd
}

func (m *UpstreamManager) findConnectedDevice(ctx context.Context) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := m.adbCommand(cctx, "devices")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "device" {
			if m.serial == "" || fields[0] == m.serial {
				return fields[0], nil
			}
		}
	}
	return "", nil
}

func (m *UpstreamManager) runADB(ctx context.Context, serial string, args ...string) error {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	full := append([]string{"-s", serial}, args...)
	cmd := m.adbCommand(cctx, full...)
	return cmd.Run()
}

func (m *UpstreamManager) checkHealth(ctx context.Context, httpAddr string, ifaceIndex int) (*PhoneHealth, error) {
	cctx, cancel := context.WithTimeout(ctx, 2000*time.Millisecond)
	defer cancel()

	// DisableKeepAlives prevents reusing dead half-open sockets after sleep/wake or ADB resets.
	// IP_BOUND_IF (ifaceIndex > 0) guarantees Hotspot probes NEVER loop into utun!
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext:       newBoundDialer(ifaceIndex, 1300*time.Millisecond).DialContext,
	}
	client := &http.Client{Transport: tr, Timeout: 2000 * time.Millisecond}

	req, err := http.NewRequestWithContext(cctx, http.MethodGet, "http://"+httpAddr+"/health", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Tunnel-Token", m.token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("health status %d", resp.StatusCode)
	}
	var h PhoneHealth
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return nil, err
	}
	if h.Status != "ok" {
		return nil, errors.New("unhealthy status")
	}
	return &h, nil
}

// DialUpstreamHTTP dials the active upstream HTTP proxy (bound to physical interface for Hotspot).
func (m *UpstreamManager) DialUpstreamHTTP(ctx context.Context) (net.Conn, error) {
	target := m.Active()
	if target.Mode == ModeNone || target.HTTPAddr == "" {
		return nil, errors.New("aktif telefon tüneli yok")
	}
	d := newBoundDialer(target.IfaceIndex, 4*time.Second)
	conn, err := d.DialContext(ctx, "tcp", target.HTTPAddr)
	if err != nil {
		m.NotifyDialFailure()
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return conn, nil
}

// DialUpstreamSocks5 dials the active Android SOCKS5 server (IP_BOUND_IF for Hotspot) and completes RFC 1929 auth.
func (m *UpstreamManager) DialUpstreamSocks5(ctx context.Context) (net.Conn, error) {
	target := m.Active()
	if target.Mode == ModeNone || target.SocksAddr == "" {
		return nil, errors.New("aktif telefon tüneli yok (USB veya Hotspot bağlı değil)")
	}
	d := newBoundDialer(target.IfaceIndex, 3500*time.Millisecond)
	conn, err := d.DialContext(ctx, "tcp", target.SocksAddr)
	if err != nil {
		m.NotifyDialFailure()
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	// Greeting: VER=5, NMETHODS=1, METHOD=0x02 (Username/Password)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		conn.Close()
		return nil, err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil {
		conn.Close()
		return nil, err
	}
	if resp[0] != 0x05 || resp[1] != 0x02 {
		conn.Close()
		return nil, fmt.Errorf("unexpected upstream socks5 auth method: %x", resp[1])
	}

	userB := []byte("tunnel")
	passB := []byte(m.token)
	authBuf := make([]byte, 0, 3+len(userB)+len(passB))
	authBuf = append(authBuf, 0x01, byte(len(userB)))
	authBuf = append(authBuf, userB...)
	authBuf = append(authBuf, byte(len(passB)))
	authBuf = append(authBuf, passB...)
	if _, err := conn.Write(authBuf); err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := io.ReadFull(conn, resp); err != nil {
		conn.Close()
		return nil, err
	}
	if resp[1] != 0x00 {
		conn.Close()
		return nil, errors.New("upstream socks5 authentication failed (token uyuşmuyor)")
	}

	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// DialUpstreamTCP opens a TCP connection through the phone's SOCKS5 server.
func (m *UpstreamManager) DialUpstreamTCP(ctx context.Context, atyp byte, addrBytes []byte, port uint16) (net.Conn, error) {
	conn, err := m.DialUpstreamSocks5(ctx)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(12 * time.Second))

	req := make([]byte, 0, 6+len(addrBytes))
	req = append(req, 0x05, 0x01, 0x00, atyp)
	req = append(req, addrBytes...)
	pbuf := make([]byte, 2)
	binary.BigEndian.PutUint16(pbuf, port)
	req = append(req, pbuf...)

	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}

	if err := readSocks5Reply(conn); err != nil {
		conn.Close()
		return nil, err
	}

	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// DialUpstreamUoT opens a UDP-over-TCP (CMD=0xF3) tunnel stream to the phone.
func (m *UpstreamManager) DialUpstreamUoT(ctx context.Context) (net.Conn, error) {
	conn, err := m.DialUpstreamSocks5(ctx)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))

	req := []byte{0x05, 0xF3, 0x00, 0x01, 0, 0, 0, 0, 0, 0}
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	if err := readSocks5Reply(conn); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func readSocks5Reply(r io.Reader) error {
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return err
	}
	if hdr[0] != 0x05 {
		return fmt.Errorf("invalid socks5 reply version: %d", hdr[0])
	}
	if hdr[1] != 0x00 {
		return fmt.Errorf("socks5 upstream reply error: 0x%02x", hdr[1])
	}
	var skipLen int
	switch hdr[3] {
	case 0x01:
		skipLen = 4 + 2
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(r, lb); err != nil {
			return err
		}
		skipLen = int(lb[0]) + 2
	case 0x04:
		skipLen = 16 + 2
	default:
		return fmt.Errorf("unknown socks5 reply atyp: 0x%02x", hdr[3])
	}
	skip := make([]byte, skipLen)
	_, err := io.ReadFull(r, skip)
	return err
}
