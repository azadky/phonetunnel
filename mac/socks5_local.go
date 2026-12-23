package main

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

type LocalSocks5Server struct {
	listenAddr string
	upstream   *UpstreamManager
	ln         net.Listener

	activeTCP atomic.Int64
	activeUDP atomic.Int64
}

func NewLocalSocks5Server(listenAddr string, upstream *UpstreamManager) *LocalSocks5Server {
	return &LocalSocks5Server{
		listenAddr: listenAddr,
		upstream:   upstream,
	}
}

func (s *LocalSocks5Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		return err
	}
	s.ln = ln
	log.Printf("[SOCKS5] Yerel SOCKS5 sunucusu hazır: %s (TCP + UDP)", s.listenAddr)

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
			go s.handleConn(ctx, conn)
		}
	}()
	return nil
}

func (s *LocalSocks5Server) Stats() (int64, int64) {
	return s.activeTCP.Load(), s.activeUDP.Load()
}

func (s *LocalSocks5Server) handleConn(ctx context.Context, client net.Conn) {
	defer client.Close()
	if tc, ok := client.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	// Accept No Auth (0x00) locally on 127.0.0.1
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(client, reqHdr); err != nil || reqHdr[0] != 0x05 {
		return
	}
	cmd := reqHdr[1]
	atyp := reqHdr[3]

	var addrBytes []byte
	switch atyp {
	case 0x01:
		addrBytes = make([]byte, 4)
		if _, err := io.ReadFull(client, addrBytes); err != nil {
			return
		}
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(client, lb); err != nil {
			return
		}
		addrBytes = make([]byte, 1+int(lb[0]))
		addrBytes[0] = lb[0]
		if _, err := io.ReadFull(client, addrBytes[1:]); err != nil {
			return
		}
	case 0x04:
		addrBytes = make([]byte, 16)
		if _, err := io.ReadFull(client, addrBytes); err != nil {
			return
		}
	default:
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	pbuf := make([]byte, 2)
	if _, err := io.ReadFull(client, pbuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(pbuf)

	_ = client.SetDeadline(time.Time{})

	switch cmd {
	case 0x01:
		s.handleTCPConnect(ctx, client, atyp, addrBytes, port)
	case 0x03:
		s.handleUDPAssociate(ctx, client)
	default:
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	}
}

func (s *LocalSocks5Server) handleTCPConnect(ctx context.Context, client net.Conn, atyp byte, addrBytes []byte, port uint16) {
	// Mobile carrier is IPv4-only; fail IPv6 immediately so Happy Eyeballs uses IPv4 with zero delay
	if atyp == 0x04 {
		_, _ = client.Write([]byte{0x05, 0x04, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	s.activeTCP.Add(1)
	defer s.activeTCP.Add(-1)

	remote, err := s.upstream.DialUpstreamTCP(ctx, atyp, addrBytes, port)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer remote.Close()

	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remote, client)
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

func (s *LocalSocks5Server) handleUDPAssociate(ctx context.Context, tcpCtrl net.Conn) {
	s.activeUDP.Add(1)
	defer s.activeUDP.Add(-1)

	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_, _ = tcpCtrl.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer udpConn.Close()

	uotConn, err := s.upstream.DialUpstreamUoT(ctx)
	if err != nil {
		_, _ = tcpCtrl.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer uotConn.Close()

	localUDPAddr := udpConn.LocalAddr().(*net.UDPAddr)
	reply := []byte{
		0x05, 0x00, 0x00, 0x01,
		127, 0, 0, 1,
		byte(localUDPAddr.Port >> 8), byte(localUDPAddr.Port & 0xFF),
	}
	if _, err := tcpCtrl.Write(reply); err != nil {
		return
	}

	// Monitor TCP control connection: closing TCP control ends UDP associate per RFC 1928
	go func() {
		buf := make([]byte, 16)
		for {
			_, err := tcpCtrl.Read(buf)
			if err != nil {
				_ = udpConn.Close()
				_ = uotConn.Close()
				return
			}
		}
	}()

	var (
		peerMu   sync.RWMutex
		peerAddr *net.UDPAddr
		writeMu  sync.Mutex
	)

	// Phone UoT -> Local UDP client
	go func() {
		lenBuf := make([]byte, 2)
		for {
			_ = uotConn.SetReadDeadline(time.Now().Add(30 * time.Second))
			if _, err := io.ReadFull(uotConn, lenBuf); err != nil {
				_ = udpConn.Close()
				return
			}
			frameLen := int(binary.BigEndian.Uint16(lenBuf))
			if frameLen == 0 {
				continue // keepalive pong
			}
			frame := make([]byte, frameLen)
			if _, err := io.ReadFull(uotConn, frame); err != nil {
				_ = udpConn.Close()
				return
			}
			peerMu.RLock()
			dst := peerAddr
			peerMu.RUnlock()
			if dst == nil {
				continue
			}
			// Prepend SOCKS5 UDP header: RSV(0,0), FRAG(0) + frame(ATYP+ADDR+PORT+PAYLOAD)
			pkt := make([]byte, 3+frameLen)
			copy(pkt[3:], frame)
			_, _ = udpConn.WriteToUDP(pkt, dst)
		}
	}()

	// Local UDP client -> Phone UoT (with idle timeout so completed DNS queries clean up promptly)
	buf := make([]byte, 65535)
	for {
		_ = udpConn.SetReadDeadline(time.Now().Add(25 * time.Second))
		n, src, err := udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 10 {
			continue
		}
		// RFC 1928 UDP header: RSV(2) FRAG(1) ATYP(1) ...
		if buf[2] != 0x00 {
			continue // fragmentation unsupported
		}
		atyp := buf[3]
		// Skip IPv6 UDP and QUIC (UDP/443) so browsers cleanly use reliable HTTP/2 TCP/443
		if atyp == 0x04 {
			continue
		}
		if atyp == 0x01 && n >= 10 {
			dstPort := binary.BigEndian.Uint16(buf[8:10])
			if dstPort == 443 {
				continue
			}
		}

		peerMu.Lock()
		peerAddr = src
		peerMu.Unlock()

		framePayload := buf[3:n]
		if len(framePayload) > 65535 {
			continue
		}
		wire := make([]byte, 2+len(framePayload))
		binary.BigEndian.PutUint16(wire[0:2], uint16(len(framePayload)))
		copy(wire[2:], framePayload)

		writeMu.Lock()
		_ = uotConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, werr := uotConn.Write(wire)
		writeMu.Unlock()
		if werr != nil {
			return
		}
	}
}
