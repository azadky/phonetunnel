package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type LocalHTTPServer struct {
	listenAddr string
	upstream   *UpstreamManager
	socks      *LocalSocks5Server
	tunActive  func() (bool, string)
	ln         net.Listener

	activeConns atomic.Int64
}

func NewLocalHTTPServer(listenAddr string, upstream *UpstreamManager, socks *LocalSocks5Server, tunActive func() (bool, string)) *LocalHTTPServer {
	return &LocalHTTPServer{
		listenAddr: listenAddr,
		upstream:   upstream,
		socks:      socks,
		tunActive:  tunActive,
	}
}

func (h *LocalHTTPServer) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", h.listenAddr)
	if err != nil {
		return err
	}
	h.ln = ln
	log.Printf("[HTTP] Yerel HTTP/HTTPS proxy sunucusu hazır: %s", h.listenAddr)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-ctx.Done():
					return
				default:
					continue
				}
			}
			go h.handleConn(ctx, conn)
		}
	}()
	return nil
}

func (h *LocalHTTPServer) handleConn(ctx context.Context, client net.Conn) {
	defer client.Close()
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	br := bufio.NewReaderSize(client, 32768)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}

	// Local status API (direct request without proxy scheme)
	if req.Method == http.MethodGet && req.URL.Scheme == "" && req.URL.Path == "/status" {
		h.writeStatus(client)
		return
	}

	h.activeConns.Add(1)
	defer h.activeConns.Add(-1)

	target := h.upstream.Active()
	if target.Mode == ModeNone || target.HTTPAddr == "" {
		_, _ = client.Write([]byte("HTTP/1.1 503 Service Unavailable\r\nContent-Length: 27\r\nConnection: close\r\n\r\nPhoneTunnel upstream offline"))
		return
	}

	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	remote, err := d.DialContext(ctx, "tcp", target.HTTPAddr)
	if err != nil {
		_, _ = client.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		return
	}
	defer remote.Close()
	if tc, ok := remote.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}

	// Inject upstream Proxy-Authorization header
	req.Header.Set("Proxy-Authorization", h.upstream.BasicAuthHeader())

	if req.Method == http.MethodConnect {
		// Forward CONNECT request line & headers cleanly
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("CONNECT %s %s\r\n", req.Host, req.Proto))
		sb.WriteString(fmt.Sprintf("Host: %s\r\n", req.Host))
		sb.WriteString(fmt.Sprintf("Proxy-Authorization: %s\r\n", h.upstream.BasicAuthHeader()))
		sb.WriteString("\r\n")
		if _, err := remote.Write([]byte(sb.String())); err != nil {
			return
		}
	} else {
		if err := req.WriteProxy(remote); err != nil {
			return
		}
	}

	// Relay remaining buffered bytes + bidirectional stream
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remote, br)
		if tc, ok := remote.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, remote)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func (h *LocalHTTPServer) writeStatus(w io.Writer) {
	active := h.upstream.Active()
	health := h.upstream.LastHealth()
	tcpN, udpN := h.socks.Stats()
	tunOn, tunIf := false, ""
	if h.tunActive != nil {
		tunOn, tunIf = h.tunActive()
	}

	payload := map[string]any{
		"status":         "running",
		"upstream":       active,
		"phone_health":   health,
		"local_socks_tcp": tcpN,
		"local_socks_udp": udpN,
		"local_http":     h.activeConns.Load(),
		"tun_enabled":    tunOn,
		"tun_interface":  tunIf,
	}
	b, _ := json.MarshalIndent(payload, "", "  ")
	resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(b))
	_, _ = w.Write([]byte(resp))
	_, _ = w.Write(b)
}
