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
					time.Sleep(50 * time.Millisecond)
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

	genCtx := s.upstream.GenContext()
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

	// Cancel stale connections immediately if upstream switches (USB <-> Hotspot / wake)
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

// extractSocks5UDPDest validates RFC 1928 UDP header and returns (atyp, dstPort, ok).
func extractSocks5UDPDest(pkt []byte) (byte, uint16, bool) {
	n := len(pkt)
	if n < 10 || pkt[2] != 0x00 {
		return 0, 0, false
	}
	atyp := pkt[3]
	switch atyp {
	case 0x01: // IPv4: 4 + 4 + 2 = 10
		if n < 10 {
			return 0, 0, false
		}
		return atyp, binary.BigEndian.Uint16(pkt[8:10]), true
	case 0x03: // Domain: 4 + 1 + len + 2
		if n < 7 {
			return 0, 0, false
		}
		dlen := int(pkt[4])
		if n < 4+1+dlen+2 {
			return 0, 0, false
		}
		return atyp, binary.BigEndian.Uint16(pkt[5+dlen : 7+dlen]), true
	case 0x04: // IPv6: 4 + 16 + 2 = 22
		if n < 22 {
			return 0, 0, false
		}
		return atyp, binary.BigEndian.Uint16(pkt[20:22]), true
	default:
		return 0, 0, false
	}
}

// handleUDPAssociate dials Android's UoT (0xF3) LAZILY only after receiving the first non-filtered
// IPv4 UDP packet. Blocked IPv6 and QUIC (UDP/443) flows close immediately without opening any
// zombie socket on Android, while DNS (53) and online game UDP flows pass smoothly.
func (s *LocalSocks5Server) handleUDPAssociate(ctx context.Context, tcpCtrl net.Conn) {
	udpConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		_, _ = tcpCtrl.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer udpConn.Close()

	localUDPAddr := udpConn.LocalAddr().(*net.UDPAddr)
	reply := []byte{
		0x05, 0x00, 0x00, 0x01,
		127, 0, 0, 1,
		byte(localUDPAddr.Port >> 8), byte(localUDPAddr.Port & 0xFF),
	}
	if _, err := tcpCtrl.Write(reply); err != nil {
		return
	}

	var (
		uotMu   sync.Mutex
		uotConn net.Conn
		peerMu  sync.RWMutex
		peerAddr *net.UDPAddr
		writeMu sync.Mutex
		closed  atomic.Bool
	)

	closeAll := func() {
		if closed.Swap(true) {
			return
		}
		_ = udpConn.Close()
		uotMu.Lock()
		if uotConn != nil {
			_ = uotConn.Close()
		}
		uotMu.Unlock()
	}
	defer closeAll()

	// Monitor TCP control connection: closing TCP control ends UDP associate per RFC 1928
	go func() {
		buf := make([]byte, 16)
		for {
			if _, err := tcpCtrl.Read(buf); err != nil {
				closeAll()
				return
			}
		}
	}()

	buf := make([]byte, 65535)
	wireBuf := make([]byte, 65537)
	uotStarted := false

	for {
		_ = udpConn.SetReadDeadline(time.Now().Add(35 * time.Second))
		n, src, err := udpConn.ReadFromUDP(buf)
		if err != nil {
			return
		}

		atyp, dstPort, ok := extractSocks5UDPDest(buf[:n])
		if !ok {
			continue
		}
		// Reject IPv6 UDP and QUIC (UDP/443) for BOTH IPv4 and Domain targets.
		// If this is the very first packet, exit immediately with zero upstream sockets opened!
		if atyp == 0x04 || dstPort == 443 {
			if !uotStarted {
				return
			}
			continue
		}

		peerMu.Lock()
		peerAddr = src
		peerMu.Unlock()

		// Lazily open UoT connection on first real allowed UDP packet (DNS, games, VoIP, etc.)
		if !uotStarted {
			genCtx := s.upstream.GenContext()
			conn, derr := s.upstream.DialUpstreamUoT(ctx)
			if derr != nil {
				return
			}
			uotMu.Lock()
			if closed.Load() {
				uotMu.Unlock()
				_ = conn.Close()
				return
			}
			uotConn = conn
			uotMu.Unlock()
			uotStarted = true

			s.activeUDP.Add(1)
			defer s.activeUDP.Add(-1)

			doneCh := make(chan struct{})
			defer close(doneCh)

			// Tear down on upstream switch / shutdown (exits cleanly via doneCh when UDP session ends!)
			go func(gctx context.Context) {
				select {
				case <-gctx.Done():
					closeAll()
				case <-ctx.Done():
					closeAll()
				case <-doneCh:
				}
			}(genCtx)

			// Phone UoT -> Local UDP client
			go func(c net.Conn) {
				lenBuf := make([]byte, 2)
				frameBuf := make([]byte, 65538)
				for {
					_ = c.SetReadDeadline(time.Now().Add(35 * time.Second))
					if _, rerr := io.ReadFull(c, lenBuf); rerr != nil {
						closeAll()
						return
					}
					frameLen := int(binary.BigEndian.Uint16(lenBuf))
					if frameLen == 0 {
						continue
					}
					if _, rerr := io.ReadFull(c, frameBuf[3:3+frameLen]); rerr != nil {
						closeAll()
						return
					}
					frameBuf[0], frameBuf[1], frameBuf[2] = 0x00, 0x00, 0x00
					peerMu.RLock()
					dst := peerAddr
					peerMu.RUnlock()
					if dst != nil {
						_, _ = udpConn.WriteToUDP(frameBuf[:3+frameLen], dst)
						// Refresh client read deadline on reverse activity too
						_ = udpConn.SetReadDeadline(time.Now().Add(35 * time.Second))
					}
				}
			}(conn)
		}

		frameLen := n - 3
		if frameLen <= 0 || frameLen > 65535 {
			continue
		}
		binary.BigEndian.PutUint16(wireBuf[0:2], uint16(frameLen))
		copy(wireBuf[2:2+frameLen], buf[3:n])

		writeMu.Lock()
		_ = uotConn.SetWriteDeadline(time.Now().Add(8 * time.Second))
		_, werr := uotConn.Write(wireBuf[:2+frameLen])
		writeMu.Unlock()
		if werr != nil {
			return
		}
	}
}
