// Package discovery maintains the table of embedded devices seen
// via pi-agent UDP heartbeats (port 45678) merged with DHCP leases,
// and probes TCP/22 so the UI can show SSH reachability.
package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wook-WYL/pi-hub/internal/model"
)

const (
	// HeartbeatPort is the UDP port pi-agent broadcasts to.
	HeartbeatPort = 45678
	// OnlineWindow: heartbeats arrive every 3s; >10s of silence = offline.
	OnlineWindow = 10 * time.Second
	// PruneAfter removes long-gone devices from the table.
	PruneAfter = 10 * time.Minute
)

// Store is a concurrency-safe device table.
type Store struct {
	mu      sync.RWMutex
	devices map[string]*model.Device
	now     func() time.Time
	// DialTCP is injectable for tests; nil means net.DialTimeout.
	DialTCP func(network, addr string, timeout time.Duration) (net.Conn, error)
}

// NewStore returns an empty device store.
func NewStore() *Store {
	return &Store{devices: map[string]*model.Device{}, now: time.Now}
}

func normalizeMAC(mac string) string {
	return strings.ToLower(strings.TrimSpace(mac))
}

// usableNeighborAddr rejects addresses that can never identify a
// directly reachable device. Windows neighbor tables include the
// limited broadcast address, multicast group mappings (224.0.0.0/4)
// and the local host itself.
func usableNeighborAddr(ipText string) bool {
	ip := net.ParseIP(ipText).To4()
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLoopback() || ip.Equal(net.IPv4bcast) {
		return false
	}
	return true
}

// unicastMAC reports whether mac is a real unicast Ethernet address.
// The multicast bit (LSB of the first octet) rejects 01:00:5e:...
// multicast mappings and ff:ff:ff:ff:ff:ff broadcast entries.
func unicastMAC(mac string) bool {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
		return false
	}
	for _, b := range hw {
		if b != 0 {
			return true
		}
	}
	return false
}

// IngestHeartbeat records one heartbeat. sourceIP is the UDP source
// address: it is the address that demonstrably reaches the device,
// so it corrects/fills eth_ip when the agent's self-report is empty
// or stale, and is preferred for agent proxying.
func (s *Store) IngestHeartbeat(hb model.Heartbeat, sourceIP string) {
	if hb.DeviceID == "" {
		if hb.EthMAC != "" {
			hb.DeviceID = "dev-" + strings.ReplaceAll(normalizeMAC(hb.EthMAC), ":", "")
		} else if sourceIP != "" {
			hb.DeviceID = "dev-" + sourceIP
		} else {
			return
		}
	}
	if hb.AgentPort <= 0 {
		hb.AgentPort = 18080
	}
	if hb.EthIP == "" && sourceIP != "" && sourceIP != hb.WlanIP {
		hb.EthIP = sourceIP
	}
	now := s.now().Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[hb.DeviceID]
	if !ok {
		// A DHCP/ARP/active-probe placeholder for the same MAC gets
		// upgraded to the real agent ID. Do not require !HasAgent here:
		// the active HTTP probe may already have marked the placeholder
		// as an agent before the first UDP heartbeat arrives. Keeping
		// both would show duplicate cards for the same physical device.
		for id, existing := range s.devices {
			sameMAC := hb.EthMAC != "" && existing.EthMAC != "" &&
				normalizeMAC(existing.EthMAC) == normalizeMAC(hb.EthMAC)
			sameIP := hb.EthIP != "" && existing.EthIP == hb.EthIP
			if sameMAC || sameIP {
				delete(s.devices, id)
				d = existing
				d.DeviceID = hb.DeviceID
				break
			}
		}
	}
	if d == nil {
		d = &model.Device{DeviceID: hb.DeviceID}
	}
	sshReachable, sshChecked := d.SSHReachable, d.SSHCheckedAt
	*d = model.Device{
		DeviceID:      hb.DeviceID,
		Hostname:      hb.Hostname,
		Model:         hb.Model,
		EthIP:         hb.EthIP,
		EthMAC:        normalizeMAC(hb.EthMAC),
		WlanIP:        hb.WlanIP,
		WlanSSID:      hb.WlanSSID,
		AgentPort:     hb.AgentPort,
		TokenRequired: hb.TokenRequired,
		LastSeen:      now,
		SourceIP:      sourceIP,
		Source:        "agent",
		HasAgent:      true,
		LastHeartbeat: now,
		SSHReachable:  sshReachable,
		SSHCheckedAt:  sshChecked,
		Metrics:       hb.Metrics,
	}
	if d.Hostname == "" {
		d.Hostname = hb.DeviceID
	}
	s.devices[hb.DeviceID] = d
}

// MergeLeases folds DHCP leases into the table: matched by MAC they
// enrich an agent device; unmatched leases become DHCP-only devices
// (still useful: you can SSH to them even without pi-agent).
func (s *Store) MergeLeases(leases []model.Lease) {
	now := s.now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, lease := range leases {
		if lease.IP == "" {
			continue
		}
		mac := normalizeMAC(lease.MAC)
		var match *model.Device
		for _, d := range s.devices {
			if mac != "" && normalizeMAC(d.EthMAC) == mac {
				match = d
				break
			}
			if d.EthIP == lease.IP && !d.HasAgent {
				match = d
				break
			}
		}
		if match != nil {
			match.EthIP = lease.IP
			if match.EthMAC == "" {
				match.EthMAC = mac
			}
			if match.Hostname == "" && lease.Hostname != "" {
				match.Hostname = lease.Hostname
			}
			if match.HasAgent && !strings.Contains(match.Source, "dhcp") {
				match.Source += "+dhcp"
			}
			if !match.HasAgent {
				match.LastSeen = now
			}
			continue
		}
		id := "dhcp-" + strings.ReplaceAll(mac, ":", "")
		if mac == "" {
			id = "dhcp-" + lease.IP
		}
		hostname := lease.Hostname
		if hostname == "" {
			hostname = "unknown (" + lease.IP + ")"
		}
		s.devices[id] = &model.Device{
			DeviceID: id, Hostname: hostname,
			EthIP: lease.IP, EthMAC: mac, AgentPort: 18080,
			LastSeen: now, Source: "dhcp",
		}
	}
}

// List returns devices sorted online-first, then by hostname.
// Devices unseen for PruneAfter are dropped.
func (s *Store) List() []model.Device {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]model.Device, 0, len(s.devices))
	for id, d := range s.devices {
		if now.Unix()-d.LastSeen > int64(PruneAfter/time.Second) {
			delete(s.devices, id)
			continue
		}
		cp := *d
		last := d.LastSeen
		if d.HasAgent && d.LastHeartbeat > 0 {
			last = d.LastHeartbeat
		}
		cp.Online = now.Unix()-last <= int64(OnlineWindow/time.Second)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Hostname < out[j].Hostname
	})
	return out
}

// Get returns one device by ID.
func (s *Store) Get(id string) (model.Device, bool) {
	for _, d := range s.List() {
		if d.DeviceID == id {
			return d, true
		}
	}
	return model.Device{}, false
}

// ProbeSSH checks TCP/22 reachability for all known device IPs with
// bounded concurrency (16) and a short timeout.
func (s *Store) ProbeSSH(ctx context.Context) {
	devices := s.List()
	dial := s.DialTCP
	if dial == nil {
		dial = net.DialTimeout
	}
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for _, d := range devices {
		ip := d.EthIP
		if ip == "" {
			ip = d.WlanIP
		}
		if ip == "" {
			continue
		}
		wg.Add(1)
		go func(id, ip string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			conn, err := dial("tcp", net.JoinHostPort(ip, "22"), 800*time.Millisecond)
			reachable := err == nil
			if conn != nil {
				conn.Close()
			}
			s.mu.Lock()
			if dev, ok := s.devices[id]; ok {
				dev.SSHReachable = reachable
				dev.SSHCheckedAt = s.now().Unix()
			}
			s.mu.Unlock()
		}(d.DeviceID, ip)
	}
	wg.Wait()
}

// Listen receives heartbeats on UDP port (45678 by default) until
// ctx is cancelled. Intended to run in its own goroutine.
func (s *Store) Listen(ctx context.Context, port int) error {
	if port <= 0 {
		port = HeartbeatPort
	}
	conn, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return fmt.Errorf("discovery listen udp/%d: %w (is another Pi-Hub instance running?)", port, err)
	}
	defer conn.Close()
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	buf := make([]byte, 4096)
	for {
		n, src, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("discovery: read: %v", err)
			continue
		}
		var hb model.Heartbeat
		if err := json.Unmarshal(buf[:n], &hb); err != nil {
			continue // not a Pi-Hub heartbeat; ignore silently
		}
		sourceIP := ""
		if udpSrc, ok := src.(*net.UDPAddr); ok {
			sourceIP = udpSrc.IP.String()
		}
		s.IngestHeartbeat(hb, sourceIP)
	}
}

// ARPEntry is one neighbor-table entry (IP <-> MAC).
type ARPEntry struct {
	IP        string
	MAC       string
	Interface string
	State     string // reachable | stale | incomplete | ...
}

// MergeARP folds ARP/neighbor entries into the table, matched by
// MAC then IP. Unmatched complete entries become has_agent=false
// devices. Incomplete entries (no MAC) are ignored. ARP sightings
// never refresh an agent device's heartbeat freshness.
func (s *Store) MergeARP(entries []ARPEntry) {
	now := s.now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		mac := normalizeMAC(e.MAC)
		if e.IP == "" || mac == "" || mac == "00:00:00:00:00:00" {
			continue
		}
		if !usableNeighborAddr(e.IP) || !unicastMAC(mac) {
			continue
		}
		if strings.EqualFold(e.State, "incomplete") || strings.EqualFold(e.State, "failed") {
			continue
		}
		var match *model.Device
		for _, d := range s.devices {
			if normalizeMAC(d.EthMAC) == mac {
				match = d
				break
			}
		}
		if match == nil {
			for _, d := range s.devices {
				if d.EthIP == e.IP || d.WlanIP == e.IP {
					match = d
					break
				}
			}
		}
		if match != nil {
			if match.EthMAC == "" {
				match.EthMAC = mac
			}
			if match.EthIP == "" && !match.HasAgent {
				match.EthIP = e.IP
			}
			if match.HasAgent && !strings.Contains(match.Source, "arp") {
				match.Source += "+arp"
			}
			if !match.HasAgent {
				match.LastSeen = now
			}
			continue
		}
		id := "arp-" + strings.ReplaceAll(mac, ":", "")
		s.devices[id] = &model.Device{
			DeviceID: id, Hostname: "unknown (" + e.IP + ")",
			EthIP: e.IP, EthMAC: mac, AgentPort: 18080,
			LastSeen: now, Source: "arp", HasAgent: false,
		}
	}
}

// ProbeSubnet sends one UDP datagram to each host in cidr (at most a
// /24) purely to trigger OS ARP resolution, so a subsequent ARP
// table scan sees devices that have been silent. Bounded: max 254
// targets, 32 concurrent senders, no payload of interest. Callers
// should only probe the Pi-Hub sharing subnet.
func ProbeSubnet(ctx context.Context, cidr string) error {
	ip, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return fmt.Errorf("probe subnet %q: %w", cidr, err)
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 || ones < 24 {
		return fmt.Errorf("probe subnet %q: only IPv4 /24 or smaller is probed", cidr)
	}
	base := ip.Mask(ipnet.Mask).To4()
	if base == nil {
		return fmt.Errorf("probe subnet %q: not IPv4", cidr)
	}
	count := 1 << (32 - ones)
	conn, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		return err
	}
	defer conn.Close()
	sem := make(chan struct{}, 32)
	var wg sync.WaitGroup
	for i := 1; i < count-1; i++ {
		target := make(net.IP, 4)
		copy(target, base)
		v := uint32(target[0])<<24 | uint32(target[1])<<16 | uint32(target[2])<<8 | uint32(target[3])
		v += uint32(i)
		target = net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
		wg.Add(1)
		go func(t net.IP) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			// Port 9 (discard): payload is irrelevant, the point is
			// forcing ARP resolution for t.
			_, _ = conn.WriteTo([]byte{0}, &net.UDPAddr{IP: t, Port: 9})
		}(target)
	}
	wg.Wait()
	return nil
}

// MarkAgent records that an HTTP probe confirmed a pi-agent at ip,
// for networks where UDP heartbeats are blocked by a firewall but
// the device is known via ARP/DHCP. It refreshes freshness like a
// heartbeat so the device shows online with has_agent=true.
func (s *Store) MarkAgent(ip string, port int) {
	now := s.now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.EthIP == ip || d.WlanIP == ip || d.SourceIP == ip {
			d.HasAgent = true
			if port > 0 {
				d.AgentPort = port
			}
			d.LastHeartbeat = now
			d.LastSeen = now
			if d.Source == "arp" || d.Source == "dhcp" {
				d.Source = "agent+" + d.Source
			}
			return
		}
	}
}

// UpsertProbedAgent creates or refreshes a device confirmed by an
// active HTTP probe (healthz/info), for when UDP heartbeats are
// firewalled and ARP has not surfaced the device either.
func (s *Store) UpsertProbedAgent(ip, hostname, modelName, ethMAC string, port int) {
	now := s.now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.EthIP == ip || d.WlanIP == ip || d.SourceIP == ip ||
			(ethMAC != "" && normalizeMAC(d.EthMAC) == normalizeMAC(ethMAC)) {
			d.HasAgent = true
			d.LastHeartbeat = now
			d.LastSeen = now
			if port > 0 {
				d.AgentPort = port
			}
			if hostname != "" && (d.Hostname == "" || len(d.Hostname) > 8 && d.Hostname[:8] == "unknown ") {
				d.Hostname = hostname
			}
			if modelName != "" {
				d.Model = modelName
			}
			if d.EthMAC == "" {
				d.EthMAC = normalizeMAC(ethMAC)
			}
			return
		}
	}
	id := "probe-" + ip
	if hostname == "" {
		hostname = ip
	}
	if port <= 0 {
		port = 18080
	}
	s.devices[id] = &model.Device{
		DeviceID: id, Hostname: hostname, Model: modelName,
		EthIP: ip, EthMAC: normalizeMAC(ethMAC), AgentPort: port,
		LastSeen: now, LastHeartbeat: now, Source: "agent-probe",
		HasAgent: true,
	}
}
