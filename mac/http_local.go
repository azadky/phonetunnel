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
	tunInfo    func() (bool, string, bool)
	ln         net.Listener

	activeConns atomic.Int64
}

func NewLocalHTTPServer(listenAddr string, upstream *UpstreamManager, socks *LocalSocks5Server, tunInfo func() (bool, string, bool)) *LocalHTTPServer {
	return &LocalHTTPServer{
		listenAddr: listenAddr,
		upstream:   upstream,
		socks:      socks,
		tunInfo:    tunInfo,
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
					time.Sleep(50 * time.Millisecond)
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
	_ = client.SetReadDeadline(time.Now().Add(15 * time.Second))

	br := bufio.NewReaderSize(client, 32768)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})

	// Direct local requests (no proxy URL scheme and not CONNECT)
	if req.Method != http.MethodConnect && req.URL.Scheme == "" {
		if req.Method == http.MethodGet && req.URL.Path == "/status" {
			h.writeStatus(client)
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
		return
	}

	genCtx := h.upstream.GenContext()
	h.activeConns.Add(1)
	defer h.activeConns.Add(-1)

	remote, err := h.upstream.DialUpstreamHTTP(ctx)
	if err != nil {
		_, _ = client.Write([]byte("HTTP/1.1 503 Service Unavailable\r\nContent-Length: 28\r\nConnection: close\r\n\r\nPhoneTunnel upstream offline"))
		return
	}
	defer remote.Close()

	// Cancel stale streams immediately on upstream switch
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-genCtx.Done():
			_ = remote.Close()
			_ = client.Close()
		case <-ctx.Done():
			_ = remote.Close()
			_ = client.Close()
		case <-doneCh:
		}
	}()

	if req.Method == http.MethodConnect {
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("CONNECT %s %s\r\n", req.Host, req.Proto))
		sb.WriteString(fmt.Sprintf("Host: %s\r\n", req.Host))
		sb.WriteString(fmt.Sprintf("Proxy-Authorization: %s\r\n", h.upstream.BasicAuthHeader()))
		sb.WriteString("\r\n")
		if _, err := remote.Write([]byte(sb.String())); err != nil {
			return
		}
	} else {
		// Force single-request close so keep-alive clients never send a 2nd request without auth
		req.Header.Set("Proxy-Authorization", h.upstream.BasicAuthHeader())
		req.Header.Set("Connection", "close")
		req.Header.Set("Proxy-Connection", "close")
		if err := req.WriteProxy(remote); err != nil {
			return
		}
	}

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
	diag := h.upstream.Diagnostic()
	tcpN, udpN := h.socks.Stats()
	tunOn, tunIf, routesAttached := false, "", false
	if h.tunInfo != nil {
		tunOn, tunIf, routesAttached = h.tunInfo()
	}

	payload := map[string]any{
		"status":          "running",
		"upstream":        active,
		"phone_health":    health,
		"diagnostic":      diag,
		"local_socks_tcp": tcpN,
		"local_socks_udp": udpN,
		"local_http":      h.activeConns.Load(),
		"tun_enabled":     tunOn,
		"tun_interface":   tunIf,
		"routes_attached": routesAttached,
	}
	b, _ := json.MarshalIndent(payload, "", "  ")
	resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", len(b))
	_, _ = w.Write([]byte(resp))
	_, _ = w.Write(b)
}
