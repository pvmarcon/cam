package ppcs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// DiscoveredCamera describes a V360 Pro camera discovered on the LAN.
type DiscoveredCamera struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
	DID  DID    `json:"-"`
	ID   string `json:"did"`
}

type lanTarget struct {
	localIP   net.IP
	broadcast net.IP
}

// Discover broadcasts PPCS LAN_SEARCH (0x30) across all active IPv4 interfaces
// (or a specific bindIP if provided) and returns discovered cameras.
func Discover(ctx context.Context, bindIP string, timeout time.Duration) ([]DiscoveredCamera, error) {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}

	var targets []lanTarget
	if bindIP != "" {
		ip := net.ParseIP(bindIP).To4()
		if ip == nil {
			return nil, fmt.Errorf("invalid bind IP: %s", bindIP)
		}
		bcast := computeBroadcastForIP(ip)
		targets = append(targets, lanTarget{localIP: ip, broadcast: bcast})
	} else {
		targets = enumerateLANBroadcasts()
	}

	if len(targets) == 0 {
		targets = append(targets, lanTarget{
			localIP:   net.IPv4zero,
			broadcast: net.IPv4bcast,
		})
	}

	var (
		mu    sync.Mutex
		found = make(map[string]DiscoveredCamera)
		wg    sync.WaitGroup
	)

	probe := BuildLanSearch()
	deadline := time.Now().Add(timeout)

	for _, t := range targets {
		wg.Add(1)
		go func(t lanTarget) {
			defer wg.Done()
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: t.localIP, Port: 0})
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(deadline)

			// Send twice for reliability over Wi-Fi.
			_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: t.broadcast, Port: DiscoveryPort})
			if !t.broadcast.Equal(net.IPv4bcast) {
				_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: net.IPv4bcast, Port: DiscoveryPort})
			}

			go func() {
				select {
				case <-ctx.Done():
					_ = conn.SetReadDeadline(time.Now())
				case <-time.After(350 * time.Millisecond):
					_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: t.broadcast, Port: DiscoveryPort})
				}
			}()

			buf := make([]byte, 2048)
			for {
				n, addr, err := conn.ReadFromUDP(buf)
				if err != nil {
					return
				}
				if n >= 24 && buf[0] == MagicTransport && buf[1] == PktPunch {
					did, err := ParseDID(buf[4:24])
					if err != nil {
						continue
					}
					cam := DiscoveredCamera{
						IP:   addr.IP.String(),
						Port: addr.Port,
						DID:  did,
						ID:   did.String(),
					}
					mu.Lock()
					found[cam.ID] = cam
					mu.Unlock()
				}
			}
		}(t)
	}

	wg.Wait()

	out := make([]DiscoveredCamera, 0, len(found))
	for _, c := range found {
		out = append(out, c)
	}
	return out, nil
}

func computeBroadcastForIP(ip net.IP) net.IP {
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				v4 := ipNet.IP.To4()
				if v4 != nil && v4.Equal(ip) {
					return subnetBroadcast(v4, ipNet.Mask)
				}
			}
		}
	}
	b := make(net.IP, 4)
	copy(b, ip)
	b[3] = 255
	return b
}

func enumerateLANBroadcasts() []lanTarget {
	var res []lanTarget
	ifaces, err := net.Interfaces()
	if err != nil {
		return res
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			bcast := subnetBroadcast(v4, ipNet.Mask)
			res = append(res, lanTarget{localIP: v4, broadcast: bcast})
		}
	}
	return res
}

func subnetBroadcast(ip net.IP, mask net.IPMask) net.IP {
	b := make(net.IP, 4)
	if len(mask) == 16 {
		mask = mask[12:16]
	}
	for i := 0; i < 4; i++ {
		b[i] = ip[i] | ^mask[i]
	}
	return b
}

// Session is an active local LAN-direct UDP PPCS session with a V360 Pro camera.
type Session struct {
	Camera DiscoveredCamera

	conn    *net.UDPConn
	camAddr *net.UDPAddr

	txMu   sync.Mutex
	txSeq  [8]uint16
	closed chan struct{}
	once   sync.Once

	rxMu   sync.Mutex
	rxBuf  [8]*channelAssembler
	onData func(channel byte, data []byte)
	onDrop func(channel byte, dropped uint64)

	lastRxMu sync.Mutex
	lastRx   time.Time
}

type channelAssembler struct {
	initialized bool
	nextSeq     uint16
	pending     map[uint16][]byte
	waitSince   time.Time
}

func newChannelAssembler() *channelAssembler {
	return &channelAssembler{
		pending: make(map[uint16][]byte, 64),
	}
}

func seqDiff(a, b uint16) int32 {
	// Signed 16-bit modular difference (a - b).
	return int32(int16(a - b))
}

// ConnectLAN discovers (or selects) a camera via LAN_SEARCH and opens a direct UDP PPCS session.
// Note: Because V360 Pro creates a fresh ephemeral UDP port per LAN_SEARCH socket,
// the discovery socket itself becomes the session socket.
func ConnectLAN(ctx context.Context, bindIP, targetIP, targetDID string, timeout time.Duration) (*Session, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	type attempt struct {
		localIP   net.IP
		broadcast net.IP
	}
	var attempts []attempt
	if bindIP != "" {
		ip := net.ParseIP(bindIP).To4()
		if ip == nil {
			return nil, fmt.Errorf("invalid bind IP %q", bindIP)
		}
		attempts = append(attempts, attempt{localIP: ip, broadcast: computeBroadcastForIP(ip)})
	} else {
		for _, t := range enumerateLANBroadcasts() {
			attempts = append(attempts, attempt{localIP: t.localIP, broadcast: t.broadcast})
		}
	}
	if len(attempts) == 0 {
		attempts = append(attempts, attempt{localIP: net.IPv4zero, broadcast: net.IPv4bcast})
	}

	type result struct {
		conn    *net.UDPConn
		cam     DiscoveredCamera
		camAddr *net.UDPAddr
	}

	resCh := make(chan result, len(attempts))
	subCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	probe := BuildLanSearch()

	for _, at := range attempts {
		go func(at attempt) {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: at.localIP, Port: 0})
			if err != nil {
				return
			}
			_ = conn.SetReadBuffer(2 * 1024 * 1024)
			_ = conn.SetWriteBuffer(512 * 1024)

			sendProbe := func() {
				_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: at.broadcast, Port: DiscoveryPort})
				if !at.broadcast.Equal(net.IPv4bcast) {
					_, _ = conn.WriteToUDP(probe, &net.UDPAddr{IP: net.IPv4bcast, Port: DiscoveryPort})
				}
			}
			sendProbe()

			doneStop := make(chan struct{})
			go func() {
				t := time.NewTicker(350 * time.Millisecond)
				defer t.Stop()
				for {
					select {
					case <-subCtx.Done():
						_ = conn.SetReadDeadline(time.Now())
						return
					case <-doneStop:
						return
					case <-t.C:
						sendProbe()
					}
				}
			}()

			buf := make([]byte, 2048)
			for {
				_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
				n, addr, err := conn.ReadFromUDP(buf)
				if err != nil {
					if subCtx.Err() != nil {
						close(doneStop)
						_ = conn.Close()
						return
					}
					continue
				}
				if n >= 24 && buf[0] == MagicTransport && buf[1] == PktPunch {
					did, err := ParseDID(buf[4:24])
					if err != nil {
						continue
					}
					camIP := addr.IP.String()
					if targetIP != "" && camIP != targetIP {
						continue
					}
					if targetDID != "" && did.String() != targetDID {
						continue
					}
					close(doneStop)
					_ = conn.SetReadDeadline(time.Time{})
					cam := DiscoveredCamera{
						IP:   camIP,
						Port: addr.Port,
						DID:  did,
						ID:   did.String(),
					}
					select {
					case resCh <- result{conn: conn, cam: cam, camAddr: addr}:
					default:
						_ = conn.Close()
					}
					return
				}
			}
		}(at)
	}

	var chosen result
	select {
	case chosen = <-resCh:
		cancel()
	case <-subCtx.Done():
		return nil, errors.New("no V360 Pro camera responded to LAN discovery")
	}

	// Drain any extra sockets that arrived simultaneously.
	go func() {
		time.Sleep(150 * time.Millisecond)
		for {
			select {
			case extra := <-resCh:
				_ = extra.conn.Close()
			default:
				return
			}
		}
	}()

	// Complete LAN-direct handshake: send P2P_RDY (0x42) + ALIVE (0xE0).
	if _, err := chosen.conn.WriteToUDP(BuildP2PRdy(chosen.cam.DID.Raw), chosen.camAddr); err != nil {
		_ = chosen.conn.Close()
		return nil, fmt.Errorf("send P2P_RDY: %w", err)
	}
	_, _ = chosen.conn.WriteToUDP(BuildAlive(), chosen.camAddr)

	s := &Session{
		Camera:  chosen.cam,
		conn:    chosen.conn,
		camAddr: chosen.camAddr,
		closed:  make(chan struct{}),
		lastRx:  time.Now(),
	}
	for i := range s.rxBuf {
		s.rxBuf[i] = newChannelAssembler()
	}
	return s, nil
}

// Start begins the background UDP receive loop and keepalive loop.
func (s *Session) Start(onData func(channel byte, data []byte), onDrop func(channel byte, dropped uint64)) {
	s.onData = onData
	s.onDrop = onDrop
	go s.readLoop()
	go s.keepaliveLoop()
}

// Done returns a channel closed when the session terminates.
func (s *Session) Done() <-chan struct{} {
	return s.closed
}

// Close sends PPCS CLOSE (0xF0) and shuts down the UDP socket.
func (s *Session) Close() {
	s.once.Do(func() {
		_, _ = s.conn.WriteToUDP(BuildClose(), s.camAddr)
		close(s.closed)
		_ = s.conn.Close()
	})
}

// WriteChannel sends payload over a PPCS DRW channel, splitting into <=1024 byte chunks.
func (s *Session) WriteChannel(channel byte, data []byte) error {
	const maxChunk = 1024
	s.txMu.Lock()
	defer s.txMu.Unlock()

	for off := 0; off < len(data); off += maxChunk {
		end := off + maxChunk
		if end > len(data) {
			end = len(data)
		}
		seq := s.txSeq[channel]
		s.txSeq[channel]++
		pkt := BuildDRW(channel, seq, data[off:end])
		if _, err := s.conn.WriteToUDP(pkt, s.camAddr); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) keepaliveLoop() {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-s.closed:
			return
		case <-ticker.C:
			s.lastRxMu.Lock()
			age := time.Since(s.lastRx)
			s.lastRxMu.Unlock()
			if age > 8*time.Second {
				s.Close()
				return
			}
			_, _ = s.conn.WriteToUDP(BuildAlive(), s.camAddr)
		}
	}
}

func (s *Session) readLoop() {
	defer s.Close()
	buf := make([]byte, 4096)

	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-s.closed:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				s.flushStalledChannels()
				continue
			}
			return
		}
		if n < 4 || buf[0] != MagicTransport {
			continue
		}

		s.lastRxMu.Lock()
		s.lastRx = time.Now()
		s.lastRxMu.Unlock()

		switch buf[1] {
		case PktAlive:
			_, _ = s.conn.WriteToUDP(BuildAliveAck(), s.camAddr)
		case PktAliveAck:
			// keepalive ok
		case PktClose:
			return
		case PktDRWAck:
			// acknowledged
		case PktDRW:
			if n < 8 {
				continue
			}
			ch := buf[5]
			seq := binary.BigEndian.Uint16(buf[6:8])
			// Immediately acknowledge packet so camera keeps streaming at full speed.
			_, _ = s.conn.WriteToUDP(BuildDRWAck(ch, seq), s.camAddr)
			if int(ch) >= len(s.rxBuf) {
				continue
			}
			payload := make([]byte, n-8)
			copy(payload, buf[8:n])
			s.handleDRW(ch, seq, payload)
		}
	}
}

func (s *Session) handleDRW(ch byte, seq uint16, payload []byte) {
	s.rxMu.Lock()
	asm := s.rxBuf[ch]
	if !asm.initialized {
		asm.initialized = true
		asm.nextSeq = seq
	}

	diff := seqDiff(seq, asm.nextSeq)
	if diff < 0 {
		// Duplicate/old packet already delivered.
		s.rxMu.Unlock()
		return
	}

	var ready [][]byte
	if diff == 0 {
		ready = append(ready, payload)
		asm.nextSeq++
		asm.waitSince = time.Time{}
		for {
			next, ok := asm.pending[asm.nextSeq]
			if !ok {
				break
			}
			delete(asm.pending, asm.nextSeq)
			ready = append(ready, next)
			asm.nextSeq++
		}
		if len(asm.pending) > 0 {
			asm.waitSince = time.Now()
		}
	} else {
		asm.pending[seq] = payload
		if asm.waitSince.IsZero() {
			asm.waitSince = time.Now()
		}
		// If gap gets too large or waits too long on live media, skip missing seq to avoid permanent stall.
		if ch == ChannelLive && (len(asm.pending) > 48 || time.Since(asm.waitSince) > 180*time.Millisecond) {
			dropped := s.skipGapLocked(asm)
			if dropped > 0 && s.onDrop != nil {
				s.onDrop(ch, dropped)
			}
			for {
				next, ok := asm.pending[asm.nextSeq]
				if !ok {
					break
				}
				delete(asm.pending, asm.nextSeq)
				ready = append(ready, next)
				asm.nextSeq++
			}
		}
	}
	s.rxMu.Unlock()

	if s.onData != nil {
		for _, chunk := range ready {
			s.onData(ch, chunk)
		}
	}
}

func (s *Session) flushStalledChannels() {
	s.rxMu.Lock()
	asm := s.rxBuf[ChannelLive]
	if len(asm.pending) == 0 || time.Since(asm.waitSince) < 250*time.Millisecond {
		s.rxMu.Unlock()
		return
	}
	dropped := s.skipGapLocked(asm)
	var ready [][]byte
	for {
		next, ok := asm.pending[asm.nextSeq]
		if !ok {
			break
		}
		delete(asm.pending, asm.nextSeq)
		ready = append(ready, next)
		asm.nextSeq++
	}
	s.rxMu.Unlock()

	if dropped > 0 && s.onDrop != nil {
		s.onDrop(ChannelLive, dropped)
	}
	if s.onData != nil {
		for _, chunk := range ready {
			s.onData(ChannelLive, chunk)
		}
	}
}

func (s *Session) skipGapLocked(asm *channelAssembler) uint64 {
	if len(asm.pending) == 0 {
		return 0
	}
	var best uint16
	bestDiff := int32(1 << 30)
	for seq := range asm.pending {
		d := seqDiff(seq, asm.nextSeq)
		if d > 0 && d < bestDiff {
			bestDiff = d
			best = seq
		}
	}
	if bestDiff == int32(1<<30) {
		return 0
	}
	asm.nextSeq = best
	asm.waitSince = time.Now()
	return uint64(bestDiff)
}
