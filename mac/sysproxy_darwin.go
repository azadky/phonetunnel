package main

import (
	"bufio"
	"bytes"
	"log"
	"os/exec"
	"strings"
)

type SysProxyManager struct {
	services []string
	enabled  bool
}

func getActiveMacServices() []string {
	out, err := exec.Command("networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return nil
	}
	var services []string
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "An asterisk") || strings.HasPrefix(line, "*") {
			continue
		}
		// Focus on primary internet services
		lower := strings.ToLower(line)
		if strings.Contains(lower, "wi-fi") || strings.Contains(lower, "ethernet") || strings.Contains(lower, "usb") || strings.Contains(lower, "lan") {
			services = append(services, line)
		}
	}
	return services
}

func EnableMacSystemProxy(httpHost, httpPort, socksHost, socksPort string) *SysProxyManager {
	svcs := getActiveMacServices()
	mgr := &SysProxyManager{services: svcs, enabled: true}
	bypass := []string{
		"127.0.0.1", "localhost", "*.local", "169.254/16",
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	}
	for _, svc := range svcs {
		_ = exec.Command("networksetup", "-setwebproxy", svc, httpHost, httpPort).Run()
		_ = exec.Command("networksetup", "-setsecurewebproxy", svc, httpHost, httpPort).Run()
		_ = exec.Command("networksetup", "-setsocksfirewallproxy", svc, socksHost, socksPort).Run()
		args := append([]string{"-setproxybypassdomains", svc}, bypass...)
		_ = exec.Command("networksetup", args...).Run()
		_ = exec.Command("networksetup", "-setwebproxystate", svc, "on").Run()
		_ = exec.Command("networksetup", "-setsecurewebproxystate", svc, "on").Run()
		_ = exec.Command("networksetup", "-setsocksfirewallproxystate", svc, "on").Run()
	}
	log.Printf("[SYSPROXY] macOS sistem proxy etkinleştirildi (%v) -> HTTP %s:%s, SOCKS5 %s:%s", svcs, httpHost, httpPort, socksHost, socksPort)
	return mgr
}

func (m *SysProxyManager) Restore() {
	if m == nil || !m.enabled {
		return
	}
	for _, svc := range m.services {
		_ = exec.Command("networksetup", "-setwebproxystate", svc, "off").Run()
		_ = exec.Command("networksetup", "-setsecurewebproxystate", svc, "off").Run()
		_ = exec.Command("networksetup", "-setsocksfirewallproxystate", svc, "off").Run()
	}
	m.enabled = false
	log.Printf("[SYSPROXY] macOS sistem proxy kapatıldı ve eski haline döndürüldü")
}
