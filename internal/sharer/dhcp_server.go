package sharer

// A small, self-contained DHCPv4 server used by the Windows NetNat
// mode (NetNat provides NAT but no DHCP). Pool .10-.100 by default,
// handing out gateway + DNS options. Handles Discover/Request/
// Release/Decline/Inform. Concurrency-safe; leases are in memory.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

// DHCP message types (option 53).
const (
	dhcpDiscover = 1
	dhcpOffer    = 2
	dhcpRequest  = 3
	dhcpDecline  = 4
	dhcpAck      = 5
	dhcpNak      = 6
	dhcpRelease  = 7
	dhcpInform   = 8
)

// dhcpOOBLen bounds the socket control-message buffer used on Windows
// for IP_PKTINFO; other platforms simply ignore the buffer.
const dhcpOOBLen = 128

// packet is a parsed DHCPv4/BOOTP packet (the subset we need).
type packet struct {
	op      byte
	xid     uint32
	secs    uint16
	flags   uint16
	ciaddr  net.IP
	yiaddr  net.IP
	siaddr  net.IP
	giaddr  net.IP
	chaddr  net.HardwareAddr
	options map[byte][]byte
}

var dhcpMagic = []byte{99, 130, 83, 99}

func parsePacket(data []byte) (*packet, error) {
	if len(data) < 240 {
		return nil, errors.New("dhcp packet too short")
	}
	if !bytes.Equal(data[236:240], dhcpMagic) {
		return nil, errors.New("dhcp packet missing magic cookie")
	}
	p := &packet{
		op:      data[0],
		xid:     binary.BigEndian.Uint32(data[4:8]),
		secs:    binary.BigEndian.Uint16(data[8:10]),
		flags:   binary.BigEndian.Uint16(data[10:12]),
		ciaddr:  ipCopy(data[12:16]),
		yiaddr:  ipCopy(data[16:20]),
		siaddr:  ipCopy(data[20:24]),
		giaddr:  ipCopy(data[24:28]),
		options: map[byte][]byte{},
	}
	hlen := int(data[2])
	if hlen > 16 {
		hlen = 16
	}
	if hlen > 0 {
		p.chaddr = net.HardwareAddr(append([]byte(nil), data[28:28+hlen]...))
	}
	rest := data[240:]
	for len(rest) > 0 {
		code := rest[0]
		if code == 255 { // end
			break
		}
		if code == 0 { // pad
			rest = rest[1:]
			continue
		}
		if len(rest) < 2 {
			break
		}
		l := int(rest[1])
		if len(rest) < 2+l {
			break
		}
		p.options[code] = append([]byte(nil), rest[2:2+l]...)
		rest = rest[2+l:]
	}
	return p, nil
}

func ipCopy(b []byte) net.IP {
	if len(b) != 4 {
		return nil
	}
	return net.IPv4(b[0], b[1], b[2], b[3])
}

func (p *packet) msgType() byte {
	if v, ok := p.options[53]; ok && len(v) > 0 {
		return v[0]
	}
	return 0
}

func (p *packet) optionIP(code byte) net.IP {
	if v, ok := p.options[code]; ok && len(v) == 4 {
		return ipCopy(v)
	}
	return nil
}

func (p *packet) hostname() string {
	if v, ok := p.options[12]; ok {
		return strings.TrimRight(string(v), "\x00")
	}
	return ""
}

// build serializes the packet. opts are appended in the given order.
func (p *packet) build(opts [][2]any) []byte {
	buf := make([]byte, 240, 576)
	buf[0] = p.op
	buf[1] = 1 // ethernet
	if len(p.chaddr) > 0 {
		buf[2] = byte(len(p.chaddr))
		copy(buf[28:44], p.chaddr)
	}
	binary.BigEndian.PutUint32(buf[4:8], p.xid)
	binary.BigEndian.PutUint16(buf[8:10], p.secs)
	binary.BigEndian.PutUint16(buf[10:12], p.flags)
	putIP(buf[12:16], p.ciaddr)
	putIP(buf[16:20], p.yiaddr)
	putIP(buf[20:24], p.siaddr)
	putIP(buf[24:28], p.giaddr)
	copy(buf[236:240], dhcpMagic)
	for _, o := range opts {
		code := o[0].(byte)
		var val []byte
		switch v := o[1].(type) {
		case byte:
			val = []byte{v}
		case []byte:
			val = v
		case uint32:
			val = make([]byte, 4)
			binary.BigEndian.PutUint32(val, v)
		case net.IP:
			val = v.To4()
		case string:
			val = []byte(v)
		}
		if val == nil {
			continue
		}
		buf = append(buf, code, byte(len(val)))
		buf = append(buf, val...)
	}
	buf = append(buf, 255)
	return buf
}

func putIP(dst []byte, ip net.IP) {
	if ip4 := ip.To4(); ip4 != nil {
		copy(dst, ip4)
	}
}

// ServerConfig configures the built-in DHCP server.
type ServerConfig struct {
	ListenAddr    string   // default "<ServerIP>:67"; tests may use 127.0.0.1:0 style ports via ListenPacket override
	ServerIP      net.IP   // e.g. 192.168.137.1
	PoolStart     net.IP   // e.g. 192.168.137.10
	PoolEnd       net.IP   // e.g. 192.168.137.100
	SubnetMask    net.IP   // default 255.255.255.0
	Gateway       net.IP   // default ServerIP
	DNS           []net.IP // default [ServerIP]; Windows fills this from the uplink DNS
	LeaseDuration time.Duration
	Interface     string
}

// DefaultWindowsConfig returns the NetNat-mode defaults:
// gateway 192.168.137.1/24, pool .10-.100. DNS intentionally does NOT
// use the gateway: NetNat is not a DNS proxy, so advertising
// 192.168.137.1 makes resolvers wait for a dead DNS endpoint first.
// enableNetNat overrides DNS with the uplink adapter's resolvers.
func DefaultWindowsConfig(iface string) ServerConfig {
	gw := net.IPv4(192, 168, 137, 1)
	return ServerConfig{
		ServerIP:      gw,
		PoolStart:     net.IPv4(192, 168, 137, 10),
		PoolEnd:       net.IPv4(192, 168, 137, 100),
		SubnetMask:    net.IPv4(255, 255, 255, 0),
		Gateway:       gw,
		DNS:           []net.IP{net.IPv4(223, 5, 5, 5), net.IPv4(114, 114, 114, 114)},
		LeaseDuration: 12 * time.Hour,
		Interface:     iface,
	}
}

type dhcpLease struct {
	ip       net.IP
	mac      string
	hostname string
	expires  time.Time
	offered  bool // reserved by an Offer, not yet ACKed
}

// DHCPServer is the built-in DHCP server.
type DHCPServer struct {
	cfg ServerConfig

	mu     sync.Mutex
	leases map[string]*dhcpLease // by MAC
	conn   *net.UDPConn
	done   chan struct{}
	closed bool
	now    func() time.Time

	// ifIndex is non-zero on Windows when the socket is pinned to the
	// downlink adapter with IP_PKTINFO. All replies then explicitly
	// leave through that adapter (see dhcp_socket_windows.go).
	ifIndex int
}

// NewDHCPServer validates cfg and returns a server (not yet listening).
func NewDHCPServer(cfg ServerConfig) (*DHCPServer, error) {
	if cfg.ServerIP == nil || cfg.PoolStart == nil || cfg.PoolEnd == nil {
		return nil, errors.New("dhcp: ServerIP, PoolStart and PoolEnd are required")
	}
	if ipToUint32(cfg.PoolStart) > ipToUint32(cfg.PoolEnd) {
		return nil, errors.New("dhcp: pool start is after pool end")
	}
	if cfg.SubnetMask == nil {
		cfg.SubnetMask = net.IPv4(255, 255, 255, 0)
	}
	if cfg.Gateway == nil {
		cfg.Gateway = cfg.ServerIP
	}
	if len(cfg.DNS) == 0 {
		cfg.DNS = []net.IP{cfg.ServerIP}
	}
	if cfg.LeaseDuration <= 0 {
		cfg.LeaseDuration = 12 * time.Hour
	}
	return &DHCPServer{cfg: cfg, leases: map[string]*dhcpLease{}, done: make(chan struct{}), now: time.Now}, nil
}

func ipToUint32(ip net.IP) uint32 {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ip4)
}

func uint32ToIP(v uint32) net.IP {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return net.IPv4(b[0], b[1], b[2], b[3])
}

// allocate returns an address for mac: its existing lease if still
// valid, the requested address if free and in-pool, else the lowest
// free pool address. Caller must hold s.mu.
func (s *DHCPServer) allocateLocked(mac string, requested net.IP) (net.IP, bool) {
	now := s.now()
	// Reap expired leases.
	for m, l := range s.leases {
		if now.After(l.expires) {
			delete(s.leases, m)
		}
	}
	if l, ok := s.leases[mac]; ok {
		return l.ip, true
	}
	used := map[uint32]bool{}
	for _, l := range s.leases {
		used[ipToUint32(l.ip)] = true
	}
	start, end := ipToUint32(s.cfg.PoolStart), ipToUint32(s.cfg.PoolEnd)
	if requested != nil {
		if r := ipToUint32(requested); r >= start && r <= end && !used[r] {
			return requested.To4(), true
		}
	}
	for v := start; v <= end; v++ {
		if !used[v] {
			return uint32ToIP(v), true
		}
	}
	return nil, false
}

func (s *DHCPServer) replyOptions(msgType byte) [][2]any {
	dns := []byte{}
	for _, d := range s.cfg.DNS {
		if ip4 := d.To4(); ip4 != nil {
			dns = append(dns, ip4...)
		}
	}
	broadcast := uint32ToIP(ipToUint32(s.cfg.ServerIP) | ^ipToUint32(s.cfg.SubnetMask))
	return [][2]any{
		{byte(53), msgType},
		{byte(54), s.cfg.ServerIP},
		{byte(51), uint32(s.cfg.LeaseDuration / time.Second)},
		{byte(58), uint32(s.cfg.LeaseDuration / 2 / time.Second)},
		{byte(59), uint32(s.cfg.LeaseDuration * 7 / 8 / time.Second)},
		{byte(1), s.cfg.SubnetMask},
		{byte(3), s.cfg.Gateway},
		{byte(6), dns},
		{byte(28), broadcast},
	}
}

// handle processes one request packet and returns the reply bytes
// (nil for no reply). Pure with respect to networking: unit-testable.
func (s *DHCPServer) handle(req *packet) []byte {
	if req.op != 1 { // BOOTREQUEST only
		return nil
	}
	mac := strings.ToLower(req.chaddr.String())
	if mac == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()

	reply := &packet{op: 2, xid: req.xid, flags: req.flags, chaddr: req.chaddr, siaddr: s.cfg.ServerIP}

	switch req.msgType() {
	case dhcpDiscover:
		ip, ok := s.allocateLocked(mac, req.optionIP(50))
		if !ok {
			return nil // pool exhausted; stay silent
		}
		s.leases[mac] = &dhcpLease{ip: ip, mac: mac, hostname: req.hostname(),
			expires: now.Add(2 * time.Minute), offered: true}
		reply.yiaddr = ip
		return reply.build(s.replyOptions(dhcpOffer))

	case dhcpRequest:
		// If the client selected a different server, drop our offer.
		if sid := req.optionIP(54); sid != nil && !sid.Equal(s.cfg.ServerIP) {
			if l, ok := s.leases[mac]; ok && l.offered {
				delete(s.leases, mac)
			}
			return nil
		}
		want := req.optionIP(50)
		if want == nil {
			want = req.ciaddr
		}
		ip, ok := s.allocateLocked(mac, want)
		if !ok || (want != nil && !want.IsUnspecified() && !ip.Equal(want)) {
			return reply.build([][2]any{{byte(53), byte(dhcpNak)}, {byte(54), s.cfg.ServerIP}})
		}
		s.leases[mac] = &dhcpLease{ip: ip, mac: mac, hostname: req.hostname(),
			expires: now.Add(s.cfg.LeaseDuration)}
		reply.yiaddr = ip
		return reply.build(s.replyOptions(dhcpAck))

	case dhcpRelease, dhcpDecline:
		delete(s.leases, mac)
		return nil

	case dhcpInform:
		reply.ciaddr = req.ciaddr
		return reply.build(s.replyOptions(dhcpAck))
	}
	return nil
}

// Start binds UDP/67 on the server IP (or ListenAddr), pins replies to
// cfg.Interface on Windows, and serves in the background.
func (s *DHCPServer) Start() error {
	addr := s.cfg.ListenAddr
	if addr == "" {
		addr = "0.0.0.0:67" // wildcard: broadcast Discovers are not delivered to sockets bound to a specific IP (notably on Windows)
	}
	udpAddr, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		return fmt.Errorf("dhcp server address %s: %w", addr, err)
	}
	conn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		return fmt.Errorf("dhcp server listen %s: %w (is another DHCP server or ICS already running? is Pi-Hub running as administrator?)", addr, err)
	}
	_ = setBroadcast(conn) // best effort; replies are broadcast
	ifIndex := 0
	if s.cfg.Interface != "" {
		ifIndex, err = enableInterfaceControl(conn, s.cfg.Interface)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("dhcp server bind to downlink %q: %w", s.cfg.Interface, err)
		}
	}
	s.mu.Lock()
	s.conn = conn
	s.ifIndex = ifIndex
	s.mu.Unlock()
	log.Printf("dhcp: listening on %s (ifIndex=%d)", conn.LocalAddr(), ifIndex)
	go s.serve(conn, ifIndex)
	return nil
}

func (s *DHCPServer) serve(conn *net.UDPConn, ifIndex int) {
	buf := make([]byte, 1500)
	oob := make([]byte, dhcpOOBLen)
	for {
		var n, recvIf int
		var src *net.UDPAddr
		var err error
		if ifIndex > 0 {
			n, recvIf, src, err = readDHCPDatagram(conn, buf, oob)
			if err == nil && recvIf != ifIndex {
				continue // DHCP from another adapter (e.g. Wi-Fi) is not for this pool
			}
		} else {
			n, src, err = conn.ReadFromUDP(buf)
		}
		if err != nil {
			select {
			case <-s.done:
			default:
				log.Printf("dhcp: read on ifIndex=%d: %v", ifIndex, err)
			}
			return
		}
		req, err := parsePacket(buf[:n])
		if err != nil {
			continue
		}
		reply := s.handle(req)
		if reply == nil {
			continue
		}
		// Reply by broadcast to the client port unless the client
		// already has an address and did not ask for broadcast.
		dst := &net.UDPAddr{IP: net.IPv4bcast, Port: 68}
		if req.flags&0x8000 == 0 && req.ciaddr != nil && !req.ciaddr.IsUnspecified() {
			dst = &net.UDPAddr{IP: req.ciaddr, Port: 68}
		} else if src != nil && src.Port != 68 && src.Port != 67 {
			// Non-standard source port (tests / relay): reply there.
			dst = src
		}
		err = writeDHCPDatagram(conn, reply, dst, ifIndex, s.cfg.ServerIP)
		// The first reply after a cable bounce can race the static
		// gateway address transitioning Tentative -> Preferred; Windows
		// then rejects IP_PKTINFO with WSAEADDRNOTAVAIL for a moment.
		// Retry briefly before dropping the offer (the client would
		// otherwise have to wait for its DHCP retransmit timer).
		for attempt := 0; err != nil && attempt < 2; attempt++ {
			time.Sleep(600 * time.Millisecond)
			err = writeDHCPDatagram(conn, reply, dst, ifIndex, s.cfg.ServerIP)
		}
		if err != nil {
			log.Printf("dhcp: send reply to %s (%s): %v", dst, req.chaddr.String(), err)
			continue
		}
		log.Printf("dhcp: %s %s -> %s (xid=%08x if=%d)", req.chaddr.String(), req.msgTypeName(), dst, req.xid, recvIf)
	}
}

func (p *packet) msgTypeName() string {
	switch p.msgType() {
	case dhcpDiscover:
		return "DISCOVER"
	case dhcpOffer:
		return "OFFER"
	case dhcpRequest:
		return "REQUEST"
	case dhcpDecline:
		return "DECLINE"
	case dhcpAck:
		return "ACK"
	case dhcpNak:
		return "NAK"
	case dhcpRelease:
		return "RELEASE"
	case dhcpInform:
		return "INFORM"
	default:
		return fmt.Sprintf("type-%d", p.msgType())
	}
}

// Stop shuts the server down. Safe to call multiple times.
func (s *DHCPServer) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.done)
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

// Leases returns the current (non-expired, ACKed or offered) leases.
func (s *DHCPServer) Leases() []model.Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := []model.Lease{}
	for _, l := range s.leases {
		if now.After(l.expires) {
			continue
		}
		out = append(out, model.Lease{
			IP: l.ip.String(), MAC: l.mac, Hostname: l.hostname,
			ExpiresAt: l.expires.Unix(), Interface: s.cfg.Interface,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}
