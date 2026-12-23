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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type TunnelMode string

const (
	ModeNone    TunnelMode = "none"
	ModeUSB     TunnelMode = "usb"
	ModeHotspot TunnelMode = "hotspot"
)

type UpstreamTarget struct {
	Mode      TunnelMode `json:"mode"`
	SocksAddr string     `json:"socks_addr"`
	HTTPAddr  string     `json:"http_addr"`
	Serial    string     `json:"usb_serial,omitempty"`
	HotspotIP string     `json:"hotspot_ip,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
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
	token       string
	usbSocks    int
	usbHTTP     int

	mu               sync.RWMutex
	active           UpstreamTarget
	lastHealth       *PhoneHealth
	knownHotspots    []string
	lastHotspotFile  string
	failStreak       int
	lastADBStartTime time.Time
	httpClient       *http.Client
}

func NewUpstreamManager(prefMode, serial, hotspotHost, adbPath, adbHome, token string) *UpstreamManager {
	if adbPath == "" {
		adbPath = findADB()
	}
	if adbHome == "" {
		adbHome, _ = os.UserHomeDir()
		if sudoUser := os.Getenv("SUDO_USER"); sudoUser != "" {
			adbHome = filepath.Join("/Users", sudoUser)
		}
	}
	m := &UpstreamManager{
		prefMode:        strings.ToLower(prefMode),
		serial:          serial,
		hotspotHost:     hotspotHost,
		adbPath:         adbPath,
		adbHome:         adbHome,
		token:           token,
		usbSocks:        10808,
		usbHTTP:         10809,
		lastHotspotFile: filepath.Join(adbHome, ".config", "phonetunnel", "last_hotspot"),
		active: UpstreamTarget{
			Mode: ModeNone,
		},
		httpClient: &http.Client{
			Timeout: 3500 * time.Millisecond,
			Transport: &http.Transport{
				Proxy: nil, // Never route health checks through system proxy
				DialContext: (&net.Dialer{
					Timeout: 2500 * time.Millisecond,
				}).DialContext,
			},
		},
	}
	if b, err := os.ReadFile(m.lastHotspotFile); err == nil {
		if ip := strings.TrimSpace(string(b)); net.ParseIP(ip) != nil {
			m.knownHotspots = append(m.knownHotspots, ip)
		}
	}
	return m
}

func findADB() string {
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb"),
		"/opt/homebrew/bin/adb",
		"/usr/local/bin/adb",
	}
	// If running under sudo, also check SUDO_USER's home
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

func (m *UpstreamManager) Start(ctx context.Context) {
	// Immediate first probe
	m.probeOnce(ctx)
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.probeOnce(ctx)
			}
		}
	}()
}

func (m *UpstreamManager) Active() UpstreamTarget {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active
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

func (m *UpstreamManager) Token() string {
	return m.token
}

func (m *UpstreamManager) BasicAuthHeader() string {
	cred := "tunnel:" + m.token
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(cred))
}

func (m *UpstreamManager) probeOnce(ctx context.Context) {
	// 1. Try USB if mode is auto or usb
	if m.prefMode == "auto" || m.prefMode == "usb" {
		if target, health, ok := m.tryUSB(ctx); ok {
			m.mu.Lock()
			m.failStreak = 0
			m.mu.Unlock()
			m.setActive(target, health)
			return
		}
	}

	// 2. Try Hotspot if mode is auto or hotspot
	if m.prefMode == "auto" || m.prefMode == "hotspot" {
		if target, health, ok := m.tryHotspot(ctx); ok {
			m.mu.Lock()
			m.failStreak = 0
			m.mu.Unlock()
			m.setActive(target, health)
			return
		}
	}

	// Hysteresis: require 2 consecutive probe failures before marking active upstream down
	m.mu.Lock()
	m.failStreak++
	streak := m.failStreak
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
			// e.g. "swlan0: 10.24.13.136"
			parts := strings.SplitN(entry, ":", 2)
			if len(parts) == 2 {
				iface := strings.TrimSpace(parts[0])
				ip := strings.TrimSpace(parts[1])
				if strings.Contains(iface, "swlan") || strings.Contains(iface, "ap") || strings.Contains(iface, "wlan") {
					m.rememberHotspotLocked(ip)
				}
			}
		}
	}
	m.mu.Unlock()

	if prev.Mode != target.Mode || prev.SocksAddr != target.SocksAddr {
		switch target.Mode {
		case ModeUSB:
			log.Printf("[UPSTREAM] Aktif mod: USB (cihaz=%s, socks=%s)", target.Serial, target.SocksAddr)
		case ModeHotspot:
			log.Printf("[UPSTREAM] Aktif mod: HOTSPOT (ip=%s, socks=%s)", target.HotspotIP, target.SocksAddr)
		default:
			log.Printf("[UPSTREAM] Telefon bekleniyor (USB veya Hotspot bulunamadı)...")
		}
	}
}

func (m *UpstreamManager) rememberHotspotLocked(ip string) {
	if net.ParseIP(ip) == nil {
		return
	}
	if m.lastHotspotFile != "" {
		_ = os.MkdirAll(filepath.Dir(m.lastHotspotFile), 0700)
		_ = os.WriteFile(m.lastHotspotFile, []byte(ip+"\n"), 0600)
	}
	for _, existing := range m.knownHotspots {
		if existing == ip {
			return
		}
	}
	m.knownHotspots = append([]string{ip}, m.knownHotspots...)
	if len(m.knownHotspots) > 6 {
		m.knownHotspots = m.knownHotspots[:6]
	}
}

func (m *UpstreamManager) tryUSB(ctx context.Context) (UpstreamTarget, *PhoneHealth, bool) {
	serial, err := m.findConnectedDevice(ctx)
	if err != nil || serial == "" {
		return UpstreamTarget{}, nil, false
	}

	httpAddr := fmt.Sprintf("127.0.0.1:%d", m.usbHTTP)
	socksAddr := fmt.Sprintf("127.0.0.1:%d", m.usbSocks)

	if health, err := m.checkHealth(ctx, httpAddr); err == nil {
		return UpstreamTarget{
			Mode:      ModeUSB,
			SocksAddr: socksAddr,
			HTTPAddr:  httpAddr,
			Serial:    serial,
			UpdatedAt: time.Now(),
		}, health, true
	}

	// Ensure adb forward is active
	_ = m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbSocks), "tcp:10808")
	_ = m.runADB(ctx, serial, "forward", fmt.Sprintf("tcp:%d", m.usbHTTP), "tcp:10809")

	if health, err := m.checkHealth(ctx, httpAddr); err == nil {
		return UpstreamTarget{
			Mode:      ModeUSB,
			SocksAddr: socksAddr,
			HTTPAddr:  httpAddr,
			Serial:    serial,
			UpdatedAt: time.Now(),
		}, health, true
	}

	// Wake/start PhoneTunnel foreground service on Android with synced token (rate-limited to once per 30s)
	m.mu.Lock()
	shouldStart := time.Since(m.lastADBStartTime) > 30*time.Second
	if shouldStart {
		m.lastADBStartTime = time.Now()
	}
	m.mu.Unlock()
	if shouldStart {
		log.Printf("[USB] Android PhoneTunnel servisi başlatılıyor (%s)...", serial)
		_ = m.runADB(ctx, serial, "shell", "am", "start-foreground-service",
			"-n", "com.phonetunnel.app/.TunnelService",
			"-a", "com.phonetunnel.app.START",
			"--es", "token", m.token)

		time.Sleep(600 * time.Millisecond)
		if health, err := m.checkHealth(ctx, httpAddr); err == nil {
			return UpstreamTarget{
				Mode:      ModeUSB,
				SocksAddr: socksAddr,
				HTTPAddr:  httpAddr,
				Serial:    serial,
				UpdatedAt: time.Now(),
			}, health, true
		}
	}

	return UpstreamTarget{}, nil, false
}

func (m *UpstreamManager) tryHotspot(ctx context.Context) (UpstreamTarget, *PhoneHealth, bool) {
	candidates := m.discoverHotspotCandidates()
	for _, ip := range candidates {
		httpAddr := net.JoinHostPort(ip, "10809")
		socksAddr := net.JoinHostPort(ip, "10808")
		if health, err := m.checkHealth(ctx, httpAddr); err == nil {
			m.mu.Lock()
			m.rememberHotspotLocked(ip)
			m.mu.Unlock()
			return UpstreamTarget{
				Mode:      ModeHotspot,
				SocksAddr: socksAddr,
				HTTPAddr:  httpAddr,
				HotspotIP: ip,
				UpdatedAt: time.Now(),
			}, health, true
		}
	}
	return UpstreamTarget{}, nil, false
}

func (m *UpstreamManager) discoverHotspotCandidates() []string {
	seen := map[string]bool{}
	var out []string
	add := func(ip string) {
		ip = strings.TrimSpace(ip)
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil || parsed.IsLoopback() {
			return
		}
		if !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}

	if m.hotspotHost != "" {
		add(m.hotspotHost)
	}

	// Check physical default gateways from routing table (works even when utun /1 routes exist!)
	for _, gw := range getPhysicalGateways() {
		add(gw)
	}

	// Also check remembered hotspot IPs from previous ADB /health checks
	m.mu.RLock()
	for _, ip := range m.knownHotspots {
		add(ip)
	}
	m.mu.RUnlock()

	return out
}

func getPhysicalGateways() []string {
	seen := map[string]bool{}
	var gws []string
	add := func(ip string) {
		ip = strings.TrimSpace(ip)
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil || parsed.IsLoopback() {
			return
		}
		if strings.HasPrefix(ip, "198.18.") {
			return
		}
		if !seen[ip] {
			seen[ip] = true
			gws = append(gws, ip)
		}
	}

	// 1. Authoritative macOS DHCP router on physical Wi-Fi/Ethernet interfaces (works even when utun holds default route!)
	for _, iface := range []string{"en0", "en1", "en2", "en3", "en4", "en5"} {
		if out, err := exec.Command("/usr/sbin/ipconfig", "getoption", iface, "router").Output(); err == nil {
			add(string(out))
		}
	}

	// 2. macOS SystemConfiguration (scutil) IPv4 services
	scCmd := exec.Command("/usr/sbin/scutil")
	scCmd.Stdin = strings.NewReader("list State:/Network/Service/.*/IPv4\nquit\n")
	if out, err := scCmd.Output(); err == nil {
		scanner := bufio.NewScanner(bytes.NewReader(out))
		for scanner.Scan() {
			line := scanner.Text()
			idx := strings.Index(line, "State:/Network/Service/")
			if idx < 0 {
				continue
			}
			key := strings.TrimSpace(line[idx:])
			if strings.Contains(key, "PhoneTunnel") {
				continue
			}
			showCmd := exec.Command("/usr/sbin/scutil")
			showCmd.Stdin = strings.NewReader("show " + key + "\nquit\n")
			if sOut, err := showCmd.Output(); err == nil {
				sScan := bufio.NewScanner(bytes.NewReader(sOut))
				for sScan.Scan() {
					sLine := strings.TrimSpace(sScan.Text())
					if strings.HasPrefix(sLine, "Router :") {
						add(strings.TrimPrefix(sLine, "Router :"))
					}
				}
			}
		}
	}

	// 3. Routing table non-utun default gateways
	if out, err := exec.Command("/usr/sbin/netstat", "-rn", "-f", "inet").Output(); err == nil {
		scanner := bufio.NewScanner(bytes.NewReader(out))
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 4 {
				continue
			}
			dest := fields[0]
			gw := fields[1]
			iface := fields[3]
			if dest == "default" && !strings.HasPrefix(iface, "utun") {
				add(gw)
			}
		}
	}
	return gws
}

func (m *UpstreamManager) adbCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, m.adbPath, args...)
	if m.adbHome != "" {
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "ANDROID_USER_HOME=") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"HOME="+m.adbHome,
			"ANDROID_USER_HOME="+filepath.Join(m.adbHome, ".android"),
		)
		cmd.Env = env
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

func (m *UpstreamManager) checkHealth(ctx context.Context, httpAddr string) (*PhoneHealth, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+httpAddr+"/health", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Tunnel-Token", m.token)
	resp, err := m.httpClient.Do(req)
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

// DialUpstreamSocks5 dials the active Android SOCKS5 server and completes RFC 1929 auth.
func (m *UpstreamManager) DialUpstreamSocks5(ctx context.Context) (net.Conn, error) {
	target := m.Active()
	if target.Mode == ModeNone || target.SocksAddr == "" {
		return nil, errors.New("aktif telefon tüneli yok (USB veya Hotspot bağlı değil)")
	}
	d := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", target.SocksAddr)
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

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

	// RFC 1929 Username/Password Auth
	user := []byte("tunnel")
	pass := []byte(m.token)
	authBuf := make([]byte, 0, 3+len(user)+len(pass))
	authBuf = append(authBuf, 0x01, byte(len(user)))
	authBuf = append(authBuf, user...)
	authBuf = append(authBuf, byte(len(pass)))
	authBuf = append(authBuf, pass...)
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
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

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
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	// VER=5, CMD=0xF3, RSV=0, ATYP=1, 0.0.0.0:0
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
